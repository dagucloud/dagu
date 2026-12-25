// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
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

// shares mounts the folders and files that the host shares with a command,
// each at its path, in the view of the command: a mount namespace of its
// own, in which it sees the shares of its session and no other. Once the
// command ended, they are no longer at their paths, and init removes the
// folders and files that it made as their mount points once no other view
// needs them. Open files of a share stay usable.
//
// Only init reaches the folder in which the host shares each under its
// name. In the mount namespace of init, where a command without shares and
// excluded folders runs, an empty folder covers it, and a view unmounts it.
// No command undoes either, since none has CAP_SYS_ADMIN.
type shares struct {
	// root is the folder in which the host shares each under its name.
	root string
	// keep is the folder in which the sandbox keeps the excluded folders of
	// each working directory.
	keep string
	// fd is root, which hide opened before it covered it.
	fd int
	// mu guards made.
	mu sync.Mutex
	// made counts, for each folder and file that init made in its mount
	// namespace, as the mount point of a share or on the way to one, the
	// views that use it.
	made map[string]int
}

// view is the mount namespace of a command with shares or excluded folders.
// A thread of init stays in it until leave.
type view struct {
	end, done chan struct{}
	// held are the paths of shares.made that the view uses.
	held map[string]bool
}

func newView() *view {
	return &view{end: make(chan struct{}), done: make(chan struct{}), held: map[string]bool{}}
}

func newShares(root, keep string) *shares {
	return &shares{root: root, keep: keep, fd: -1, made: map[string]int{}}
}

// hide covers the folder of shares, in the mount namespace of init, with an
// empty folder that no program can write to.
func (s *shares) hide() error {
	fd, err := openDir(s.root, false)
	if err != nil {
		return err
	}
	if err := coverEmpty(fd); err != nil {
		closeFD(fd)
		return fmt.Errorf("cover %s: %w", s.root, err)
	}
	s.fd = fd
	return nil
}

// enter calls run in a new view, where it sees each share of list at its
// path, and at each excluded path of dir the folder that the sandbox keeps
// for it there. A process that run starts stays in the view. A share at the
// path of a share above it that shows the same folder already gets no mount
// of its own. The view lasts until leave, unless enter fails.
func (s *shares) enter(list []wire.Share, dir string, exclude []string, run func() error) (*view, error) {
	for _, share := range list {
		if err := checkShare(share); err != nil {
			return nil, err
		}
	}
	// A share above another one comes first, so that the other is found
	// through it.
	list = slices.SortedFunc(slices.Values(list), func(a, b wire.Share) int { return strings.Compare(a.Path, b.Path) })
	v := newView()
	if err := s.prepare(v, list); err != nil {
		s.release(v)
		return nil, err
	}
	started := make(chan error, 1)
	go func() {
		// The thread stays locked, which ends it when the goroutine returns,
		// so that no other goroutine runs in the view. The view ends with
		// the thread unless a process is in it.
		runtime.LockOSThread()
		defer close(v.done)
		mounts, err := s.open(list, dir, exclude, run)
		started <- err
		if err != nil {
			return
		}
		<-v.end
		// A process that the command detached stays in the view: it keeps
		// what it holds open of a share, and no longer finds the share.
		for _, fd := range slices.Backward(mounts) {
			if err := endShare(fd); err != nil {
				log.Printf("end a share: %v", err)
			}
			closeFD(fd)
		}
	}()
	if err := <-started; err != nil {
		<-v.done
		s.release(v)
		return nil, err
	}
	return v, nil
}

// leave takes the shares of v from their paths, and removes each folder
// and file that init made for v and no other view uses now.
func (s *shares) leave(v *view) {
	close(v.end)
	<-v.done
	s.release(v)
}

// prepare makes, in the mount namespace of init, the mount point of each
// share of list that no share above it holds, and the folders on the way
// to it, where they are missing. The view v uses them, also when prepare
// fails.
func (s *shares) prepare(v *view, list []wire.Share) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var tops []string
	for _, share := range list {
		if slices.ContainsFunc(tops, func(top string) bool { return isAtOrBelow(share.Path, top) }) {
			continue
		}
		tops = append(tops, share.Path)
		if err := s.makeMountPoint(v, share); err != nil {
			return fmt.Errorf("share %s: %w", share.Path, err)
		}
	}
	return nil
}

