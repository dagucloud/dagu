// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// excludeRoot keeps the excluded folders, as keptAt places them.
const excludeRoot = "/.dagu/exclude"

// stageArg is the argument with which init starts a copy of itself that
// makes the stage, as shares describes, and ends once its input does.
const stageArg = "stage"

// slotName is the name of the folder of the stage in which init puts the
// mounts of a view together.
const slotName = "slot"

// shares mounts the folders and files that the host shares with a command,
// each at its path, in the view of the command: a mount namespace of its
// own, in which it sees the shares of its session and no other. Once the
// command ended, they are no longer at their paths, and init removes the
// folders and files that it made as their mount points once no other view
// needs them. A process that holds a folder or a file of a share keeps it,
// with the excluded folders and the shares in it.
//
// A view can also have symbolic links, which init makes in the files of the
// sandbox, where every command sees them, and removes as it removes mount
// points. A link to a share leads nowhere outside the view.
//
// Only init reaches the folder in which the host shares each under its
// name. In the mount namespace of init, where a command without shares and
// excluded folders runs, an empty folder covers it. No command undoes this,
// since none has CAP_SYS_ADMIN.
//
// Init puts the mounts of a view together in the slot of the stage, a mount
// namespace that a user namespace of its own owns, and makes the view as a
// copy of the stage. When a process of another user namespace than the
// owner of a mount namespace copies it, the kernel locks each mount of the
// copy to the mount that it is on: it cannot be unmounted on its own, and
// stays on that mount when that one is unmounted with MNT_DETACH, or ends
// with the last process of its mount namespace. So no process reveals what
// a locked mount covers. Init then mounts each share at its path in the
// view, from the copy of the slot, with the locked mounts in it, L below:
//
//	stage                              view, a copy of the stage
//	/.dagu/shares  an empty folder     /.dagu/shares  an empty folder   L
//	  under it, slot                     under it, slot                 L
//	    /work  share 1                     /work  share 1               L
//	      node_modules  excluded             node_modules  excluded     L
//	                                   /work  share 1
//	                                     node_modules  excluded         L
//
// At the end, init unmounts each share at its path. A process that holds
// a folder of the share, such as one that the command left in a mount
// namespace of its own, keeps the folder of the sandbox at an excluded path
// in it, and never finds the host's folder there.
type shares struct {
	// root is the folder in which the host shares each under its name.
	root string
	// keep is the folder in which the sandbox keeps the excluded folders.
	keep string
	// stage is the mount namespace in which init puts the mounts of a view
	// together.
	stage int
	// fd is root on the stage.
	fd int
	// answersRemovals has init answer the removal of the excluded folders
	// of a view, which the kernel of the VM lets it do, and gVisor not.
	answersRemovals bool
	// slots is the folder on the stage, under the empty folder at root,
	// that holds the slot.
	slots int
	// stageMu keeps one view at a time on the stage.
	stageMu sync.Mutex
	// trashMu keeps one deletion at a time in the trash of keep.
	trashMu sync.Mutex
	// mu guards made and links.
	mu sync.Mutex
	// made counts, for each folder, file, and link that init made in its
	// mount namespace, as the mount point of a share or on the way to one,
	// or as a link of a view, the views that use it.
	made map[string]int
	// links holds the target of each link of made.
	links map[string]string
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
	return &shares{root: root, keep: keep, stage: -1, fd: -1, slots: -1, made: map[string]int{}, links: map[string]string{}}
}

// hide makes the stage, and covers the folder of shares, in the mount
// namespace of init, with an empty folder that no program can write to.
func (s *shares) hide() error {
	stage, err := newStage()
	if err != nil {
		return fmt.Errorf("make the stage: %w", err)
	}
	s.stage = stage
	if err := s.onStage(s.setStage); err != nil {
		return fmt.Errorf("set the stage: %w", err)
	}
	fd, err := openDir(s.root, false)
	if err != nil {
		return err
	}
	defer closeFD(fd)
	if err := coverEmpty(fd); err != nil {
		return fmt.Errorf("cover %s: %w", s.root, err)
	}
	return nil
}

