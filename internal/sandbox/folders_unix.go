// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandbox

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// The list in the folder of the sandboxes of a host:
//
//	shared/<device>-<inode>-<birth>   the entry of a folder by its identity
//	shared/p-<hash>                   the entry of the same folder by its
//	                                  path
//	shared.lock                       held while a folder is added or the
//	                                  list is swept, and shared while entries
//	                                  are read; it holds the count of the
//	                                  entries
//
// Both entries of a folder hold its path, with the links resolved, and the
// mount point at or above it. The identity finds the folder at whatever
// path, as below a bind mount or a renamed folder. Its time of birth tells it
// from a later folder, since many file systems give the inode number of a
// deleted folder to a new one. But a volume that is mounted again, as after a
// reboot, can have another device number, and some file systems then number
// their files anew. The path finds the folder then.
//
// An entry appears whole, by a rename, before Dagu shares its folder. A
// lookup of a link takes no lock: it asks only whether an entry of a folder
// exists.
// An entry whose folder is gone leaves the list at a sweep, which runs once
// the list has twice the entries that the last sweep left, so that each
// added entry costs a sweep one look on average.
const (
	sharedDir      = "shared"
	sharedLockFile = "shared.lock"
	listDirMode    = 0o700
	listFileMode   = 0o600
	// minSweep is the count of entries from which a sweep runs.
	minSweep = 256
	// maxLinks bounds the symbolic links that one path passes through, as
	// Linux does.
	maxLinks = 40
)

// listCount is what shared.lock holds.
type listCount struct {
	// Entries counts the entries.
	Entries int `json:"entries"`
	// SweepAt is the count of entries at which the next sweep runs.
	SweepAt int `json:"sweepAt"`
}

// fileID names a file of the host. born, the time at which the file was made
// in nanoseconds, tells it from a deleted file that had its inode number. It
// is 0 where the system does not tell or no file gets the number of another.
type fileID struct {
	dev, ino uint64
	born     int64
}

// String returns the name of the entry of the folder id.
func (id fileID) String() string {
	return strconv.FormatUint(id.dev, 16) + "-" + strconv.FormatUint(id.ino, 16) + "-" + strconv.FormatInt(id.born, 16)
}

// pathEntry returns the name of the entry of the folder at path.
func pathEntry(path string) string {
	return fmt.Sprintf("p-%x", sha256.Sum256([]byte(path)))
}

