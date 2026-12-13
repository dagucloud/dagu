// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"golang.org/x/sys/unix"
)

// Spec 103, "Isolation". The invariant of this file: Dagu makes a file of the
// restricted user, or reads one, only while no process of that user exists.
// Begin stops each such process before it makes the HOME of the step, and End
// stops each such process before it copies the output file and removes the
// HOME.

// killTimeout limits the wait for the end of the processes of the restricted
// user after SIGKILL.
const killTimeout = 30 * time.Second

// pidfdOpen opens a descriptor that follows a process. A test replaces it.
var pidfdOpen = unix.PidfdOpen

// removexattr removes an extended attribute. A test replaces it.
var removexattr = unix.Removexattr

// listProcesses lists the processes of a user for killUser. A test replaces
// it.
var listProcesses = userProcesses

// gitConfig is the global git config of the restricted user. The folders that
// hold an entry .git belong to the user of the worker, and git refuses a
// repository of another owner without it.
const gitConfig = "[safe]\n\tdirectory = *\n"

var (
	// slot holds one token: the process runs one untrusted step at a time.
	slot = make(chan struct{}, 1)

	poisonMu  sync.Mutex
	poisonErr error
)

// poison makes each later step of a run with an isolated untrusted step fail.
// Dagu uses it when a process of the restricted user survives SIGKILL and when
// a git entry changed during the step.
func poison(err error) {
	poisonMu.Lock()
	defer poisonMu.Unlock()
	if poisonErr == nil {
		poisonErr = err
	}
}

func poisoned() error {
	poisonMu.Lock()
	defer poisonMu.Unlock()
	return poisonErr
}

// Poisoned returns the error that stopped the isolation of the process, or
// nil. A step of a run with an isolated untrusted step does not run after it.
func Poisoned() error {
	if err := poisoned(); err != nil {
		return fmt.Errorf("%w: %w", ErrRunAborted, err)
	}
	return nil
}

// hostAccounts opens the account files of the host for checkFreeID.
var hostAccounts = accountFiles{
	passwd: func() (io.ReadCloser, error) { return os.Open("/etc/passwd") },
	group:  func() (io.ReadCloser, error) { return os.Open("/etc/group") },
}

// isolation is the state of one isolated untrusted step.
type isolation struct {
	step        string
	uid, gid    uint32
	workerUID   int
	workerGID   int
	workDir     string
	lexicalWork string
	privateDir  string
	home        string
	outputCopy  string
	nodeOutput  string
	outputLimit int64
	// protected keeps each folder that got the mode 1777, with its mode.
	protected map[string]protectedDir
	// passDirs keeps each folder above the work directory that got the ACL
	// of passACL, with its mode.
	passDirs map[string]protectedDir
	// runFolder is the private folder of the run while the restricted user
	// can pass it.
	runFolder *runFolder
	// gitEntries holds each entry .git of the work directory at the handoff.
	gitEntries map[string]bool
	// gitDirs holds each folder that git opens as a repository at the handoff.
	gitDirs map[string]bool
	// gitSnapshot holds the state of each entry of gitDirs and gitEntries
	// after the handoff; seenGit marks the entries that the restore saw.
	gitSnapshot map[string]fileSig
	seenGit     map[string]bool
	// gitModes holds the mode of each git entry whose mode the handoff
	// changed, for the restore.
	gitModes map[string]uint32
	// givenLinks holds each link that the handoff gave, by its path.
	givenLinks map[string]givenLink
	// hostLock is the lock file of the restricted user on the host.
	hostLock *os.File
	// marker is the marker of the work directory that this step made, until
	// a restore makes the work directory safe.
	marker string
	// handedOff is true once the walk of the handoff that changes owners
	// started.
	handedOff bool

	watchers sync.WaitGroup
	stopping atomic.Bool
	ended    atomic.Bool
	// startMu guards starting and running. The processes of the restricted
	// user cannot be told apart by their root process, so a watcher stops them
	// only while no other root process of the step runs or is starting.
	startMu sync.Mutex
	// starting counts the processes that prepare accepted and that have
	// neither started nor failed to start.
	starting int
	// running counts the root processes that a watcher follows and that have
	// not ended.
	running int
	// roots holds the pidfd of each root process that a watcher follows and
	// whose end nobody settled yet.
	roots map[int]bool
	// endMu makes the stop of what an ended root process left come before the
	// count of the next start, so that the next process of a step never sees
	// a process that the one before it left.
	endMu sync.Mutex
	// prepared reports whether prepare accepted a process. endMu guards it.
	prepared bool
	// outputMu guards nodeOutput.
	outputMu sync.Mutex
}

// stepError returns the error of a failed action of the isolation.
func stepError(step, action, path string, err error) error {
	if path == "" {
		return fmt.Errorf("untrusted step %q: %s: %w", step, action, err)
	}
	return fmt.Errorf("untrusted step %q: %s %s: %w", step, action, path, err)
}

// isolate gives step the isolation of the restricted user.
func isolate(ctx context.Context, req Request, step *Step) (*Step, error) {
	iso, err := beginIsolation(ctx, req)
	if err != nil {
		return nil, err
	}
	step.iso = iso
	return step, nil
}

func beginIsolation(ctx context.Context, req Request) (iso *isolation, err error) {
	hostLock, err := acquireSlot(ctx, req.Config.UID, req.LockDir, req.Log)
	if err != nil {
		return nil, stepError(req.StepName, "wait for the restricted user", "", err)
	}
	iso = &isolation{
		step:        req.StepName,
		uid:         req.Config.UID,
		gid:         req.Config.UID, // the group ID of a restricted user is its user ID
		workerUID:   os.Geteuid(),
		workerGID:   os.Getegid(),
		outputLimit: req.OutputLimit,
		protected:   make(map[string]protectedDir),
		passDirs:    make(map[string]protectedDir),
		roots:       make(map[int]bool),
		gitEntries:  make(map[string]bool),
		gitDirs:     make(map[string]bool),
		gitSnapshot: make(map[string]fileSig),
		seenGit:     make(map[string]bool),
		gitModes:    make(map[string]uint32),
		givenLinks:  make(map[string]givenLink),
		hostLock:    hostLock,
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, iso.abort())
			iso = nil
		}
	}()

	// The locks can be free when ctx has ended: the step then does not run.
	if err := ctx.Err(); err != nil {
		return iso, stepError(req.StepName, "wait for the restricted user", "", err)
	}
	if err := Poisoned(); err != nil {
		return iso, stepError(req.StepName, "start", "", err)
	}
	if err := checkIsolationSupport(); err != nil {
		return iso, stepError(req.StepName, "check the process", "", err)
	}
	if err := checkFreeID(iso.uid, hostAccounts); err != nil {
		return iso, stepError(req.StepName, "check the restricted user", "", err)
	}
	// A process of the restricted user that an earlier run left would watch
	// this step.
	if err := killUser(iso.uid, iso.gid); err != nil {
		poison(err)
		return iso, fmt.Errorf("%w: %w", ErrRunAborted, stepError(req.StepName, "stop the processes of the restricted user", "", err))
	}
	if err := iso.place(req.WorkDir, req.PrivateDir, req.WorkingDir, req.ManagedRoot); err != nil {
		return iso, err
	}
	if err := iso.makePrivateDir(); err != nil {
		return iso, err
	}
	if err := iso.handoff(); err != nil {
		return iso, err
	}
	return iso, nil
}