// newStage returns, as a descriptor, a copy of the mount namespace of init
// that a new user namespace owns. A copy of init, started with stageArg,
// makes both, and ends once newStage opened the copy.
func newStage() (int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return -1, err
	}
	defer func() { _ = w.Close() }()
	attr := &syscall.ProcAttr{
		Files: []uintptr{r.Fd()},
		Sys:   &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS},
	}
	pid, err := syscall.ForkExec("/proc/self/exe", []string{os.Args[0], stageArg}, attr) //nolint:gosec // a copy of init.
	_ = r.Close()
	if err != nil {
		return -1, err
	}
	return unix.Open("/proc/"+strconv.Itoa(pid)+"/ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
}

// holdStage keeps the stage, in the copy of init that newStage starts, until
// its input ends.
func holdStage() {
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// onStage calls f on a thread of its own on the stage, and returns what f
// returns.
func (s *shares) onStage(f func() error) error {
	done := make(chan error, 1)
	go func() {
		// The thread stays locked, which ends it with the goroutine.
		runtime.LockOSThread()
		done <- s.enterStage(f)
	}()
	return <-done
}

// enterStage moves the calling thread to the stage, and calls f there.
func (s *shares) enterStage(f func() error) error {
	// The kernel moves no thread that shares its root folder and working
	// directory with another to another mount namespace.
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("unshare the root of the thread: %w", err)
	}
	if err := unix.Setns(s.stage, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("enter the stage: %w", err)
	}
	return f()
}

// setStage opens the folder of shares on the stage, and covers it with the
// folder that holds the slot, under an empty folder that no program can
// write to. It runs on the stage.
func (s *shares) setStage() error {
	// No mount of init reaches the stage, nor one of the stage init.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make the stage private: %w", err)
	}
	fd, err := openDir(s.root, false)
	if err != nil {
		return err
	}
	s.fd = fd
	if err := mountTmpfs(fdPath(fd)); err != nil {
		return fmt.Errorf("cover %s: %w", s.root, err)
	}
	slots, err := openDir(s.root, false)
	if err != nil {
		return err
	}
	s.slots = slots
	if err := unix.Mkdirat(slots, slotName, 0o700); err != nil {
		return fmt.Errorf("make the slot: %w", err)
	}
	if err := coverEmpty(slots); err != nil {
		return fmt.Errorf("cover the slot: %w", err)
	}
	return nil
}