// Share opens the folder or file at path, an absolute path, to share it
// with a sandbox, under the rule of OpenFile, and adds a folder to the list
// before it returns. It refuses a path that leads to the root folder of the
// host, or into one of its kernel's file systems. On Linux the file is
// opened with O_PATH, for a bind mount.
func (f Folders) Share(path string) (*os.File, error) {
	fd, resolved, err := f.open(path, openOptions{flag: shareFlags})
	if err != nil {
		return nil, err
	}
	if resolved, err = pathOf(fd, resolved); err == nil {
		err = checkShared(path, resolved)
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	id, isDir, err := identify(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if isDir {
		if err := f.add(id, resolved); err != nil {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("add %s to the folders that Dagu shared with a sandbox: %w", path, err)
		}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// kernelDirs are the folders of the host that its kernel fills, which no
// sandbox gets, nor anything in them.
var kernelDirs = []string{"/proc", "/sys", "/dev"}

// checkShared returns why the host does not share path, which leads to
// resolved, with a sandbox, or nil.
func checkShared(path, resolved string) error {
	if resolved == "/" {
		return fmt.Errorf("%s leads to the root folder of the host, which no sandbox gets", path)
	}
	for _, dir := range kernelDirs {
		if resolved == dir || strings.HasPrefix(resolved, dir+"/") {
			return fmt.Errorf("%s leads to %s, and no sandbox gets %s of the host or anything in it", path, resolved, dir)
		}
	}
	return nil
}

// OpenFile opens the file at path, an absolute path, as os.OpenFile does.
// It follows a symbolic link on the path unless the link lies in a folder of
// the list, also below it, where a program of a sandbox can have made it.
func (f Folders) OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	fd, _, err := f.open(path, openOptions{flag: flag, perm: uint32(perm.Perm())})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// MkdirAll makes the folder at path, an absolute path, and each folder
// above it that does not exist, as os.MkdirAll does, under the rule of
// OpenFile.
func (f Folders) MkdirAll(path string, perm os.FileMode) error {
	fd, _, err := f.open(path, openOptions{folder: true, mkdir: true, perm: uint32(perm.Perm())})
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// MkdirAllIn makes the folder name of the folder dir, as MkdirAll does with
// their joined path. Below dir, it follows no symbolic link, as if dir were
// in the list.
func (f Folders) MkdirAllIn(dir, name string, perm os.FileMode) error {
	fd, _, err := f.open(dir, openOptions{folder: true})
	if err != nil {
		return err
	}
	strict, _, err := identify(fd)
	_ = unix.Close(fd)
	if err != nil {
		return &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	fd, _, err = f.open(filepath.Join(dir, name), openOptions{folder: true, mkdir: true, perm: uint32(perm.Perm()), strict: &strict})
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// openOptions tell open how to open the last name of a path.
type openOptions struct {
	// folder opens it as a folder, and flag as openat does otherwise.
	folder bool
	flag   int
	// mkdir makes each missing folder with perm, and the last name too when
	// folder is set. Otherwise perm is the mode of a file that flag
	// creates.
	mkdir bool
	perm  uint32
	// strict is a folder at and below which no symbolic link is followed,
	// or nil.
	strict *fileID
}

// SharedFolder returns the innermost folder of the list that is the file
// or folder at path, an absolute path, or holds it, with its links
// resolved, or "" when none does. A program of a sandbox that got that
// folder, or one that holds it, can have written at path. It follows the
// symbolic links on the path, its last name too, under the rule of
// OpenFile.
func (f Folders) SharedFolder(path string) (string, error) {
	w := f.walker(nil)
	defer w.close()
	fd, resolved, err := w.walk(path, openOptions{flag: shareFlags})
	if err != nil {
		return "", err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return "", &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		w.folders = append(w.folders, folder{fd: fd, path: resolved})
	} else {
		_ = unix.Close(fd)
	}
	for _, d := range slices.Backward(w.folders) {
		shared, _, err := w.listed(d)
		if err != nil {
			return "", err
		}
		if shared {
			return d.path, nil
		}
	}
	return "", nil
}

// open opens path, as the kernel resolves it, and returns the descriptor
// of its last name and the path with its links resolved.
func (f Folders) open(path string, o openOptions) (int, string, error) {
	w := f.walker(o.strict)
	defer w.close()
	return w.walk(path, o)
}

// walker returns a walker that looks folders up in the list of f, with the
// strict folder strict, or nil.
func (f Folders) walker(strict *fileID) *walker {
	return &walker{list: &list{dir: filepath.Join(f.dir, sharedDir), fd: -1}, strict: strict}
}

// walker walks a path one name at a time from the root folder, by the
// descriptor of the folder above each name. Its folders are those from the
// root folder to the one that it reached, each open.
type walker struct {
	list    *list
	strict  *fileID
	folders []folder
}

type folder struct {
	fd int
	// path is its path, with no symbolic link in it.
	path string
}

func (w *walker) close() {
	for _, d := range w.folders {
		_ = unix.Close(d.fd)
	}
	w.list.close()
}

// up leaves the folders above the first n.
func (w *walker) up(n int) {
	for _, d := range w.folders[n:] {
		_ = unix.Close(d.fd)
	}
	w.folders = w.folders[:n]
}

// walk opens path, an absolute path, and returns the descriptor of its last
// name and the path with its links resolved. The names of a symbolic link
// that checkLink allowed take its place, and .. leaves the folder that the
// walk reached, as the kernel does, so that .. in a link applies after the
// links before it.
func (w *walker) walk(path string, o openOptions) (int, string, error) {
	if !filepath.IsAbs(path) {
		return -1, "", fmt.Errorf("%s is not an absolute path", path)
	}
	root, err := unix.Open("/", dirFlags|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", &os.PathError{Op: "open", Path: "/", Err: err}
	}
	w.folders = append(w.folders, folder{fd: root, path: "/"})
	names := splitNames(path)
	for links := 0; len(names) > 0; {
		name := names[0]
		names = names[1:]
		switch name {
		case ".":
			continue
		case "..":
			w.up(max(len(w.folders)-1, 1))
			continue
		}
		above := w.folders[len(w.folders)-1]
		last := len(names) == 0
		var fd int
		if last && !o.folder {
			fd, err = openLeaf(above.fd, name, o.flag, o.perm)
		} else {
			fd, err = openFolder(above.fd, name, o.mkdir, o.perm)
		}
		if err == nil && last && !o.folder {
			return fd, filepath.Join(above.path, name), nil
		}
		if err == nil {
			w.folders = append(w.folders, folder{fd: fd, path: filepath.Join(above.path, name)})
			continue
		}
		if !isLink(above.fd, name) {
			return -1, "", &os.PathError{Op: "open", Path: filepath.Join(above.path, name), Err: err}
		}
		if links++; links > maxLinks {
			return -1, "", &os.PathError{Op: "open", Path: path, Err: unix.ELOOP}
		}
		target, err := w.checkLink(name)
		if err != nil {
			return -1, "", err
		}
		if filepath.IsAbs(target) {
			w.up(1)
		}
		names = append(splitNames(target), names...)
	}
	// The path ends at a folder.
	end := w.folders[len(w.folders)-1]
	if o.folder {
		w.folders = w.folders[:len(w.folders)-1]
		return end.fd, end.path, nil
	}
	fd, err := unix.Openat(end.fd, ".", o.flag|unix.O_CLOEXEC, o.perm)
	if err != nil {
		return -1, "", &os.PathError{Op: "open", Path: end.path, Err: err}
	}
	return fd, end.path, nil
}

// splitNames returns the names of path, which a symbolic link can hold.
func splitNames(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
}

// checkLink reads the symbolic link name in the last folder of the walk, and
// returns where it leads, unless it lies in a folder of the list, or in the
// strict folder, also below them. The folders are looked up only now, once
// the link was read: a program of a sandbox can make a link only in a
// folder that Dagu shared, and Dagu adds a folder to the list before it
// shares it, so a link that was there before is the host's own.
func (w *walker) checkLink(name string) (string, error) {
	above := w.folders[len(w.folders)-1]
	link := filepath.Join(above.path, name)
	target, err := readLink(above.fd, name)
	if err != nil {
		return "", &os.PathError{Op: "readlink", Path: link, Err: err}
	}
	for _, d := range slices.Backward(w.folders) {
		shared, id, err := w.listed(d)
		if err != nil {
			return "", err
		}
		if shared || (w.strict != nil && *w.strict == id) {
			return "", &LinkError{Link: link, Folder: d.path, Shared: shared}
		}
	}
	return target, nil
}

// listed tells whether the folder d of the walk is a folder of the list,
// and returns its identity.
func (w *walker) listed(d folder) (bool, fileID, error) {
	id, _, err := identify(d.fd)
	if err != nil {
		return false, fileID{}, &os.PathError{Op: "stat", Path: d.path, Err: err}
	}
	path, err := pathOf(d.fd, d.path)
	if err != nil {
		return false, fileID{}, err
	}
	shared, err := w.list.has(id.String(), pathEntry(path))
	return shared, id, err
}

// LinkError tells that a path passes through a symbolic link that Dagu does
// not follow for a sandboxed step.
type LinkError struct {
	// Link is the path of the link.
	Link string
	// Folder is the folder that the link lies in, or below.
	Folder string
	// Shared is true when Dagu shared Folder with a sandbox, and false when
	// no link may lie below it.
	Shared bool
}

func (e *LinkError) Error() string {
	if e.Shared {
		return fmt.Sprintf("%s is a symbolic link in %s, which Dagu shared with a sandbox: a program of the sandbox can have made it, so a path of a sandboxed step cannot pass through it", e.Link, e.Folder)
	}
	return fmt.Sprintf("%s is a symbolic link, and a path below %s cannot pass through one", e.Link, e.Folder)
}

// openFolder opens the folder name in dir to walk below it, but not a
// symbolic link to one. With mkdir, it makes the folder with perm if it is
// missing.
func openFolder(dir int, name string, mkdir bool, perm uint32) (int, error) {
	flags := dirFlags | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(dir, name, flags, 0)
	if mkdir && errors.Is(err, unix.ENOENT) {
		if err = unix.Mkdirat(dir, name, perm); err == nil || errors.Is(err, unix.EEXIST) {
			fd, err = unix.Openat(dir, name, flags, 0)
		}
	}
	return fd, err
}

// openLeaf opens name in dir with flag and perm, as openat does, but not a
// symbolic link.
func openLeaf(dir int, name string, flag int, perm uint32) (int, error) {
	fd, err := unix.Openat(dir, name, flag|unix.O_NOFOLLOW|unix.O_CLOEXEC, perm)
	if err != nil {
		return -1, err
	}
	// With O_PATH, Linux opens a link itself.
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		_ = unix.Close(fd)
		return -1, unix.ELOOP
	}
	return fd, nil
}

// isLink tells whether name in dir is a symbolic link, after an open of it
// that does not follow links failed.
func isLink(dir int, name string) bool {
	var st unix.Stat_t
	return unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK
}

// readLink returns the target of the symbolic link name in dir.
func readLink(dir int, name string) (string, error) {
	for size := 256; ; size *= 2 {
		buf := make([]byte, size)
		n, err := unix.Readlinkat(dir, name, buf)
		if err != nil {
			return "", err
		}
		if n < size {
			return string(buf[:n]), nil
		}
	}
}

// list looks entries of the list up.
type list struct {
	dir string
	// fd is the descriptor of dir, or -1 until dir exists.
	fd int
}

// has tells whether the list has an entry of one of names.
func (l *list) has(names ...string) (bool, error) {
	if l.fd < 0 {
		fd, err := unix.Open(l.dir, dirFlags|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			// No folder was shared yet.
			return false, nil
		}
		if err != nil {
			return false, &os.PathError{Op: "open", Path: l.dir, Err: err}
		}
		l.fd = fd
	}
	for _, name := range names {
		var st unix.Stat_t
		err := unix.Fstatat(l.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, unix.ENOENT) {
			return false, &os.PathError{Op: "stat", Path: filepath.Join(l.dir, name), Err: err}
		}
	}
	return false, nil
}

func (l *list) close() {
	if l.fd >= 0 {
		_ = unix.Close(l.fd)
	}
}

// add adds the folder id at path to the list, or records its path anew.
func (f Folders) add(id fileID, path string) error {
	dir := filepath.Join(f.dir, sharedDir)
	entries := []string{filepath.Join(dir, id.String()), filepath.Join(dir, pathEntry(path))}
	text := path + "\x00" + mountPoint(path)
	if listed, err := f.listed(entries, text); err != nil || listed {
		return err
	}
	if err := os.MkdirAll(dir, listDirMode); err != nil {
		return err
	}
	return f.locked(func(count *listCount) error {
		for _, entry := range entries {
			_, err := os.Lstat(entry)
			known := err == nil
			if err := fileutil.WriteFileAtomic(entry, []byte(text), listFileMode); err != nil {
				return err
			}
			if !known {
				count.Entries++
			}
		}
		return nil
	})
}

// listed tells whether each of entries holds text. It reads them under the
// shared lock of the list, so that a sweep does not remove an entry after
// the read, as of a folder that it found gone before the folder came back.
func (f Folders) listed(entries []string, text string) (bool, error) {
	lock, err := os.Open(filepath.Join(f.dir, sharedLockFile))
	if errors.Is(err, fs.ErrNotExist) {
		// No folder was shared yet.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH); err != nil {
		return false, &os.PathError{Op: "flock", Path: lock.Name(), Err: err}
	}
	for _, entry := range entries {
		data, err := os.ReadFile(entry) //nolint:gosec // an entry of the list
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil || string(data) != text {
			return false, err
		}
	}
	return true, nil
}

// mountPoint returns the mount point at or above the folder at path.
func mountPoint(path string) string {
	for !isMountPoint(path) {
		path = filepath.Dir(path)
	}
	return path
}

// isMountPoint tells whether a volume is mounted at path.
func isMountPoint(path string) bool {
	if path == "/" {
		return true
	}
	var st, above unix.Stat_t
	if unix.Lstat(path, &st) != nil || unix.Lstat(filepath.Dir(path), &above) != nil {
		return false
	}
	return st.Dev != above.Dev || isMountRoot(path)
}

// Sweep removes the entries of the folders that are gone, once the list
// has grown enough since the last sweep, and returns their count.
func (f Folders) Sweep() (int, error) {
	removed := 0
	err := f.locked(func(count *listCount) error {
		if count.Entries < count.SweepAt {
			return nil
		}
		live, gone, err := f.sweep()
		if err != nil {
			return err
		}
		removed = gone
		count.Entries, count.SweepAt = live, max(2*live, minSweep)
		return nil
	})
	return removed, err
}

// sweep removes the entries of the folders that are gone, and what an add
// that ended before its rename left. It returns the counts of the entries
// that stay and of those that went.
func (f Folders) sweep() (live, gone int, err error) {
	dir := filepath.Join(f.dir, sharedDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		entry := filepath.Join(dir, e.Name())
		// The name of a temporary file of an add has a dot.
		unfinished := strings.Contains(e.Name(), ".")
		if !unfinished && present(entry) {
			live++
			continue
		}
		if err := os.Remove(entry); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, 0, err
		}
		if !unfinished {
			gone++
		}
	}
	return live, gone, nil
}

// present tells whether the entry of the list at entry stays. One by identity
// stays while its folder is at its path. One by path stays while any folder
// is there, since the identity of the shared one can have changed, and while
// the volume of the folder is not mounted. An entry that cannot be checked
// stays.
func present(entry string) bool {
	data, err := os.ReadFile(entry) //nolint:gosec // an entry of the list
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	path, mount, _ := strings.Cut(string(data), "\x00")
	byPath := filepath.Base(entry) == pathEntry(path)
	id, isDir, err := identifyPath(path)
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENOTDIR):
		return byPath && !isMountPoint(mount)
	case err != nil:
		return true
	case byPath:
		return isDir
	default:
		return filepath.Base(entry) == id.String()
	}
}

// locked runs fn with the lock of the list, and the count that the lock
// file holds, which fn may change. A count that cannot be read, as after a
// crash in its write, is due for a sweep, which counts the entries anew.
func (f Folders) locked(fn func(*listCount) error) error {
	if err := os.MkdirAll(f.dir, listDirMode); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(f.dir, sharedLockFile), os.O_RDWR|os.O_CREATE, listFileMode)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return &os.PathError{Op: "flock", Path: lock.Name(), Err: err}
	}
	data, err := io.ReadAll(lock)
	if err != nil {
		return err
	}
	count := listCount{SweepAt: minSweep}
	if len(data) > 0 && json.Unmarshal(data, &count) != nil {
		count = listCount{}
	}
	before := count
	if err := fn(&count); err != nil {
		return err
	}
	if count == before && len(data) > 0 {
		return nil
	}
	data, err = json.Marshal(count)
	if err != nil {
		return err
	}
	if err := lock.Truncate(0); err != nil {
		return err
	}
	_, err = lock.WriteAt(data, 0)
	return err
}
