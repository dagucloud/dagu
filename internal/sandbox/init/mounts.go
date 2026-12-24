// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// excludeRoot keeps the excluded folders of each working directory.
const excludeRoot = "/.dagu/exclude"

// shares mounts the folders and files that the host shares, each at its
// path. A mount stays until the sandbox stops, so that no step loses the
// open files of another. A mount that shows a folder or file that was
// removed is detached once a later share at or below its path fails on it,
// so that the path shows what is below the mount. Open files of a detached
// mount stay usable. A share that shows a folder or file that the kernel
// knows was removed fails, and leaves the mounts as they are.
type shares struct {
	// root is the folder in which the host shares each under its name.
	root string
	mu   sync.Mutex
}

// mount mounts each share at its path, unless the path shows it already,
// through a share made before at that path or above it. A path that shows
// another file, such as a folder that the host deleted and made again, gets
// the share mounted over it.
func (s *shares) mount(list []wire.Share) error {
	for _, share := range list {
		if err := checkShare(share); err != nil {
			return err
		}
	}
	// A share above another one comes first, so that the other is found
	// through it.
	list = slices.SortedFunc(slices.Values(list), func(a, b wire.Share) int { return strings.Compare(a.Path, b.Path) })
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, share := range list {
		if err := s.bind(share); err != nil {
			return fmt.Errorf("share %s: %w", share.Path, err)
		}
	}
	return nil
}

func checkShare(share wire.Share) error {
	names := strings.Split(share.Name, "/")
	if len(names) > 2 || slices.ContainsFunc(names, func(name string) bool { return name == "" || name == "." || name == ".." }) {
		return fmt.Errorf("the host shared %q under the name %q, which is not the name of a file, or of a folder and a file in it", share.Path, share.Name)
	}
	if err := wire.CheckSharePath(share.Path); err != nil {
		return fmt.Errorf("the host shared %q: %w", share.Path, err)
	}
	return nil
}

// bind mounts what the host shared under the share's name at the share's
// path, which it makes if it is missing, unless the path shows it already.
func (s *shares) bind(share wire.Share) error {
	root, err := openDir(s.root, false)
	if err != nil {
		return err
	}
	defer closeFD(root)
	source, st, err := openShare(root, s.root, share.Name)
	if err != nil {
		return fmt.Errorf("the host did not share %s: %w", share.Name, err)
	}
	defer closeFD(source)
	kind := fileType(st)
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return fmt.Errorf("the host shared %s, which is neither a folder nor a file", share.Name)
	}
	// Mounted, a removed folder or file would hide the share mounted at its
	// path, and what a command writes there would not reach the host. Linux
	// refuses to mount one, gVisor does not.
	switch removed, err := wasRemoved(source, path.Join(s.root, share.Name)); {
	case err != nil:
		return err
	case removed:
		return fmt.Errorf("the host removed what it shared as %s", share.Name)
	}
	// A pass that detaches a mount ends with errDetached, and the next one
	// walks the path again. The passes end, since each detaches a mount.
	for {
		if err := bindAt(source, st, share.Path); !errors.Is(err, errDetached) {
			return err
		}
	}
}

// openShare opens what the host shared under name in the folder root, at
// the path p, as O_PATH. It follows no symbolic link: the folder of a file
// share is one that the sandbox can write to.
func openShare(root int, p, name string) (int, unix.Stat_t, error) {
	folder, file, ok := strings.Cut(name, "/")
	if !ok {
		return openAt(root, path.Join(p, name), name, false)
	}
	dir, st, err := openAt(root, path.Join(p, folder), folder, false)
	if err != nil {
		return -1, st, err
	}
	defer closeFD(dir)
	if fileType(st) != unix.S_IFDIR {
		return -1, st, fmt.Errorf("%s: %w", path.Join(p, folder), kindError(fileType(st)))
	}
	return openAt(dir, path.Join(p, name), file, false)
}