// enter calls run in a new view, where it sees each share of list at its
// path, an empty folder that no program can write to at each path of
// hidden, each link of links, which must lie in no share, and at each
// excluded path of dir, which must lie in a share, the folder that the
// sandbox keeps for it there. A process that run starts stays in the view.
// A share at the path of a share above it that shows the same folder
// already gets no mount of its own. The view lasts until leave, unless
// enter fails.
func (s *shares) enter(list []wire.Share, hidden []string, links []wire.Link, dir string, exclude []string, run func() error) (*view, error) {
	for _, share := range list {
		if err := checkShare(share); err != nil {
			return nil, err
		}
	}
	for _, entry := range exclude {
		if p := path.Join(dir, entry); !slices.ContainsFunc(list, func(share wire.Share) bool { return isAtOrBelow(p, share.Path) }) {
			return nil, fmt.Errorf("the excluded path %s lies in no share", p)
		}
	}
	for _, p := range hidden {
		if err := wire.CheckSharePath(p); err != nil {
			return nil, fmt.Errorf("the host hid %q: %w", p, err)
		}
		list = append(list, hiddenShare(p))
	}
	// A share above another one comes first, so that the other is found
	// through it, and a hidden folder after a share at its path, which it
	// hides.
	list = slices.SortedStableFunc(slices.Values(list), func(a, b wire.Share) int { return strings.Compare(a.Path, b.Path) })
	for _, link := range links {
		if err := checkLink(link, list); err != nil {
			return nil, err
		}
	}
	v := newView()
	if err := s.prepare(v, list, links); err != nil {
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
// share of list that no share above it holds, and each link of links, with
// the folders on the way to them, where they are missing. The view v uses
// them, also when prepare fails.
func (s *shares) prepare(v *view, list []wire.Share, links []wire.Link) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, share := range tops(list) {
		if err := s.makeMountPoint(v, share); err != nil {
			return fmt.Errorf("%s: %w", describe(share), err)
		}
	}
	for _, link := range links {
		if err := s.makeLink(v, link); err != nil {
			return fmt.Errorf("link %s: %w", link.Path, err)
		}
	}
	return nil
}

// makeLink makes link, and the folders on the way to it, where nothing is
// at its path. A link to the same target there is one that init made, for
// another view, or for a command of a run of the sandbox that stopped while
// the command ran, and v uses it too. Anything else there, such as a file
// that a program of the sandbox wrote, stays as it is. s.mu is held.
func (s *shares) makeLink(v *view, link wire.Link) error {
	root, err := openDir("/", false)
	if err != nil {
		return err
	}
	defer closeFD(root)
	defer s.hold(v, link.Path)
	parent, made, err := walkDir(root, path.Dir(link.Path), true)
	for _, p := range made {
		s.record(p)
	}
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(link.Path)
	switch err := unix.Symlinkat(link.Target, parent, name); {
	case errors.Is(err, unix.EEXIST):
		target, err := readLink(parent, name)
		if errors.Is(err, unix.EINVAL) || err == nil && target != link.Target {
			return nil
		}
		if err != nil {
			return err
		}
	case err != nil:
		return err
	}
	s.record(link.Path)
	s.links[link.Path] = link.Target
	return nil
}

// makeMountPoint makes the mount point of share, of the kind of what the
// host shares, or a folder for a hidden one, and the folders on the way to
// it. s.mu is held.
func (s *shares) makeMountPoint(v *view, share wire.Share) error {
	kind := uint32(unix.S_IFDIR)
	if !isHidden(share) {
		source, st, err := openSource(s.fd, s.root, share)
		if err != nil {
			return err
		}
		closeFD(source)
		kind = fileType(st)
	}
	root, err := openDir("/", false)
	if err != nil {
		return err
	}
	defer closeFD(root)
	defer s.hold(v, share.Path)
	made, err := makePath(root, share.Path, kind)
	for _, p := range made {
		s.record(p)
	}
	return err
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
		remove := removeMade
		if target, ok := s.links[p]; ok {
			delete(s.links, p)
			remove = func(p string) error { return removeLink(p, target) }
		}
		if err := remove(p); err != nil && !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTEMPTY) {
			log.Printf("remove %s, which init made for shares: %v", p, err)
		}
	}
}