// acquireSlot waits for the end of the previous untrusted step of the process,
// then for the end of an untrusted step of another Dagu process of the host
// with the same restricted user. It returns the lock file of the host.
func acquireSlot(ctx context.Context, uid uint32, lockDir string, log io.Writer) (*os.File, error) {
	waited := false
	select {
	case slot <- struct{}{}:
	default:
		writeLine(log, WaitingLine)
		waited = true
		select {
		case slot <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	lock, err := lockHost(ctx, uid, lockDir, log, waited)
	if err != nil {
		<-slot
		return nil, err
	}
	return lock, nil
}

// hostLockDirs lists the folders of the lock file of the host, in order:
// /run/dagu, then the folder untrusted of the data directory.
func hostLockDirs(dataDir string) []string {
	dirs := []string{"/run/dagu"}
	if dataDir != "" {
		dirs = append(dirs, filepath.Join(dataDir, "untrusted"))
	}
	return dirs
}

// privateLockDir makes the folder, or checks the folder that exists: a folder
// of the user of the worker, not a link, with no access for the group or
// others.
func privateLockDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if uid, _ := ownerOf(info); !info.IsDir() || uid != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the folder %s must be a folder of the user of the worker with the mode 0700", dir)
	}
	return nil
}

// lockHost takes the lock file of the restricted user in a folder that only
// the user of the worker can reach. The file belongs to the user of the
// worker; a file of another owner or a link stops the step.
func lockHost(ctx context.Context, uid uint32, dataDir string, log io.Writer, waited bool) (*os.File, error) {
	file, path, err := openHostLock(uid, dataDir)
	if err != nil {
		return nil, err
	}
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) // #nosec G115 -- a file descriptor fits in int.
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			_ = file.Close()
			return nil, fmt.Errorf("lock the file %s: %w", path, err)
		}
		if !waited {
			writeLine(log, WaitingLine)
			waited = true
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// tryLockHost takes the lock file of the restricted user as lockHost does,
// without waiting. It returns nil when another process holds the lock.
func tryLockHost(uid uint32, dataDir string) (*os.File, error) {
	file, path, err := openHostLock(uid, dataDir)
	if err != nil {
		return nil, err
	}
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) // #nosec G115 -- a file descriptor fits in int.
	if err == nil {
		return file, nil
	}
	_ = file.Close()
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
		return nil, nil
	}
	return nil, fmt.Errorf("lock the file %s: %w", path, err)
}

// unlockHost releases a lock file of lockHost or tryLockHost.
func unlockHost(file *os.File) {
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN) // #nosec G115 -- a file descriptor fits in int.
	_ = file.Close()
}

// openHostLock opens the lock file of the restricted user, which belongs to
// the user of the worker, in the first folder of hostLockDirs that only that
// user can reach, and returns it with its path.
func openHostLock(uid uint32, dataDir string) (*os.File, string, error) {
	var dir string
	var dirErrs []error
	for _, candidate := range hostLockDirs(dataDir) {
		if err := privateLockDir(candidate); err != nil {
			dirErrs = append(dirErrs, fmt.Errorf("%s: %w", candidate, err))
			continue
		}
		dir = candidate
		break
	}
	if dir == "" {
		return nil, "", fmt.Errorf("no folder for the lock file of the restricted user: %w", errors.Join(dirErrs...))
	}
	path := filepath.Join(dir, "untrusted-"+strconv.FormatUint(uint64(uid), 10)+".lock")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- a fixed name in a folder of the worker.
	if err != nil {
		return nil, "", fmt.Errorf("open the lock file %s: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, "", fmt.Errorf("read the lock file %s: %w", path, err)
	}
	if uid, _ := ownerOf(info); !info.Mode().IsRegular() || uid != os.Geteuid() {
		_ = file.Close()
		return nil, "", fmt.Errorf("the lock file %s does not belong to the user of the worker", path)
	}
	return file, path, nil
}

// probeSwitch checks that a child process can switch to the restricted user
// uid. It holds that user while the probe runs, so that the end of an
// isolated step, which stops every process of the user, cannot stop the
// probe. When an isolated step of this or another Dagu process holds the
// user, it probes nothing and reports false: the probe would wait for the
// end of that step.
func probeSwitch(uid uint32, lockDir string) (bool, error) {
	select {
	case slot <- struct{}{}:
	default:
		return false, nil
	}
	defer func() { <-slot }()
	lock, err := tryLockHost(uid, lockDir)
	if err != nil || lock == nil {
		return false, err
	}
	defer unlockHost(lock)
	return true, checkSwitch(uid, uid)
}

func (iso *isolation) releaseSlot() {
	if iso.hostLock != nil {
		unlockHost(iso.hostLock)
		iso.hostLock = nil
	}
	<-slot
}

// abort undoes a Begin that failed. No process of the restricted user started.
func (iso *isolation) abort() error {
	var restoreErr error
	if iso.handedOff {
		restoreErr = iso.restore(false)
	} else {
		restoreErr = iso.restoreModes()
	}
	errs := []error{iso.unmarkUnlessAborted(restoreErr)}
	iso.dropRunFolder()
	if iso.privateDir != "" {
		if removeErr := os.RemoveAll(iso.privateDir); removeErr != nil {
			errs = append(errs, stepError(iso.step, "remove the folder", iso.privateDir, removeErr))
		}
	}
	iso.releaseSlot()
	return errors.Join(errs...)
}

// place checks that the work directory of the run is directly in its private
// folder and that the working directory of the step is in the work directory,
// and makes the folders that are absent. No folder on the way can be a
// symbolic link.
func (iso *isolation) place(workDir, privateDir, workingDir, managedRoot string) error {
	if strings.TrimSpace(workDir) == "" {
		return fmt.Errorf("untrusted step %q: the run has no work directory", iso.step)
	}
	lexical, err := filepath.Abs(workDir)
	if err != nil {
		return stepError(iso.step, "resolve the work directory", workDir, err)
	}
	real, err := filepath.EvalSymlinks(lexical)
	if err != nil {
		return stepError(iso.step, "resolve the work directory", lexical, err)
	}
	private := ""
	if strings.TrimSpace(privateDir) != "" {
		private, _ = filepath.EvalSymlinks(privateDir)
	}
	if private == "" || private != filepath.Dir(real) {
		return fmt.Errorf("untrusted step %q: the work directory %s is not in a private folder of the run", iso.step, workDir)
	}
	// The private folder is checked before the marker, which Dagu makes in it.
	if err := iso.openRunFolder(private); err != nil {
		return stepError(iso.step, "reach the work directory", real, err)
	}
	work, err := openChild(iso.runFolder.fd, private, filepath.Base(real))
	if err != nil {
		return stepError(iso.step, "read the work directory", real, err)
	}
	isDir := work.isDir()
	_ = unix.Close(work.fd)
	if !isDir {
		return stepError(iso.step, "read the work directory", real, errors.New("not a folder"))
	}
	// The marker comes before the first grant: a grant that a crash or a
	// failed restore leaves keeps the work directory marked.
	iso.lexicalWork = lexical
	iso.workDir = real
	if err := iso.markHandoff(); err != nil {
		return err
	}
	if err := iso.openPath(real, private, managedRoot); err != nil {
		return stepError(iso.step, "reach the work directory", real, err)
	}

	rel, ok := iso.relativeToWork(workingDir)
	if !ok {
		return fmt.Errorf("untrusted step %q: the working directory %s is not in the work directory of the run", iso.step, workingDir)
	}
	current := real
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(current, 0o750); err != nil {
				return stepError(iso.step, "make the working directory", current, err)
			}
			continue
		}
		if err != nil {
			return stepError(iso.step, "read the working directory", current, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("untrusted step %q: the working directory %s has the symbolic link %s", iso.step, workingDir, current)
		}
		if !info.IsDir() {
			return fmt.Errorf("untrusted step %q: the working directory %s has the file %s, which is not a folder", iso.step, workingDir, current)
		}
	}
	return nil
}