// bindAt mounts source, whose status is st, at p, which it makes if it is
// missing, unless p shows source already.
func bindAt(source int, st unix.Stat_t, p string) error {
	kind := fileType(st)
	parent, err := openDir(path.Dir(p), true)
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(p)
	if kind == unix.S_IFDIR {
		err = unix.Mkdirat(parent, name, 0o755)
	} else {
		var fd int
		fd, err = unix.Openat(parent, name, unix.O_CREAT|unix.O_EXCL|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if err == nil {
			closeFD(fd)
		}
	}
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return detachRemoved(parent, path.Dir(p), fmt.Errorf("make %s: %w", p, err))
	}
	target, shown, err := openAt(parent, p, name, true)
	if err != nil {
		return err
	}
	defer closeFD(target)
	// The device and the inode name a file. The file that the path showed
	// before is in use by its mount, so a new file cannot have its inode.
	if shown.Dev == st.Dev && shown.Ino == st.Ino {
		return nil
	}
	if fileType(shown) != kind {
		return fmt.Errorf("%s is in the way of the share: %w", p, kindError(fileType(shown)))
	}
	if err := bind(source, target); err != nil {
		// A mount fails with ENOENT also when its source was removed, as
		// after bind checked it. The mount at p then stays.
		removed, checkErr := wasRemoved(target, p)
		if checkErr != nil {
			return checkErr
		}
		if !removed {
			return err
		}
		return detachRemoved(target, p, err)
	}
	return nil
}

// errDetached reports that a mount that showed a removed folder or file was
// detached, after which its path shows what is below the mount.
var errDetached = errors.New("a mount of a removed file was detached")

// detachRemoved handles err, the error of making a file in the folder fd, of
// mounting at fd once wasRemoved showed fd removed, or of the status of fd.
// p is the path of fd. ENOENT then means that fd was removed: making a file
// fails so only in a removed folder, a mount fails so also when its source
// was removed, and the status fails so on virtiofs once the host removed
// the folder or file, of which the kernel of the VM learns no other way.
// If fd is the root of a mount, as a share is whose folder or file the host
// removed, detachRemoved detaches the mount and returns errDetached.
// Otherwise it returns err.
func detachRemoved(fd int, p string, err error) error {
	if !errors.Is(err, unix.ENOENT) {
		return err
	}
	switch detachErr := unix.Unmount(fdPath(fd), unix.MNT_DETACH); {
	case detachErr == nil:
		return errDetached
	case errors.Is(detachErr, unix.EINVAL):
		// No mount shows fd at its root.
		return fmt.Errorf("%s was removed: %w", p, err)
	default:
		return fmt.Errorf("detach the mount of the removed %s: %w", p, detachErr)
	}
}

// exposeTmp unmounts the file system in memory that runsc mounts at /tmp when
// the folder is empty, so that files in /tmp take space of the disk of the
// sandbox and are kept, as its other files are.
func exposeTmp() error {
	err := unix.Unmount("/tmp", unix.UMOUNT_NOFOLLOW)
	// EINVAL: nothing is mounted there. ENOENT: the image has no /tmp.
	if err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("unmount /tmp: %w", err)
	}
	return nil
}

// checkExclude reports whether entry is a path below a working directory.
func checkExclude(entry string) error {
	if entry == "" || path.IsAbs(entry) || path.Clean(entry) != entry || entry == "." || entry == ".." || strings.HasPrefix(entry, "../") {
		return fmt.Errorf("the excluded folder %q is not a path below the working directory", entry)
	}
	return nil
}

// bindExcluded mounts, at each entry of exclude below dir, which must be a
// folder, the folder that the sandbox keeps for it below root. It changes the
// mount namespace of the calling thread only.
func bindExcluded(root, dir string, exclude []string) error {
	sum := sha256.Sum256([]byte(dir))
	keep := path.Join(root, hex.EncodeToString(sum[:]))
	for _, entry := range exclude {
		target, err := openDir(path.Join(dir, entry), false)
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("the excluded path %s is a file or a symbolic link", path.Join(dir, entry))
		}
		if err != nil {
			return err
		}
		source, err := openDir(path.Join(keep, entry), true)
		if err != nil {
			closeFD(target)
			return err
		}
		err = bind(source, target)
		closeFD(source)
		closeFD(target)
		if err != nil {
			return fmt.Errorf("exclude %s: %w", path.Join(dir, entry), err)
		}
	}
	return nil
}