// makeMountPoint makes the mount point of share, of the kind of what the
// host shares, and the folders on the way to it. s.mu is held.
func (s *shares) makeMountPoint(v *view, share wire.Share) error {
	source, st, err := openSource(s.fd, s.root, share)
	if err != nil {
		return err
	}
	closeFD(source)
	p := share.Path
	defer s.hold(v, p)
	parent, made, err := walkDir(path.Dir(p), true)
	for _, dir := range made {
		s.record(dir)
	}
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(p)
	if fileType(st) == unix.S_IFDIR {
		err = unix.Mkdirat(parent, name, 0o755)
	} else {
		var fd int
		fd, err = unix.Openat(parent, name, unix.O_CREAT|unix.O_EXCL|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if err == nil {
			closeFD(fd)
		}
	}
	switch {
	case err == nil:
		s.record(p)
	case !errors.Is(err, unix.EEXIST):
		return fmt.Errorf("make %s: %w", p, err)
	}
	return nil
}

// record notes that init made the folder or file p. When init makes p
// again, as after a program removed it, the views that use p keep using
// it. s.mu is held.
func (s *shares) record(p string) {
	if _, ok := s.made[p]; !ok {
		s.made[p] = 0
	}
}

// hold has the view v use p, and each folder above it, that init made and
// v does not use yet. s.mu is held.
func (s *shares) hold(v *view, p string) {
	for ; p != "/"; p = path.Dir(p) {
		if views, ok := s.made[p]; ok && !v.held[p] {
			s.made[p] = views + 1
			v.held[p] = true
		}
	}
}

// release removes each folder and file that init made for the view v and
// no other view uses now, as removeMade tells.
func (s *shares) release(v *view) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A folder comes after what is in it.
	for _, p := range slices.Backward(slices.Sorted(maps.Keys(v.held))) {
		if s.made[p]--; s.made[p] > 0 {
			continue
		}
		delete(s.made, p)
		if err := removeMade(p); err != nil && !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTEMPTY) {
			log.Printf("remove %s, which init made for shares: %v", p, err)
		}
	}
}

// open makes a view on the calling thread, mounts the shares of list and
// the excluded folders of dir in it, and calls run there. It returns the
// roots of the mounts of shares, by which they end wherever a program moved
// them.
func (s *shares) open(list []wire.Share, dir string, exclude []string, run func() error) ([]int, error) {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return nil, fmt.Errorf("make a mount namespace: %w", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return nil, fmt.Errorf("make the mount namespace private: %w", err)
	}
	mounts, err := s.mount(list)
	if err == nil {
		err = bindExcluded(s.keep, dir, exclude)
	}
	if err == nil {
		err = run()
	}
	if err != nil {
		for _, fd := range mounts {
			closeFD(fd)
		}
		return nil, err
	}
	return mounts, nil
}