// checkTraversable checks that the restricted user can pass each folder above
// path, by its mode and its access ACL (canPass), so that it can reach path.
// Dagu does not change such a folder.
func (iso *isolation) checkTraversable(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Stat(dir, &st); err != nil {
			return &fs.PathError{Op: "stat", Path: dir, Err: err}
		}
		acl, err := readAccessACL(dir)
		if err != nil && !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.EOPNOTSUPP) {
			return &fs.PathError{Op: "getxattr", Path: dir, Err: err}
		}
		if !canPass(&st, acl, iso.uid, iso.gid) {
			return fmt.Errorf("the folder %s has the mode %04o: the restricted user cannot pass it", dir, st.Mode&0o777)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return nil
		}
	}
}

// openPath lets the restricted user pass each folder above path. The private
// folder of the run gets the group of the restricted user (grantRunFolder). A
// folder of the user of the worker at managedRoot (paths.dag_run_work_dir) or
// below it gets an ACL entry that lets only the restricted user pass it, until
// the end of the step. Any other folder that the restricted user cannot pass
// stops the step.
func (iso *isolation) openPath(path, private, managedRoot string) error {
	managed := ""
	if managedRoot != "" {
		if resolved, err := filepath.EvalSymlinks(managedRoot); err == nil {
			managed = resolved
		}
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		var err error
		if dir == private {
			err = iso.grantRunFolder()
		} else {
			err = iso.passDir(dir, managed != "" && within(managed, dir))
		}
		if err != nil {
			return err
		}
		if parent := filepath.Dir(dir); parent == dir {
			return nil
		}
	}
}

// passDir checks that the restricted user can pass the folder dir, by its
// mode and its access ACL (canPass). A folder that it cannot pass gets the
// access ACL of passACL when managed is true, the folder belongs to the user
// of the worker and it has no access ACL. The bit x for others would
// let every user of the host reach the work directory, whose mode is 1777
// during the step. The check and the change go through one descriptor, which
// the isolation keeps for the restore, so a folder that replaces dir cannot
// get the entry.
func (iso *isolation) passDir(dir string, managed bool) error {
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return &fs.PathError{Op: "stat", Path: dir, Err: err}
	}
	fdPath := "/proc/self/fd/" + strconv.Itoa(fd)
	mode := st.Mode & 0o7777
	acl, aclErr := readAccessACL(fdPath)
	noACL := errors.Is(aclErr, unix.ENODATA) || errors.Is(aclErr, unix.EOPNOTSUPP)
	if aclErr != nil && !noACL {
		_ = unix.Close(fd)
		return &fs.PathError{Op: "getxattr", Path: dir, Err: aclErr}
	}
	if canPass(&st, acl, iso.uid, iso.gid) {
		_ = unix.Close(fd)
		return nil
	}
	if !managed || int(st.Uid) != iso.workerUID {
		_ = unix.Close(fd)
		return fmt.Errorf("the folder %s has the mode %04o: the restricted user cannot pass it", dir, mode&0o777)
	}
	// A link that replaced a folder on the way since the work directory was
	// resolved would lead the descriptor to another folder.
	if real, err := os.Readlink(fdPath); err != nil || real != dir {
		_ = unix.Close(fd)
		return fmt.Errorf("the folder %s changed while Dagu opened it", dir)
	}
	if !noACL {
		_ = unix.Close(fd)
		return fmt.Errorf("the folder %s has an access ACL that does not let the restricted user pass it", dir)
	}
	if err := unix.Setxattr(fdPath, aclNames[0], passACL(mode, iso.uid), 0); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("let the restricted user pass the folder %s: %w", dir, &fs.PathError{Op: "setxattr", Path: dir, Err: err})
	}
	iso.passDirs[dir] = protectedDir{fd: fd, mode: mode}
	return nil
}

// restorePassDirs gives each folder above the work directory its mode back,
// and then removes the access ACL that the folder got. The mode comes first:
// with the ACL, it sets the mask, which the group bits keep once the ACL is
// gone. An ACL or a mode that stays lets a user pass the folder, so either
// error wraps ErrRunAborted.
func (iso *isolation) restorePassDirs() error {
	var errs []error
	for path, dir := range iso.passDirs {
		if err := chmodFDPath(dir.fd, path, dir.mode); err != nil {
			errs = append(errs, fmt.Errorf("%w: %w", ErrRunAborted, stepError(iso.step, "change the mode of", path, err)))
		} else if err := removexattr("/proc/self/fd/"+strconv.Itoa(dir.fd), aclNames[0]); err != nil && !errors.Is(err, unix.ENODATA) {
			errs = append(errs, fmt.Errorf("%w: %w", ErrRunAborted, stepError(iso.step, "remove the ACL of", path, err)))
		}
		_ = unix.Close(dir.fd)
		delete(iso.passDirs, path)
	}
	return errors.Join(errs...)
}

// runFolder is the private folder of the run at path, with the descriptor
// that the isolation keeps to take the access back. granted reports whether
// grantRunFolder began to change it.
type runFolder struct {
	path    string
	fd      int
	granted bool
}