// open makes a view on the calling thread, mounts the shares of list and
// the excluded folders of dir in it, and calls run there. It returns the
// roots of the mounts of shares at their paths, by which they end wherever
// a program moved them.
func (s *shares) open(list []wire.Share, dir string, exclude []string, run func() error) ([]int, error) {
	var copied int
	var excluded []excludedFolder
	err := s.enterStage(func() (err error) {
		copied, excluded, err = s.copyStage(list, dir, exclude)
		return err
	})
	if err != nil {
		return nil, err
	}
	mounts, err := mountTops(copied, list)
	closeFD(copied)
	if err == nil && s.answersRemovals && len(excluded) > 0 {
		err = s.answerRemovals(list, excluded)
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

// copyStage puts the shares of list and the excluded folders of dir together
// in the slot, moves the calling thread from the stage to a copy of the
// stage, its view, and empties the slot of the stage again. It returns the
// slot of the view as O_PATH, and the excluded folders that the view shows.
func (s *shares) copyStage(list []wire.Share, dir string, exclude []string) (int, []excludedFolder, error) {
	s.stageMu.Lock()
	defer s.stageMu.Unlock()
	slot, err := s.mountSlot()
	if err != nil {
		return -1, nil, err
	}
	defer closeFD(slot)
	excluded, err := s.fill(slot, list, dir, exclude)
	if err != nil {
		return -1, nil, errors.Join(err, s.emptySlot(slot))
	}
	view, copied, err := copySlot(slot)
	if err != nil {
		return -1, nil, errors.Join(err, s.emptySlot(slot))
	}
	defer closeFD(view)
	if err := errors.Join(s.emptySlot(slot), unix.Setns(view, unix.CLONE_NEWNS)); err != nil {
		closeFD(copied)
		return -1, nil, err
	}
	return copied, excluded, nil
}

// mountSlot mounts an empty file system at the slot of the stage, and
// returns its root as O_PATH. It runs on the stage.
func (s *shares) mountSlot() (int, error) {
	// The path leads under the cover of the folder of the slot.
	at := fdPath(s.slots) + "/" + slotName
	if err := mountTmpfs(at); err != nil {
		return -1, fmt.Errorf("mount the slot: %w", err)
	}
	slot, _, err := openAt(s.slots, at, slotName)
	if err != nil {
		return -1, errors.Join(err, unix.Unmount(at, unix.MNT_DETACH))
	}
	return slot, nil
}

// copySlot moves the calling thread from the stage to a copy of it. It
// returns the copy, and its slot as O_PATH.
func copySlot(slot int) (int, int, error) {
	// The copy has the working directory of the thread at its slot.
	if err := unix.Fchdir(slot); err != nil {
		return -1, -1, err
	}
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return -1, -1, fmt.Errorf("make a mount namespace: %w", err)
	}
	copied, err := unix.Open(".", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, -1, err
	}
	view, err := unix.Open("/proc/thread-self/ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		closeFD(copied)
		return -1, -1, err
	}
	return view, copied, nil
}

// emptySlot moves the calling thread to the stage, and unmounts the file
// system of slot there.
func (s *shares) emptySlot(slot int) error {
	if err := unix.Setns(s.stage, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("enter the stage: %w", err)
	}
	if err := unix.Unmount(fdPath(slot), unix.MNT_DETACH); err != nil {
		return fmt.Errorf("empty the slot: %w", err)
	}
	return nil
}

// fill mounts each share of list at its path below slot, as in a view, and
// at each excluded path of dir the folder that the sandbox keeps for it,
// which it returns. It runs on the stage.
func (s *shares) fill(slot int, list []wire.Share, dir string, exclude []string) ([]excludedFolder, error) {
	topShares := tops(list)
	for _, share := range list {
		top := slices.ContainsFunc(topShares, func(t wire.Share) bool { return t.Path == share.Path })
		if err := s.place(slot, share, top); err != nil {
			return nil, fmt.Errorf("%s: %w", describe(share), err)
		}
	}
	return bindExcluded(slot, s.keep, dir, exclude)
}

// place mounts share at its path below slot, unless the path shows it
// already. For a share that no share above it holds, it makes the mount
// point and the folders on the way to it first.
func (s *shares) place(slot int, share wire.Share, top bool) error {
	if isHidden(share) {
		return hideAt(slot, share.Path, top)
	}
	source, st, err := openSource(s.fd, s.root, share)
	if err != nil {
		return err
	}
	defer closeFD(source)
	if top {
		if _, err := makePath(slot, share.Path, fileType(st)); err != nil {
			return err
		}
	}
	fd, err := bindAt(source, st, slot, share.Path)
	if fd >= 0 {
		closeFD(fd)
	}
	return err
}

// mountTops mounts each share of list that no share above it holds at its
// path, in the view of the calling thread, from the folder copied, which
// shows each share at its path below it. It returns the roots of the new
// mounts as O_PATH, also when it fails.
func mountTops(copied int, list []wire.Share) ([]int, error) {
	root, err := openDir("/", false)
	if err != nil {
		return nil, err
	}
	defer closeFD(root)
	var mounts []int
	for _, share := range tops(list) {
		fd, err := mountCopied(copied, root, share.Path)
		if err != nil {
			return mounts, fmt.Errorf("%s: %w", describe(share), err)
		}
		if fd >= 0 {
			mounts = append(mounts, fd)
		}
	}
	return mounts, nil
}

// mountCopied mounts what the path p shows below the folder copied, with
// what is mounted in it, at p below the folder root, as bindAt does.
func mountCopied(copied, root int, p string) (int, error) {
	parent, _, err := walkDir(copied, path.Dir(p), false)
	if err != nil {
		return -1, err
	}
	source, st, err := openAt(parent, p, path.Base(p))
	closeFD(parent)
	if err != nil {
		return -1, err
	}
	defer closeFD(source)
	return bindAt(source, st, root, p)
}

// tops returns each share of list, which is sorted by path, that no share
// above it, nor one before it at its path, holds.
func tops(list []wire.Share) []wire.Share {
	var tops []wire.Share
	for _, share := range list {
		if !slices.ContainsFunc(tops, func(top wire.Share) bool { return isAtOrBelow(share.Path, top.Path) }) {
			tops = append(tops, share)
		}
	}
	return tops
}

// hiddenShare is the share of a view at which a command sees an empty
// folder that no program can write to. It has no name, which each share of
// the host has.
func hiddenShare(p string) wire.Share { return wire.Share{Path: p} }

// isHidden reports whether share is a hidden folder.
func isHidden(share wire.Share) bool { return share.Name == "" }

// describe names share in an error.
func describe(share wire.Share) string {
	if isHidden(share) {
		return "hide " + share.Path
	}
	return "share " + share.Path
}

// hideAt mounts, at the folder p below slot, an empty folder that no
// program can write to. For a path that no share above it holds, it makes
// the folder and the folders on the way to it first.
func hideAt(slot int, p string, top bool) error {
	if top {
		if _, err := makePath(slot, p, unix.S_IFDIR); err != nil {
			return err
		}
	}
	fd, _, err := walkDir(slot, p, false)
	if err != nil {
		return err
	}
	defer closeFD(fd)
	return coverEmpty(fd)
}

// checkLink returns why init makes no link, or nil. A link lies at an
// absolute, clean path where a share could, but in none of list, where it
// would reach the host or a hidden folder, or be covered. It leads to an
// absolute, clean path.
func checkLink(link wire.Link, list []wire.Share) error {
	if err := wire.CheckSharePath(link.Path); err != nil {
		return fmt.Errorf("the link %q: %w", link.Path, err)
	}
	if !path.IsAbs(link.Target) || path.Clean(link.Target) != link.Target {
		return fmt.Errorf("the link %s leads to %q, which is not an absolute, clean path", link.Path, link.Target)
	}
	for _, share := range list {
		if isAtOrBelow(link.Path, share.Path) {
			return fmt.Errorf("the link %s lies in the shared or hidden folder %s", link.Path, share.Path)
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

// isAtOrBelow reports whether the path p is top or below it.
func isAtOrBelow(p, top string) bool {
	return p == top || strings.HasPrefix(p, top+"/")
}

// bindAt mounts what source shows as O_PATH, whose status is st, at the
// path p below the folder base, unless p shows it already. It returns the
// root of the new mount as O_PATH, or -1.
func bindAt(source int, st unix.Stat_t, base int, p string) (int, error) {
	parent, _, err := walkDir(base, path.Dir(p), false)
	if err != nil {
		return -1, err
	}
	defer closeFD(parent)
	name := path.Base(p)
	target, shown, err := openAt(parent, p, name)
	if err != nil {
		return -1, err
	}
	defer closeFD(target)
	// The device and the inode name a file.
	if shown.Dev == st.Dev && shown.Ino == st.Ino {
		return -1, nil
	}
	if fileType(shown) != fileType(st) {
		return -1, fmt.Errorf("%s is in the way: %w", p, kindError(fileType(shown)))
	}
	if err := bind(source, target); err != nil {
		return -1, err
	}
	mounted, _, err := openAt(parent, p, name)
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

// removeLink removes the symbolic link p, which follows no symbolic link on
// its way, if it still leads to target, as init made it. Anything that a
// program put in its place stays.
func removeLink(p, target string) error {
	parent, err := openDir(path.Dir(p), false)
	if err != nil {
		return err
	}
	defer closeFD(parent)
	name := path.Base(p)
	switch got, err := readLink(parent, name); {
	case errors.Is(err, unix.EINVAL), err == nil && got != target:
		return nil
	case err != nil:
		return err
	}
	return unix.Unlinkat(parent, name, 0)
}

// readLink returns where the symbolic link name in the folder dir leads. It
// fails with EINVAL for a name that is no symbolic link.
func readLink(dir int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dir, name, buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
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

// excludedFolder is an excluded path of a view, at which the view shows the
// folder that the sandbox keeps for it.
type excludedFolder struct {
	path string
	kept fileID
}

// bindExcluded mounts, at each entry of exclude below dir, which must be a
// folder, the folder that the sandbox keeps for it below root, and returns
// them. It leaves out an entry that is gone: the host found or made each as
// the command started, and a program of the host or of another step can
// have removed one since. dir is a path below the folder base, and root one
// below the root folder. It changes the mount namespace of the calling
// thread only.
func bindExcluded(base int, root, dir string, exclude []string) ([]excludedFolder, error) {
	var bound []excludedFolder
	for _, entry := range exclude {
		p := path.Join(dir, entry)
		target, _, err := walkDir(base, p, false)
		switch {
		case errors.Is(err, unix.ENOENT):
			continue
		case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
			return nil, fmt.Errorf("the excluded path %s is a file or a symbolic link", p)
		case err != nil:
			return nil, err
		}
		source, err := openDir(keptAt(root, p), true)
		if err != nil {
			closeFD(target)
			return nil, err
		}
		kept, _, err := statID(source, "")
		if err == nil {
			err = bind(source, target)
		}
		closeFD(source)
		closeFD(target)
		if err != nil {
			return nil, fmt.Errorf("exclude %s: %w", p, err)
		}
		bound = append(bound, excludedFolder{path: p, kept: kept})
	}
	return bound, nil
}

// keptAt returns where the sandbox keeps the excluded folder at the path p
// below root: one folder for each path, whatever working directory a
// command has, in a folder for the folder that holds p, under the name of
// p.
func keptAt(root, p string) string {
	return path.Join(root, keptName(path.Dir(p)), path.Base(p))
}

// keptName is the name of the folder in which the sandbox keeps the excluded
// folders in the folder dir of the host.
func keptName(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:])
}

// openDir opens the folder p, an absolute and clean path, as O_PATH. With
// create, it makes each folder of p that is missing.
//
// openDir follows no symbolic link, so that a link that a program made, in a
// shared folder or elsewhere, cannot lead a mount or a new folder elsewhere.
func openDir(p string, create bool) (int, error) {
	root, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer closeFD(root)
	fd, _, err := walkDir(root, p, create)
	return fd, err
}

// walkDir is openDir for the path p below the folder base, and also returns
// the paths of the folders that it made, in order, also when it fails.
func walkDir(base int, p string, create bool) (int, []string, error) {
	fd, err := unix.Openat(base, ".", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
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

// makePath makes the folder or the empty file p, of the kind kind, below the
// folder base, and the folders on the way to it, where they are missing. It
// returns the paths of what it made, in order, also when it fails.
func makePath(base int, p string, kind uint32) ([]string, error) {
	parent, made, err := walkDir(base, path.Dir(p), true)
	if err != nil {
		return made, err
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
	switch {
	case err == nil:
		made = append(made, p)
	case !errors.Is(err, unix.EEXIST):
		return made, fmt.Errorf("make %s: %w", p, err)
	}
	return made, nil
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
// path. The mounts in it are locked to it, and stay with it for a process
// that holds it.
func endShare(fd int) error {
	return unix.Unmount(fdPath(fd), unix.MNT_DETACH)
}

// mountTmpfs mounts an empty file system in memory at the folder at.
func mountTmpfs(at string) error {
	return unix.Mount("tmpfs", at, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0700")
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