// mount mounts each share of list in the view of the calling thread, and
// leaves the folder of shares unreachable there.
func (s *shares) mount(list []wire.Share) ([]int, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if err := unix.Unmount(s.root, unix.UMOUNT_NOFOLLOW); err != nil {
		return nil, fmt.Errorf("uncover %s: %w", s.root, err)
	}
	root, err := openDir(s.root, false)
	if err != nil {
		return nil, err
	}
	defer closeFD(root)
	var mounts []int
	for _, share := range list {
		fd, err := bindShare(root, s.root, share)
		if err != nil {
			return mounts, fmt.Errorf("share %s: %w", share.Path, err)
		}
		if fd >= 0 {
			mounts = append(mounts, fd)
		}
	}
	if err := unix.Unmount(s.root, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil {
		return mounts, fmt.Errorf("unmount %s: %w", s.root, err)
	}
	return mounts, nil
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

// isAtOrBelow reports whether the path p is top or below it.
func isAtOrBelow(p, top string) bool {
	return p == top || strings.HasPrefix(p, top+"/")
}

// bindShare mounts what the host shared under the share's name in the
// folder root, at the path p, at the share's path, unless that path shows it
// already. It returns the root of the new mount as O_PATH, or -1.
func bindShare(root int, p string, share wire.Share) (int, error) {
	source, st, err := openSource(root, p, share)
	if err != nil {
		return -1, err
	}
	defer closeFD(source)
	parent, err := openDir(path.Dir(share.Path), false)
	if err != nil {
		return -1, err
	}
	defer closeFD(parent)
	name := path.Base(share.Path)
	target, shown, err := openAt(parent, share.Path, name)
	if err != nil {
		return -1, err
	}
	defer closeFD(target)
	// The device and the inode name a file.
	if shown.Dev == st.Dev && shown.Ino == st.Ino {
		return -1, nil
	}
	if fileType(shown) != fileType(st) {
		return -1, fmt.Errorf("%s is in the way of the share: %w", share.Path, kindError(fileType(shown)))
	}
	if err := bind(source, target); err != nil {
		return -1, err
	}
	mounted, _, err := openAt(parent, share.Path, name)
	return mounted, err
}

// openSource opens what the host shared under the share's name in the
// folder root, at the path p, as O_PATH, and returns its status.
func openSource(root int, p string, share wire.Share) (int, unix.Stat_t, error) {
	source, st, err := openShare(root, p, share.Name)
	if err != nil {
		return -1, st, fmt.Errorf("the host did not share %s: %w", share.Name, err)
	}
	if kind := fileType(st); kind != unix.S_IFDIR && kind != unix.S_IFREG {
		closeFD(source)
		return -1, st, fmt.Errorf("the host shared %s, which is neither a folder nor a file", share.Name)
	}
	// Mounted, a removed folder or file would show nothing of the host, and
	// what a command writes there would not reach it. Linux refuses to
	// mount one, gVisor does not.
	switch removed, err := wasRemoved(source, path.Join(p, share.Name)); {
	case err != nil:
		closeFD(source)
		return -1, st, err
	case removed:
		closeFD(source)
		return -1, st, fmt.Errorf("the host removed what it shared as %s", share.Name)
	}
	return source, st, nil
}

// removeMade removes p, which follows no symbolic link, if it is an empty
// folder or file, as init made it. One that a program put a file in or
// wrote to stays.
func removeMade(p string) error {
	parent, err := openDir(path.Dir(p), false)
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(p)
	fd, st, err := openAt(parent, p, name)
	if err != nil {
		return err
	}
	closeFD(fd)
	switch {
	case fileType(st) == unix.S_IFDIR:
		return unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
	case fileType(st) == unix.S_IFREG && st.Size == 0:
		return unix.Unlinkat(parent, name, 0)
	}
	return nil
}

// openShare opens what the host shared under name in the folder root, at
// the path p, as O_PATH. It follows no symbolic link.
func openShare(root int, p, name string) (int, unix.Stat_t, error) {
	folder, file, ok := strings.Cut(name, "/")
	if !ok {
		return openAt(root, path.Join(p, name), name)
	}
	dir, st, err := openAt(root, path.Join(p, folder), folder)
	if err != nil {
		return -1, st, err
	}
	defer closeFD(dir)
	if fileType(st) != unix.S_IFDIR {
		return -1, st, fmt.Errorf("%s: %w", path.Join(p, folder), kindError(fileType(st)))
	}
	return openAt(dir, path.Join(p, name), file)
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

// openDir opens the folder p, an absolute and clean path, as O_PATH. With
// create, it makes each folder of p that is missing.
//
// openDir follows no symbolic link, so that a link that a program made, in a
// shared folder or elsewhere, cannot lead a mount or a new folder elsewhere.
func openDir(p string, create bool) (int, error) {
	fd, _, err := walkDir(p, create)
	return fd, err
}

// walkDir is openDir, and also returns the paths of the folders that it
// made, in order, also when it fails.
func walkDir(p string, create bool) (int, []string, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, err
	}
	var made []string
	walked := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(p, "/"), "/") {
		if name == "" {
			continue
		}
		walked = path.Join(walked, name)
		if create {
			switch err := unix.Mkdirat(fd, name, 0o755); {
			case err == nil:
				made = append(made, walked)
			case !errors.Is(err, unix.EEXIST):
				closeFD(fd)
				return -1, made, fmt.Errorf("make %s: %w", walked, err)
			}
		}
		next, st, err := openAt(fd, walked, name)
		closeFD(fd)
		if err != nil {
			return -1, made, err
		}
		if fileType(st) != unix.S_IFDIR {
			closeFD(next)
			return -1, made, fmt.Errorf("%s: %w", walked, kindError(fileType(st)))
		}
		fd = next
	}
	return fd, made, nil
}

// openAt opens name in the folder dir as O_PATH, without following a symbolic
// link, and returns its status. walked is the path of name, for errors.
func openAt(dir int, walked, name string) (int, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(dir, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, st, fmt.Errorf("open %s: %w", walked, err)
	}
	if err := unix.Fstat(fd, &st); err != nil {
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

// endShare takes the share whose mount root fd shows, as O_PATH, from its
// path. A folder gets an empty one over it: an unmount would also detach
// the mounts in it, as the folder of the sandbox at an excluded path, from
// a process that holds the folder, which would then find the host's folder
// there. A file holds no mount, and is unmounted.
func endShare(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if fileType(st) == unix.S_IFDIR {
		return coverEmpty(fd)
	}
	return unix.Unmount(fdPath(fd), unix.MNT_DETACH)
}

// coverEmpty mounts, over the folder that fd shows as O_PATH, an empty
// folder that no program can write to.
func coverEmpty(fd int) error {
	return unix.Mount("tmpfs", fdPath(fd), "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0555")
}

// bind mounts what source shows at target, both open as O_PATH.
func bind(source, target int) error {
	return unix.Mount(fdPath(source), fdPath(target), "", unix.MS_BIND|unix.MS_REC, "")
}

func fdPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

func closeFD(fd int) { _ = unix.Close(fd) }