// inNewMountNamespace runs fn on a thread of its own, in a copy of the mount
// namespace of init that does not pass mounts back. The thread ends with fn,
// so that no other goroutine runs in the copy. A process that fn starts
// stays in the copy.
func inNewMountNamespace[T any](fn func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		// The thread stays locked, which ends it when the goroutine returns.
		runtime.LockOSThread()
		var r result
		if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
			r.err = fmt.Errorf("make a mount namespace: %w", err)
		} else if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			r.err = fmt.Errorf("make the mount namespace private: %w", err)
		} else {
			r.value, r.err = fn()
		}
		done <- r
	}()
	r := <-done
	return r.value, r.err
}

// openDir opens the folder p, an absolute and clean path, as O_PATH. With
// create, it makes each folder of p that is missing, and returns errDetached
// after it detached a mount of a removed folder on the way.
//
// openDir follows no symbolic link, so that a link that a program made, in a
// shared folder or elsewhere, cannot lead a mount or a new folder elsewhere.
func openDir(p string, create bool) (int, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	walked := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(p, "/"), "/") {
		if name == "" {
			continue
		}
		dir := walked
		walked = path.Join(walked, name)
		if create {
			if err := unix.Mkdirat(fd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				err = detachRemoved(fd, dir, fmt.Errorf("make %s: %w", walked, err))
				closeFD(fd)
				return -1, err
			}
		}
		next, st, err := openAt(fd, walked, name, create)
		closeFD(fd)
		if err != nil {
			return -1, err
		}
		if fileType(st) != unix.S_IFDIR {
			closeFD(next)
			return -1, fmt.Errorf("%s: %w", walked, kindError(fileType(st)))
		}
		fd = next
	}
	return fd, nil
}

// openAt opens name in the folder dir as O_PATH, without following a symbolic
// link, and returns its status. walked is the path of name, for errors. With
// detach, name can be a mount of a share, and one whose status fails with
// ENOENT is detached, as detachRemoved tells.
func openAt(dir int, walked, name string, detach bool) (int, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(dir, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, st, fmt.Errorf("open %s: %w", walked, err)
	}
	if err := unix.Fstat(fd, &st); err != nil {
		if detach {
			err = detachRemoved(fd, walked, err)
		}
		closeFD(fd)
		return -1, st, err
	}
	return fd, st, nil
}

// wasRemoved reports whether fd, opened at p, shows a folder or file that was
// removed. The kernel then shows the path of fd with " (deleted)" after it,
// if it knows of the removal. gVisor does not know when the host removed a
// folder or file that the gofer serves.
func wasRemoved(fd int, p string) (bool, error) {
	link, err := os.Readlink(fdPath(fd))
	if err != nil {
		return false, err
	}
	return link == p+" (deleted)", nil
}

// fileType returns the type of a file, the S_IFMT bits of its mode.
func fileType(st unix.Stat_t) uint32 { return st.Mode & unix.S_IFMT }

// kindError explains a file of a type that is not the one wanted.
func kindError(kind uint32) error {
	switch kind {
	case unix.S_IFLNK:
		return fmt.Errorf("a symbolic link: %w", unix.ELOOP)
	case unix.S_IFDIR:
		return fmt.Errorf("a folder: %w", unix.EISDIR)
	default:
		return fmt.Errorf("not a folder: %w", unix.ENOTDIR)
	}
}

// bind mounts what source shows at target, both open as O_PATH.
func bind(source, target int) error {
	return unix.Mount(fdPath(source), fdPath(target), "", unix.MS_BIND|unix.MS_REC, "")
}

func fdPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

func closeFD(fd int) { _ = unix.Close(fd) }