// openRunFolder checks the private folder of the run and keeps a descriptor of
// it (Spec 103, "Isolation", rule 3). The folder must be one that no other
// user can rename or replace (openStable), belong to the user of the worker,
// and have no ACL, which could let another user pass it. The isolation reaches
// the work directory and its marker through this descriptor.
func (iso *isolation) openRunFolder(dir string) error {
	fd, err := openStable(dir, iso.workerUID, false)
	if err != nil {
		return err
	}
	fdPath := "/proc/self/fd/" + strconv.Itoa(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return &fs.PathError{Op: "stat", Path: dir, Err: err}
	}
	if int(st.Uid) != iso.workerUID {
		_ = unix.Close(fd)
		return fmt.Errorf("the private folder %s does not belong to the user of the worker", dir)
	}
	for _, name := range aclNames {
		_, err := unix.Getxattr(fdPath, name, nil)
		if err == nil {
			_ = unix.Close(fd)
			return fmt.Errorf("the private folder %s has an ACL, which could let another user pass it", dir)
		}
		if !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.EOPNOTSUPP) {
			_ = unix.Close(fd)
			return &fs.PathError{Op: "getxattr", Path: dir, Err: err}
		}
	}
	iso.runFolder = &runFolder{path: dir, fd: fd}
	return nil
}

// grantRunFolder lets the restricted user, and no other user but the worker,
// pass the private folder of the run: the folder keeps the user of the worker
// as owner and gets the group of the restricted user with the mode 0710. The
// folder needs no ACL, so the step runs on a file system without POSIX ACLs.
// No group can search the folder while its group changes, so that no member
// of the group before or after the change opens a folder below it in
// between. The exact mode also drops a set-group-ID bit, which would give the
// group of the restricted user to the entries that the worker makes in the
// folder during the step.
func (iso *isolation) grantRunFolder() error {
	folder := iso.runFolder
	folder.granted = true
	if err := chmodFDPath(folder.fd, folder.path, 0o700); err != nil {
		return err
	}
	if err := unix.Fchownat(folder.fd, "", -1, int(iso.gid), unix.AT_EMPTY_PATH); err != nil {
		return &fs.PathError{Op: "chown", Path: folder.path, Err: err}
	}
	return chmodFDPath(folder.fd, folder.path, 0o710)
}

// closeRunFolder takes back the access of the restricted user to the private
// folder of the run: the folder gets the mode 0700, then the group of the
// worker. The group changes only once the mode is 0700, so that the worker's
// group never gets the bit x. When either change fails, the restricted user
// may still pass the folder: the error wraps ErrRunAborted, and no later
// isolated step of the process runs (poison), so the restricted user does not
// run again while it can reach the folder. The descriptor stays open for the
// marker until dropRunFolder.
func (iso *isolation) closeRunFolder() error {
	folder := iso.runFolder
	if folder == nil || !folder.granted {
		return nil
	}
	folder.granted = false
	err := chmodFDPath(folder.fd, folder.path, 0o700)
	if err == nil {
		if chownErr := unix.Fchownat(folder.fd, "", -1, iso.workerGID, unix.AT_EMPTY_PATH); chownErr != nil {
			err = &fs.PathError{Op: "chown", Path: folder.path, Err: chownErr}
		}
	}
	if err == nil {
		return nil
	}
	err = stepError(iso.step, "take back the access of the restricted user to", folder.path, err)
	poison(err)
	return fmt.Errorf("%w: %w", ErrRunAborted, err)
}

// dropRunFolder closes the descriptor of the private folder of the run.
func (iso *isolation) dropRunFolder() {
	if iso.runFolder != nil {
		_ = unix.Close(iso.runFolder.fd)
		iso.runFolder = nil
	}
}

// walkWork walks the work directory as walkFD does, from its private folder
// when place opened it, so that the walk reaches the folder that place
// checked.
func (iso *isolation) walkWork(visit visitFunc) error {
	if iso.runFolder == nil {
		return walkFD(iso.workDir, visit)
	}
	root, err := openChild(iso.runFolder.fd, iso.runFolder.path, filepath.Base(iso.workDir))
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(root.fd) }()
	// The work directory itself is never removed.
	root.parent = -1
	return walkEntry(root, visit)
}

// openStable opens the folder path from the root down, each folder through
// the descriptor of the folder above it and without following a link, and
// fails when a user other than root and workerUID could rename or replace it,
// so that a later path to it would reach another folder. Each folder on the
// way must belong to root or to workerUID and let no other user write it,
// unless it is sticky, as /tmp is. The folder itself may be sticky only when
// sticky is true. path is absolute and has no link. It returns an O_PATH
// descriptor of the folder, which the caller closes.
func openStable(path string, workerUID int, sticky bool) (int, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "open", Path: "/", Err: err}
	}
	current := "/"
	var names []string
	if rest := strings.TrimPrefix(filepath.Clean(path), "/"); rest != "" {
		names = strings.Split(rest, "/")
	}
	for i := 0; ; i++ {
		if err := checkStable(fd, current, path, workerUID, i < len(names) || sticky); err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
		if i == len(names) {
			return fd, nil
		}
		child, err := openChild(fd, current, names[i])
		_ = unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd, current = child.fd, child.path
	}
}

// checkTempDir fails when another user could rename or replace the temp
// folder of the process or a folder above it (openStable), and returns the
// folder as resolvedTempDir gives it.
func checkTempDir() (string, error) {
	tmp, err := resolvedTempDir()
	if err != nil {
		return "", err
	}
	fd, err := openStable(tmp, os.Geteuid(), true)
	if err != nil {
		return "", err
	}
	return tmp, unix.Close(fd)
}

// resolvedTempDir returns the temp folder of the process as an absolute path
// without links, which openStable checks and later paths reuse.
func resolvedTempDir() (string, error) {
	abs, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// makeCheckedTempDir makes a new folder with pattern in the checked temp
// folder (checkTempDir). The returned func removes it through a descriptor
// of that temp folder, without following a link (os.Root).
func makeCheckedTempDir(pattern string) (string, func() error, error) {
	tmp, err := checkTempDir()
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(tmp, pattern)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error {
		root, err := os.OpenRoot(tmp)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		return root.RemoveAll(filepath.Base(dir))
	}, nil
}

// checkStable fails when the entry of the descriptor fd at dir, on the way to
// path, is not a folder of root or of workerUID that no other user can write,
// or a sticky folder when sticky is true.
func checkStable(fd int, dir, path string, workerUID int, sticky bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &fs.PathError{Op: "stat", Path: dir, Err: err}
	}
	acl, err := readAccessACL("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil && !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.EOPNOTSUPP) {
		return &fs.PathError{Op: "getxattr", Path: dir, Err: err}
	}
	owned := st.Uid == 0 || int(st.Uid) == workerUID
	// Only the owner of an entry and of the folder can rename the entry of a
	// sticky folder.
	keepsEntries := sticky && st.Mode&unix.S_ISVTX != 0
	open := othersCanWrite(&st, acl) && !keepsEntries
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || !owned || open {
		return fmt.Errorf("another user could rename or replace the folder %s: %s must be a folder of root or of the user of the worker that no other user can write, or a sticky folder", path, dir)
	}
	return nil
}

