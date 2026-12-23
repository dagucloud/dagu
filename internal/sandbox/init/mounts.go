// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// excludeRoot keeps the excluded folders of each working directory.
const excludeRoot = "/.dagu/exclude"

// shares are the paths at which init mounted a shared folder or file. They
// stay mounted until the sandbox stops, so that no step loses the open files
// of another.
type shares struct {
	mu      sync.Mutex
	mounted []string
}

// mount mounts each share at its path, unless a share mounted before already
// shows it.
func (s *shares) mount(list []wire.Share) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, share := range list {
		if err := checkShare(share); err != nil {
			return err
		}
		if s.shown(share.Path) {
			continue
		}
		if err := bindShare(share); err != nil {
			return fmt.Errorf("share %s: %w", share.Path, err)
		}
		s.mounted = append(s.mounted, share.Path)
	}
	return nil
}

// shown reports whether p is at or below a mounted share.
func (s *shares) shown(p string) bool {
	for _, m := range s.mounted {
		if p == m || strings.HasPrefix(p, m+"/") {
			return true
		}
	}
	return false
}

// systemPaths are the paths at and below which a share would hide what the
// sandbox needs.
var systemPaths = []string{"/.dagu", "/proc", "/sys", "/dev"}

func checkShare(share wire.Share) error {
	if share.Name == "" || share.Name == "." || share.Name == ".." || strings.Contains(share.Name, "/") {
		return fmt.Errorf("the host shared %q under the name %q, which is not a name of a file", share.Path, share.Name)
	}
	if !path.IsAbs(share.Path) || path.Clean(share.Path) != share.Path || share.Path == "/" {
		return fmt.Errorf("the host shared %q, which is not an absolute path below the root", share.Path)
	}
	for _, p := range systemPaths {
		if share.Path == p || strings.HasPrefix(share.Path, p+"/") {
			return fmt.Errorf("the host shared %q, where the sandbox keeps %s", share.Path, p)
		}
	}
	return nil
}

// bindShare mounts what the host shared under the share's name at the share's
// path, which it makes if it is missing.
func bindShare(share wire.Share) error {
	root, err := openDir(wire.ShareRoot, false)
	if err != nil {
		return err
	}
	defer closeFD(root)
	source, err := unix.Openat(root, share.Name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("the host did not share %s: %w", share.Name, err)
	}
	defer closeFD(source)
	var st unix.Stat_t
	if err := unix.Fstat(source, &st); err != nil {
		return err
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return fmt.Errorf("the host shared %s, which is neither a folder nor a file", share.Name)
	}

	parent, err := openDir(path.Dir(share.Path), true)
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(share.Path)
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
		return err
	}
	target, targetKind, err := openAt(parent, share.Path, name)
	if err != nil {
		return err
	}
	defer closeFD(target)
	if targetKind != kind {
		return fmt.Errorf("%s is in the way of the share: %w", share.Path, kindError(targetKind))
	}
	return bind(source, target)
}

// checkExclude reports whether entry is a path below a working directory.
func checkExclude(entry string) error {
	if entry == "" || path.IsAbs(entry) || path.Clean(entry) != entry || entry == "." || entry == ".." || strings.HasPrefix(entry, "../") {
		return fmt.Errorf("the excluded folder %q is not a path below the working directory", entry)
	}
	return nil
}

// bindExcluded mounts, at each entry of exclude below dir, which must be a
// folder, the folder that the sandbox keeps for it. It changes the mount
// namespace of the calling thread only.
func bindExcluded(dir string, exclude []string) error {
	sum := sha256.Sum256([]byte(dir))
	keep := path.Join(excludeRoot, hex.EncodeToString(sum[:]))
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
// create, it makes each folder of p that is missing.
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
		walked = path.Join(walked, name)
		if create {
			if err := unix.Mkdirat(fd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				closeFD(fd)
				return -1, fmt.Errorf("make %s: %w", walked, err)
			}
		}
		next, kind, err := openAt(fd, walked, name)
		closeFD(fd)
		if err != nil {
			return -1, err
		}
		if kind != unix.S_IFDIR {
			closeFD(next)
			return -1, fmt.Errorf("%s: %w", walked, kindError(kind))
		}
		fd = next
	}
	return fd, nil
}

// openAt opens name in the folder dir as O_PATH, without following a symbolic
// link, and returns its type, the S_IFMT bits of its mode. walked is the path
// of name, for errors.
func openAt(dir int, walked, name string) (int, uint32, error) {
	fd, err := unix.Openat(dir, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, 0, fmt.Errorf("open %s: %w", walked, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		closeFD(fd)
		return -1, 0, err
	}
	return fd, st.Mode & unix.S_IFMT, nil
}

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