// othersCanWrite reports whether a user other than the owner of the entry of
// st can write it, by its mode and its access ACL acl (nil without one). An
// ACL that cannot be read counts as one that lets them.
func othersCanWrite(st *unix.Stat_t, acl []byte) bool {
	if acl == nil {
		return st.Mode&0o022 != 0
	}
	if len(acl) < 4 || binary.LittleEndian.Uint32(acl) != aclVersion {
		return true
	}
	class, mask, others := 0, 7, 0
	for entry := acl[4:]; len(entry) >= aclEntrySize; entry = entry[aclEntrySize:] {
		perm := int(binary.LittleEndian.Uint16(entry[2:]))
		switch binary.LittleEndian.Uint16(entry) {
		case aclUser, aclGroupObj, aclGroup:
			class |= perm
		case aclMask:
			mask = perm
		case aclOther:
			others = perm
		}
	}
	return others&2 != 0 || class&mask&2 != 0
}

// The tags and the version of the xattr format of a POSIX ACL.
const (
	aclVersion     = 2
	aclUserObj     = 0x01
	aclUser        = 0x02
	aclGroupObj    = 0x04
	aclGroup       = 0x08
	aclMask        = 0x10
	aclOther       = 0x20
	aclUndefinedID = ^uint32(0)
	// aclEntrySize is the size of an entry: tag, permissions and ID.
	aclEntrySize = 8
)

// readAccessACL returns the access ACL of the entry at path, in the xattr
// format. An entry without one gives ENODATA.
func readAccessACL(path string) ([]byte, error) {
	size, err := unix.Getxattr(path, aclNames[0], nil)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	n, err := unix.Getxattr(path, aclNames[0], buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// canPass reports whether the user uid, whose only group is gid, can pass the
// folder of st with the access ACL acl (nil without one), as the kernel checks
// it (acl(5), "Access check algorithm"): the entry of the owner, else the
// entry of the user, else the entries of its group, else the bits of others.
func canPass(st *unix.Stat_t, acl []byte, uid, gid uint32) bool {
	if st.Uid == uid {
		return st.Mode&0o100 != 0
	}
	user, group := -1, -1
	groupObj, mask := int(st.Mode>>3&7), 7
	if acl != nil {
		if len(acl) < 4 || binary.LittleEndian.Uint32(acl) != aclVersion {
			return false
		}
		for entry := acl[4:]; len(entry) >= aclEntrySize; entry = entry[aclEntrySize:] {
			perm := int(binary.LittleEndian.Uint16(entry[2:]))
			id := binary.LittleEndian.Uint32(entry[4:])
			switch binary.LittleEndian.Uint16(entry) {
			case aclUser:
				if id == uid {
					user = perm
				}
			case aclGroupObj:
				groupObj = perm
			case aclGroup:
				if id == gid {
					group = perm
				}
			case aclMask:
				mask = perm
			}
		}
	}
	switch {
	case user >= 0:
		return user&mask&1 != 0
	case st.Gid == gid || group >= 0:
		return (st.Gid == gid && groupObj&mask&1 != 0) || (group >= 0 && group&mask&1 != 0)
	}
	return st.Mode&0o001 != 0
}

// passACL returns the access ACL that keeps the permissions of the owner, the
// group and others of mode, and lets the user uid pass the folder and nothing
// more. The mask adds the bit x to the permissions of the group, which the
// entry of the group keeps.
func passACL(mode, uid uint32) []byte {
	group := mode >> 3 & 7
	acl := binary.LittleEndian.AppendUint32(nil, aclVersion)
	for _, entry := range [][3]uint32{
		{aclUserObj, mode >> 6 & 7, aclUndefinedID},
		{aclUser, 1, uid},
		{aclGroupObj, group, aclUndefinedID},
		{aclMask, group | 1, aclUndefinedID},
		{aclOther, mode & 7, aclUndefinedID},
	} {
		acl = binary.LittleEndian.AppendUint16(acl, uint16(entry[0])) // #nosec G115 -- small tags.
		acl = binary.LittleEndian.AppendUint16(acl, uint16(entry[1])) // #nosec G115 -- small modes.
		acl = binary.LittleEndian.AppendUint32(acl, entry[2])
	}
	return acl
}

// within reports whether path is root or a path below it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// relativeToWork returns the path of dir relative to the work directory. ok is
// false when dir is not in the work directory.
func (iso *isolation) relativeToWork(dir string) (string, bool) {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return "", false
	}
	dir = filepath.Clean(dir)
	for _, base := range []string{iso.workDir, iso.lexicalWork} {
		rel, err := filepath.Rel(base, dir)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return rel, true
	}
	return "", false
}

// makePrivateDir makes the folder of the step outside the work directory. It
// belongs to the user of the worker with the group of the restricted user and
// the mode 0710, so that only the restricted user can reach its HOME and its
// output file, and cannot rename them.
func (iso *isolation) makePrivateDir() error {
	tmp, err := resolvedTempDir()
	if err != nil {
		return stepError(iso.step, "make the folder of the step", os.TempDir(), err)
	}
	// No other user may be able to rename or replace the temp folder, so that
	// the paths of the folder of the step stay its own.
	parent, err := openStable(tmp, iso.workerUID, true)
	if err != nil {
		return stepError(iso.step, "make the folder of the step", tmp, err)
	}
	defer func() { _ = unix.Close(parent) }()
	dir, err := os.MkdirTemp(tmp, "dagu-untrusted-")
	if err != nil {
		return stepError(iso.step, "make the folder of the step", tmp, err)
	}
	iso.privateDir = dir
	if err := iso.openStepFolder(parent, dir); err != nil {
		return stepError(iso.step, "make the folder of the step", dir, err)
	}
	if err := iso.checkTraversable(dir); err != nil {
		return stepError(iso.step, "reach the folder of the step", dir, err)
	}
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return stepError(iso.step, "make the home folder", home, err)
	}
	if err := os.Lchown(home, int(iso.uid), int(iso.gid)); err != nil {
		return stepError(iso.step, "change the owner of", home, err)
	}
	iso.home = home
	if err := iso.writeRestrictedFile(filepath.Join(home, ".gitconfig"), []byte(gitConfig), 0o600); err != nil {
		return err
	}
	output := filepath.Join(dir, "output")
	if err := iso.writeRestrictedFile(output, nil, 0o600); err != nil {
		return err
	}
	iso.outputCopy = output
	return nil
}

// openStepFolder gives the new folder of the step, of the mode 0700, the
// group of the restricted user and the mode 0710, through a descriptor that
// it opens from parent, the checked temp folder. An ACL that the folder
// inherits from the temp folder could name another user, so the folder loses
// its ACLs first, as a file that the worker shares does.
func (iso *isolation) openStepFolder(parent int, dir string) error {
	entry, err := openChild(parent, filepath.Dir(dir), filepath.Base(dir))
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(entry.fd) }()
	if !entry.isDir() || entry.uid() != iso.workerUID {
		return fmt.Errorf("the folder %s is not a folder of the user of the worker", dir)
	}
	if err := removeACLs(entry); err != nil {
		return err
	}
	if err := chownFD(entry, iso.workerUID, int(iso.gid)); err != nil {
		return err
	}
	return chmodFD(entry, 0o710)
}

// tempDir makes a new folder in HOME that belongs to the restricted user.
// The restricted user can replace the folder with a link; os.RemoveAll then
// removes the link and never follows it.
func (iso *isolation) tempDir(pattern string) (string, func() error, error) {
	dir, err := os.MkdirTemp(iso.home, pattern)
	if err != nil {
		return "", nil, stepError(iso.step, "make a folder in", iso.home, err)
	}
	if err := os.Lchown(dir, int(iso.uid), int(iso.gid)); err != nil {
		_ = os.Remove(dir)
		return "", nil, stepError(iso.step, "change the owner of", dir, err)
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}

// workTempDir makes a new empty folder in the work directory of the run that
// belongs to the restricted user, so that a process of the step can use it
// as its working directory, which prepare accepts only in the work
// directory. The restricted user can replace the folder with a link;
// os.RemoveAll then removes the link and never follows it.
func (iso *isolation) workTempDir(pattern string) (string, func() error, error) {
	dir, err := os.MkdirTemp(iso.workDir, pattern)
	if err != nil {
		return "", nil, stepError(iso.step, "make a folder in", iso.workDir, err)
	}
	if err := os.Lchown(dir, int(iso.uid), int(iso.gid)); err != nil {
		_ = os.Remove(dir)
		return "", nil, stepError(iso.step, "change the owner of", dir, err)
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}

// setOutputTarget records the file that the runtime reads, and returns the
// file that the process writes.
func (iso *isolation) setOutputTarget(target string) string {
	iso.outputMu.Lock()
	defer iso.outputMu.Unlock()
	iso.nodeOutput = target
	return iso.outputCopy
}

// writeRestrictedFile makes a new file that belongs to the restricted user.
func (iso *isolation) writeRestrictedFile(path string, data []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- the path is in the folder of the step that Dagu made.
	if err != nil {
		return stepError(iso.step, "make the file", path, err)
	}
	_, writeErr := file.Write(data)
	// The owner and the mode change through the descriptor: a link that
	// replaces the path cannot redirect them.
	chownErr := file.Chown(int(iso.uid), int(iso.gid))
	chmodErr := file.Chmod(mode)
	closeErr := file.Close()
	if err := errors.Join(writeErr, chownErr, chmodErr, closeErr); err != nil {
		return stepError(iso.step, "write the file", path, err)
	}
	return nil
}

// readOnlyDir makes a new folder in the private folder of the step, which
// the restricted user can pass and cannot write, so it cannot rename or
// replace the folder. The folder keeps the user of the worker as owner and
// gets the group of the restricted user with the mode 0750, so that the
// restricted user reads it and cannot write in it.
func (iso *isolation) readOnlyDir(pattern string) (string, func() error, error) {
	dir, err := os.MkdirTemp(iso.privateDir, pattern)
	if err != nil {
		return "", nil, stepError(iso.step, "make a folder in", iso.privateDir, err)
	}
	if err := os.Lchown(dir, iso.workerUID, int(iso.gid)); err != nil {
		_ = os.Remove(dir)
		return "", nil, stepError(iso.step, "change the owner of", dir, err)
	}
	if err := os.Chmod(dir, 0o750); err != nil { //nolint:gosec // The group is the restricted user's, which reads the folder and cannot write it.
		_ = os.Remove(dir)
		return "", nil, stepError(iso.step, "change the mode of", dir, err)
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}

// prepare applies the isolation to cmd. The caller calls release once the
// start of cmd returns.
func (iso *isolation) prepare(cmd *exec.Cmd, env []string, check func([]string) error) (release func(), err error) {
	if iso.ended.Load() {
		return nil, fmt.Errorf("untrusted step %q: the step ended", iso.step)
	}
	if len(cmd.ExtraFiles) > 0 {
		return nil, fmt.Errorf("untrusted step %q: the process cannot get extra files", iso.step)
	}
	if err := closeOnExec(); err != nil {
		return nil, stepError(iso.step, "keep the descriptors of the worker from the process", "", err)
	}
	dir := cmd.Dir
	if dir != "" && !filepath.IsAbs(dir) {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, stepError(iso.step, "resolve the working directory", dir, err)
		}
		dir = abs
	}
	if _, ok := iso.relativeToWork(dir); !ok {
		return nil, fmt.Errorf("untrusted step %q: the working directory %s is not in the work directory of the run", iso.step, cmd.Dir)
	}
	env = setEnv(env, "HOME", iso.home)
	env = setEnv(env, "TMPDIR", iso.home)
	iso.outputMu.Lock()
	hasTarget := iso.nodeOutput != ""
	iso.outputMu.Unlock()
	if hasTarget {
		env = setEnv(env, runenv.EnvKeyDAGUOutputFile, iso.outputCopy)
	}
	if err := check(env); err != nil {
		return nil, err
	}
	path, args, cmdDir := cmd.Path, cmd.Args, cmd.Dir
	envFile, err := iso.viaStartHelper(cmd, dir, env)
	if err != nil {
		return nil, stepError(iso.step, "prepare the start of the process", "", err)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// The child stays root until the start helper changes the user.
	cmd.SysProcAttr.Credential = nil
	cmd.SysProcAttr.AmbientCaps = nil
	// A new session: a new process group and no controlling terminal.
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Setctty = false
	cmd.SysProcAttr.Noctty = false
	cmd.SysProcAttr.Pgid = 0

	release = func() {
		_ = envFile.Close()
		// The caller sees its own command after the start, not the helper's.
		cmd.Path, cmd.Args, cmd.Dir, cmd.Env, cmd.ExtraFiles = path, args, cmdDir, env, nil
	}

	iso.endMu.Lock()
	defer iso.endMu.Unlock()
	// The root process before this one may have ended before its watcher saw
	// it end. With no root process left, each process of the restricted user
	// is one that an ended root process left, and it must be gone before the
	// next start.
	iso.settleEnded()
	// Before the first start, no process of the step has run since Begin
	// stopped every process of the restricted user while it held the slot.
	if running, starting := iso.otherProcesses(); iso.prepared && !running && !starting {
		if err := iso.killLeftovers(); err != nil {
			release()
			return nil, stepError(iso.step, "stop the processes that the step left", "", err)
		}
	}
	iso.prepared = true
	iso.startMu.Lock()
	iso.starting++
	iso.startMu.Unlock()
	return release, nil
}

// closeOnExec marks each descriptor of the process from 3 up close-on-exec.
// Go opens its own descriptors so, but a descriptor that the worker inherited
// from its launcher would reach the process of the step.
func closeOnExec() error {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err == nil && flags&unix.FD_CLOEXEC == 0 {
			_, err = unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags|unix.FD_CLOEXEC)
		}
		// A descriptor closed since the listing, such as the one of the
		// listing itself, needs nothing.
		if err != nil && !errors.Is(err, unix.EBADF) {
			return fmt.Errorf("descriptor %d: %w", fd, err)
		}
	}
	return nil
}

// started watches the root process of the step. When it ends and no other
// root process of the step runs, Dagu stops each process of the restricted
// user, so that a process that it left cannot keep the pipes of the step open.
// It does not stop the processes while another root process runs. A process
// that no watcher can follow is stopped, with what it left, and started
// returns the error: the start fails.
func (iso *isolation) started(pid int) error {
	if pid <= 0 {
		iso.abandon()
		return nil
	}
	// The process is not reaped yet: its caller has not called Wait, so the
	// PID is still its own.
	fd, err := pidfdOpen(pid, 0)
	if err != nil {
		// The process leads its own process group (Setsid), whose ID no other
		// group takes while the process is not reaped: the signal reaches the
		// process and each child that stayed in its group.
		_ = unix.Kill(-pid, unix.SIGKILL)
		// A watcher that waits for this start under endMu goes on at once.
		iso.abandon()
		iso.endMu.Lock()
		defer iso.endMu.Unlock()
		watchErr := stepError(iso.step, "watch the process", "", err)
		if err := iso.killLeftovers(); err != nil {
			return errors.Join(watchErr, stepError(iso.step, "stop the processes that the step left", "", err))
		}
		return watchErr
	}
	// One step moves the process from starting to running, so that no check
	// in between sees neither.
	iso.startMu.Lock()
	iso.starting--
	iso.running++
	iso.roots[fd] = true
	iso.startMu.Unlock()
	iso.watchers.Go(func() {
		defer func() { _ = unix.Close(fd) }()
		ended := false
		for !ended && !iso.stopping.Load() {
			n, err := pollEnded(fd, 200)
			if err != nil && !errors.Is(err, unix.EINTR) {
				break
			}
			ended = n
		}
		iso.endMu.Lock()
		defer iso.endMu.Unlock()
		iso.startMu.Lock()
		settled := iso.roots[fd]
		if settled {
			delete(iso.roots, fd)
			iso.running--
		}
		iso.startMu.Unlock()
		// A process whose end prepare settled had its leftovers stopped there.
		// An error leaves them to the next start, which checks again, or to
		// End.
		if settled && ended {
			_ = iso.killLeftovers()
		}
	})
	return nil
}

// pollEnded reports whether the process of the pidfd fd ended, waiting for at
// most timeout milliseconds.
func pollEnded(fd, timeout int) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} // #nosec G115 -- a file descriptor fits in int32.
	n, err := unix.Poll(fds, timeout)
	return n > 0, err
}

// settleEnded counts as ended each root process in roots that ended. The
// caller holds endMu.
func (iso *isolation) settleEnded() {
	iso.startMu.Lock()
	defer iso.startMu.Unlock()
	for fd := range iso.roots {
		if ended, _ := pollEnded(fd, 0); ended {
			delete(iso.roots, fd)
			iso.running--
		}
	}
}

// abandon settles a process that failed to start.
func (iso *isolation) abandon() {
	iso.startMu.Lock()
	defer iso.startMu.Unlock()
	iso.starting--
}

// otherProcesses reports whether a root process of the step runs, and whether
// one is starting.
func (iso *isolation) otherProcesses() (running, starting bool) {
	iso.startMu.Lock()
	defer iso.startMu.Unlock()
	return iso.running > 0, iso.starting > 0
}

// killLeftovers stops each process of the restricted user with killUser once
// no root process of the step runs or is starting, and returns nil once none
// is left. It returns nil at once while a root process runs, whose watcher
// stops them at its own end, and waits while one is starting. The caller
// holds endMu, which keeps a new root process from starting during the kill.
// It returns an error when the step ends first, when a start does not settle
// within killTimeout, or when killUser fails.
func (iso *isolation) killLeftovers() error {
	deadline := time.Now().Add(killTimeout)
	for {
		if iso.stopping.Load() {
			return errors.New("the step ended")
		}
		running, starting := iso.otherProcesses()
		switch {
		case running:
			return nil
		case !starting:
			// The kill(-1) of the helper also reaches a process that a fork
			// made after a scan of /proc read the list.
			return killUser(iso.uid, iso.gid)
		case !time.Now().Before(deadline):
			return errors.New("a root process of the step is still starting")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// end runs the actions of the end of the step (Spec 103, "Isolation", rule 7).
// An error that wraps ErrRunAborted stops the run.
func (iso *isolation) end(_ context.Context) error {
	iso.ended.Store(true)
	defer iso.releaseSlot()
	defer iso.dropRunFolder()

	iso.stopping.Store(true)
	iso.watchers.Wait()
	if killErr := killUser(iso.uid, iso.gid); killErr != nil {
		// A live process of the restricted user could watch the later steps.
		err := stepError(iso.step, "stop the processes of the restricted user", "", killErr)
		poison(err)
		iso.closeProtected()
		// Without the ACL entry and the group of the private folder, a
		// process that survived cannot reach the work directory by its path.
		return fmt.Errorf("%w: %w", ErrRunAborted, errors.Join(err, iso.restorePassDirs(), iso.closeRunFolder()))
	}

	// The HOME goes before the checks: a file that the step linked from it, such
	// as one of a package cache, then has one link and stays.
	var homeErr error
	if err := os.RemoveAll(iso.home); err != nil {
		homeErr = stepError(iso.step, "remove the home folder", iso.home, err)
	}
	restoreErr := iso.restore(true)
	if errors.Is(restoreErr, errGitChanged) {
		// Spec 103, "Isolation". Another error that stops the run keeps the
		// marker, which stops only the runs on this work directory.
		poison(restoreErr)
	}
	errs := []error{homeErr, iso.unmarkUnlessAborted(restoreErr), iso.copyOutput()}
	if err := os.RemoveAll(iso.privateDir); err != nil {
		errs = append(errs, stepError(iso.step, "remove the folder", iso.privateDir, err))
	}
	return errors.Join(errs...)
}

// copyOutput copies the output file that the restricted user wrote to the file
// that the runtime reads. The copy reads the file that Dagu made, not a link.
func (iso *isolation) copyOutput() error {
	iso.outputMu.Lock()
	target := iso.nodeOutput
	iso.outputMu.Unlock()
	if iso.outputCopy == "" || target == "" {
		return nil
	}
	file, err := os.OpenFile(iso.outputCopy, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- the path is in the folder of the step that Dagu made.
	if err != nil {
		return stepError(iso.step, "read the output file", iso.outputCopy, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return stepError(iso.step, "read the output file", iso.outputCopy, err)
	}
	if !info.Mode().IsRegular() {
		return stepError(iso.step, "read the output file", iso.outputCopy, errors.New("not a regular file"))
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
		return stepError(iso.step, "read the output file", iso.outputCopy, fmt.Errorf("the file has %d links", stat.Nlink))
	}
	limit := iso.outputLimit
	if limit <= 0 {
		limit = 1 << 20
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return stepError(iso.step, "read the output file", iso.outputCopy, err)
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0) // #nosec G304 -- the runtime made the file for the attempt.
	if err != nil {
		return stepError(iso.step, "write the output file", target, err)
	}
	_, writeErr := out.Write(data)
	if err := errors.Join(writeErr, out.Close()); err != nil {
		return stepError(iso.step, "write the output file", target, err)
	}
	return nil
}

// shareReadOnly lets the restricted user read and run the regular file at path
// and not write it. The file keeps the worker as owner and gets the group of
// the restricted user with the mode 0550, so that only the worker and the
// members of that group read it. The changes go through a descriptor, so a
// link that replaces the path cannot redirect them.
func (iso *isolation) shareReadOnly(path string) error {
	if err := iso.checkTraversable(path); err != nil {
		return stepError(iso.step, "share", path, err)
	}
	err := walkFD(path, func(e *fsEntry) (bool, error) {
		if !e.isRegular() || e.st.Nlink > 1 {
			return true, errors.New("not a regular file with one link")
		}
		if err := chownFD(e, iso.workerUID, int(iso.gid)); err != nil {
			return true, err
		}
		// The mode sets the mask of an access ACL, which a default ACL of the
		// folder can give the file: a named entry would let another user read it.
		if err := removeACLs(e); err != nil {
			return true, err
		}
		return true, chmodFD(e, 0o550)
	})
	if err != nil {
		return stepError(iso.step, "share", path, err)
	}
	return nil
}

// maxSharedTreeDepth bounds the folders of a tree that the worker shares. The
// tree is a copy that the worker wrote, such as a skill, whose path of up to
// 512 bytes has up to 256 folders below a short prefix of the caller.
const maxSharedTreeDepth = maxWalkDepth + 16

// shareReadOnlyTree gives each folder and regular file of the tree at dir the
// worker as owner and the group of the restricted user, with the mode 0750 for
// a folder and 0440 for a file, so that the restricted user reads them and
// cannot change them. The changes go through descriptors, so a link that
// replaces a path cannot redirect them, and any other entry fails.
func (iso *isolation) shareReadOnlyTree(ctx context.Context, dir string) error {
	if err := iso.checkTraversable(dir); err != nil {
		return stepError(iso.step, "share", dir, err)
	}
	err := walkFDDepth(dir, maxSharedTreeDepth, func(e *fsEntry) (bool, error) {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		mode := uint32(0o440)
		switch {
		case e.isDir():
			mode = 0o750
		case !e.isRegular() || e.st.Nlink > 1:
			return true, fmt.Errorf("%s is not a folder or a regular file with one link", e.path)
		}
		if err := chownFD(e, iso.workerUID, int(iso.gid)); err != nil {
			return true, err
		}
		// The mode sets the mask of an access ACL, as in shareReadOnly.
		if err := removeACLs(e); err != nil {
			return true, err
		}
		return false, chmodFD(e, mode)
	})
	if err != nil {
		return stepError(iso.step, "share", dir, err)
	}
	return nil
}

func ownerOf(info fs.FileInfo) (uid, gid int) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, -1
	}
	return int(stat.Uid), int(stat.Gid)
}

// writableBy reports whether the user uid or the group gid can write the
// folder path or put another folder in its place: it can write the folder, it
// can make the folder or a missing folder on the way, or it can rename a
// folder or a link on the way. Each link that the path leads through counts,
// and so do each entry that a ".." leaves and the folder that the last link
// leads to. A sticky folder lets it make an entry and not rename one of
// another owner. A folder or a link of the user counts as writable whatever
// its mode: the owner can change the mode or replace the link. A folder with
// an access ACL, a folder that cannot be read, and a path that resolveLinks
// cannot resolve count as writable.
func writableBy(path string, uid, gid uint32) bool {
	path, err := absolute(path)
	if err != nil {
		return true
	}
	writable := false
	real, err := followLinks(path, func(passed string) {
		writable = writable || writableOnTheWay(passed, uid, gid)
	})
	return err != nil || writable || writableOnTheWay(real, uid, gid)
}

// inWorkDir reports whether the path reaches the work directory workDir or an
// entry below it, or leads through a link or an entry that a ".." leaves
// there. The restricted user owns these entries during an untrusted step, and
// the restore keeps what it wrote in them. A path that cannot be resolved
// counts as in it. An empty workDir has no entry.
func inWorkDir(path, workDir string) bool {
	if workDir == "" {
		return false
	}
	path, err := absolute(path)
	if err != nil {
		return true
	}
	if workDir, err = absolute(workDir); err != nil {
		return true
	}
	work, err := resolveLinks(workDir)
	if err != nil {
		return true
	}
	in := false
	real, err := followLinks(path, func(passed string) {
		in = in || within(work, passed)
	})
	return err != nil || in || within(work, real)
}

// absolute returns path, below the working directory of the process when it is
// relative. The path stays uncleaned: a ".." after a link leads where the link
// leads, not where the text leads.
func absolute(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return wd + "/" + path, nil
}

// writableOnTheWay checks path and each folder above it for writableBy. Only
// path itself can be a link.
func writableOnTheWay(path string, uid, gid uint32) bool {
	missing := false
	for dir := path; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			missing = true
		case err != nil:
			return true
		default:
			owner, group := ownerOf(info)
			mode := info.Mode()
			canWrite := mode&fs.ModeSymlink == 0 &&
				((group == int(gid) && mode&0o020 != 0) || mode&0o002 != 0 || dirHasACL(dir))
			if owner == int(uid) || (canWrite && (dir == path || missing || mode&fs.ModeSticky == 0)) {
				return true
			}
			missing = false
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}

// dirHasACL reports whether the folder at path has an access ACL, which can
// let the restricted user write it whatever its mode. An error that does not
// show the lack of one counts as one.
func dirHasACL(path string) bool {
	_, err := unix.Getxattr(path, aclNames[0], nil)
	return !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.EOPNOTSUPP)
}
