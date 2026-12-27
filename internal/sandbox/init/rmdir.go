// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// A command cannot remove an excluded folder, which is a mount in its view,
// nor the folder that holds it, where the host's folder is still. In the VM,
// init answers these removals for the programs of a view that run as root of
// the sandbox, so that rm -rf and git worktree remove work there as on the
// host (Spec 117, "Excluded Folders"):
//
//	rmdir of            init
//	an excluded folder  answers success when the folder of the sandbox is
//	                    empty, and leaves it at its place, or else fails
//	                    with ENOTEMPTY
//	a folder that       removes the host's excluded folders in it, which
//	holds nothing but   must be empty, and lets the kernel remove the folder
//	empty excluded      as the program asked; one that is not empty fails
//	folders             the call with ENOTEMPTY
//
// The kernel removes the mount of an excluded folder in every view once
// init removed the host's folder below it, from its own mount namespace, in
// which nothing is mounted there. Init never does so for the excluded folder
// alone: the program could make a new folder there and write to the host's
// folder what belongs to the sandbox's. The folder that holds it goes in the
// same call.
//
// A seccomp filter reports these calls to init. Any other call, and one that
// init does not answer, goes on in the kernel as the program made it. gVisor
// has no such filter.
//
// A program may change its call while init reads it, or the folders that it
// names. The kernel then removes another folder than init looked at, or
// none, and the program can lose an excluded folder of its own view. It
// gains no right: init removes only empty folders, in a folder that the
// program asked to remove and could remove itself.

// unlinkatARM64 is the number of unlinkat on arm64, the only kind of machine
// of the VM, whose Linux removes a folder with unlinkat and AT_REMOVEDIR and
// has no rmdir.
const unlinkatARM64 = 35

// Offsets in struct seccomp_data of <linux/seccomp.h>.
const (
	seccompNR    = 0
	seccompArch  = 4
	seccompFlags = 16 + 2*8 // the lower half of args[2] on arm64
)

// rmdirFilter reports to init each unlinkat whose flags are AT_REMOVEDIR
// alone, and lets any other call go on, as one with a flag that the kernel
// refuses.
var rmdirFilter = []unix.SockFilter{
	{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompArch},
	{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.AUDIT_ARCH_AARCH64, Jf: 5},
	{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompNR},
	{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unlinkatARM64, Jf: 3},
	{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: seccompFlags},
	{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.AT_REMOVEDIR, Jf: 1},
	{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_USER_NOTIF},
	{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
}

// seccompNotif is struct seccomp_notif of <linux/seccomp.h>.
type seccompNotif struct {
	id    uint64
	pid   uint32
	flags uint32
	nr    int32
	arch  uint32
	ip    uint64
	args  [6]uint64
}

// seccompNotifResp is struct seccomp_notif_resp of <linux/seccomp.h>.
type seccompNotifResp struct {
	id    uint64
	val   int64
	error int32
	flags uint32
}

// fileID names a folder by its device and inode.
type fileID struct{ dev, ino uint64 }

// removals answers the removals of the programs of one view.
type removals struct {
	// kept are the folders that the sandbox keeps for the excluded paths of
	// the view.
	kept map[fileID]bool
	// holders are the host's folders that hold the excluded paths of the
	// view.
	holders map[fileID]*holder
	// userNS is the user namespace of init, in which a program must have
	// the capabilities by which it may remove any folder of a share.
	userNS fileID
}

// holder is a host's folder that holds excluded paths of a view.
type holder struct {
	// fd is the folder as O_PATH, on the file system of shares where
	// nothing is mounted.
	fd int
	// kept are the folders that the sandbox keeps for the excluded paths in
	// it, by name.
	kept map[string]fileID
}

// answerRemovals has init answer the removals of the excluded folders of a
// view, and of the folders that hold them, for each program that the
// calling thread starts from now on. excluded are the folders that the view
// shows, and list the shares of the view, sorted by path.
func (s *shares) answerRemovals(list []wire.Share, excluded []excludedFolder) error {
	r, err := s.newRemovals(list, excluded)
	if err != nil {
		return err
	}
	listener, err := listenRemovals()
	if err != nil {
		r.close()
		return fmt.Errorf("report the removal of folders to init: %w", err)
	}
	go r.serve(listener)
	return nil
}

// listenRemovals adds rmdirFilter to the calling thread, and returns the
// listener of the calls that it reports. The kernel then fails a filter
// with a listener of its own, which a program would add, with EBUSY.
func listenRemovals() (int, error) {
	prog := unix.SockFprog{
		Len:    uint16(len(rmdirFilter)), //nolint:gosec // a filter of a few instructions.
		Filter: &rmdirFilter[0],
	}
	listener, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_NEW_LISTENER, uintptr(unsafe.Pointer(&prog))) //nolint:gosec // seccomp takes the address of the filter.
	if errno != 0 {
		return -1, errno
	}
	return int(listener), nil
}

// newRemovals returns the removals of a view with the excluded folders
// excluded and the shares of list, sorted by path.
func (s *shares) newRemovals(list []wire.Share, excluded []excludedFolder) (*removals, error) {
	var ns unix.Stat_t
	if err := unix.Stat("/proc/self/ns/user", &ns); err != nil {
		return nil, err
	}
	r := &removals{kept: map[fileID]bool{}, holders: map[fileID]*holder{}, userNS: fileID{ns.Dev, ns.Ino}}
	byPath := map[string]*holder{}
	for _, e := range excluded {
		r.kept[e.kept] = true
		dir := path.Dir(e.path)
		h, ok := byPath[dir]
		if !ok {
			fd, err := s.openHost(list, dir)
			if err != nil {
				r.close()
				return nil, fmt.Errorf("open the folder of the excluded path %s: %w", e.path, err)
			}
			if fd >= 0 {
				id, _, err := statID(fd, "")
				if err != nil {
					closeFD(fd)
					r.close()
					return nil, err
				}
				h = &holder{fd: fd, kept: map[string]fileID{}}
				r.holders[id] = h
			}
			byPath[dir] = h
		}
		if h != nil {
			h.kept[path.Base(e.path)] = e.kept
		}
	}
	return r, nil
}

// openHost opens the host's folder at the path p of a view with the shares
// of list, sorted by path, as O_PATH on the file system of shares. It
// returns -1 for a path that no share of the host shows.
func (s *shares) openHost(list []wire.Share, p string) (int, error) {
	var share *wire.Share
	for i := range list {
		if isAtOrBelow(p, list[i].Path) {
			share = &list[i]
		}
	}
	if share == nil || isHidden(*share) {
		return -1, nil
	}
	root, _, err := openShare(s.fd, share.Path, share.Name)
	if err != nil {
		return -1, err
	}
	defer closeFD(root)
	fd, _, err := walkDir(root, strings.TrimPrefix(p, share.Path), false)
	return fd, err
}

func (r *removals) close() {
	for _, h := range r.holders {
		closeFD(h.fd)
	}
}

// serve answers the calls that the filter reports on listener, until no
// program uses the filter. A call that init cannot take goes on in the
// kernel, and an error of the listener closes it, which fails each call
// that it would report with ENOSYS, so that no program waits for init.
func (r *removals) serve(listener int) {
	defer closeFD(listener)
	defer r.close()
	fds := []unix.PollFd{{Fd: int32(listener), Events: unix.POLLIN}} //nolint:gosec // a file descriptor is a C int.
	for {
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			log.Printf("wait for the removal of folders: %v", err)
			return
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			// POLLHUP: the last program of the filter ended.
			return
		}
		var n seccompNotif
		if err := ioctl(listener, unix.SECCOMP_IOCTL_NOTIF_RECV, unsafe.Pointer(&n)); err != nil { //nolint:gosec // the ioctl fills n.
			// ENOENT: the program left the call, as when it was killed.
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EINTR) {
				continue
			}
			log.Printf("read the removal of a folder: %v", err)
			return
		}
		resp, ok := r.answer(listener, &n)
		if !ok {
			continue
		}
		if err := ioctl(listener, unix.SECCOMP_IOCTL_NOTIF_SEND, unsafe.Pointer(&resp)); err != nil && !errors.Is(err, unix.ENOENT) { //nolint:gosec // the ioctl reads resp.
			log.Printf("answer the removal of a folder: %v", err)
			return
		}
	}
}

// answer returns the answer to the call n, or false when the call ended.
func (r *removals) answer(listener int, n *seccompNotif) (seccompNotifResp, bool) {
	resp := seccompNotifResp{id: n.id, flags: unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE}
	proc, err := unix.Open("/proc/"+strconv.FormatUint(uint64(n.pid), 10), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return resp, true
	}
	defer closeFD(proc)
	target, err := openTarget(proc, int32(n.args[0]), n.args[1]) //nolint:gosec // the call takes the folder as an int.
	if err != nil {
		return resp, true
	}
	defer closeFD(target)
	id, st, err := statID(target, "")
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return resp, true
	}
	mountRoot := st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
	excluded := mountRoot && r.kept[id]
	// The kernel removes no mount root, so a holder that is one stays.
	h := r.holders[id]
	if !excluded && (h == nil || mountRoot) {
		return resp, true
	}
	// The pid named the program while the call waited, and what init read
	// is what the program asked if the call still waits.
	if !idValid(listener, n.id) {
		return resp, false
	}
	if !r.mayRemove(proc) {
		return resp, true
	}
	var errno unix.Errno
	var answered bool
	if excluded {
		errno, answered = removeExcluded(target)
	} else {
		errno, answered = removeHolder(target, h)
	}
	if answered {
		resp.flags, resp.error = 0, -int32(errno) //nolint:gosec // an errno is below 4096.
	}
	return resp, true
}

// removeExcluded answers the removal of the excluded folder target: success
// when the folder is empty, which stays, and ENOTEMPTY otherwise.
func removeExcluded(target int) (unix.Errno, bool) {
	empty, err := isEmpty(target, ".")
	switch {
	case err != nil:
		return 0, false
	case empty:
		return 0, true
	}
	return unix.ENOTEMPTY, true
}

// removeHolder removes the host's excluded folders in the folder target,
// the host's folder h, when target holds nothing else, and each is empty,
// both on the host and in the sandbox. It answers ENOTEMPTY when the host's
// is not, and leaves the call to the kernel otherwise, which then removes
// target.
func removeHolder(target int, h *holder) (unix.Errno, bool) {
	names, err := readNames(target)
	if err != nil {
		return 0, false
	}
	for _, name := range names {
		kept, ok := h.kept[name]
		if !ok {
			return 0, false
		}
		if id, st, err := statID(target, name); err != nil || id != kept || st.Attributes&unix.STATX_ATTR_MOUNT_ROOT == 0 {
			return 0, false
		}
		if empty, err := isEmpty(target, name); err != nil || !empty {
			return 0, false
		}
	}
	return h.remove(names)
}

// remove removes the host's folders of names in h when all of them are
// empty, and answers ENOTEMPTY when one is not. It leaves the call to the
// kernel otherwise.
func (h *holder) remove(names []string) (unix.Errno, bool) {
	for _, name := range names {
		switch empty, err := isEmpty(h.fd, name); {
		case err != nil:
			return 0, false
		case !empty:
			return unix.ENOTEMPTY, true
		}
	}
	for _, name := range names {
		switch err := unix.Unlinkat(h.fd, name, unix.AT_REMOVEDIR); {
		case errors.Is(err, unix.ENOTEMPTY):
			return unix.ENOTEMPTY, true
		case err != nil && !errors.Is(err, unix.ENOENT):
			log.Printf("remove the host's excluded folder %s: %v", name, err)
			return 0, false
		}
	}
	return 0, false
}

// statID returns the status of name in the folder dir, or of dir for "",
// as the kernel knows it without asking the file system, and its identity.
// It follows no symbolic link.
func statID(dir int, name string) (fileID, unix.Statx_t, error) {
	flags := unix.AT_SYMLINK_NOFOLLOW | unix.AT_STATX_DONT_SYNC
	if name == "" {
		flags |= unix.AT_EMPTY_PATH
	}
	var st unix.Statx_t
	err := unix.Statx(dir, name, flags, unix.STATX_TYPE|unix.STATX_INO, &st)
	return fileID{unix.Mkdev(st.Dev_major, st.Dev_minor), st.Ino}, st, err
}

// mayRemove reports whether the program proc has, in the user namespace of
// init, the capabilities by which the kernel lets it remove any folder of a
// share, as a command that runs as root has.
func (r *removals) mayRemove(proc int) bool {
	var ns unix.Stat_t
	if err := unix.Fstatat(proc, "ns/user", &ns, 0); err != nil || (fileID{ns.Dev, ns.Ino}) != r.userNS {
		return false
	}
	status, err := readAt(proc, "status")
	if err != nil {
		return false
	}
	_, rest, ok := bytes.Cut(status, []byte("\nCapEff:"))
	if !ok {
		return false
	}
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	caps, err := strconv.ParseUint(string(bytes.TrimSpace(line)), 16, 64)
	const need = 1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER
	return err == nil && caps&need == need
}

// openTarget opens, as O_PATH, the folder that the program proc removes with
// unlinkat(dirfd, the path at addr, AT_REMOVEDIR), as the program finds it.
// It fails for a path that it cannot resolve as the kernel does: a relative
// one through a symbolic link, or one that ends in . or ..
func openTarget(proc int, dirfd int32, addr uint64) (int, error) {
	p, err := readPath(proc, addr)
	if err != nil {
		return -1, err
	}
	p = strings.TrimRight(p, "/")
	dir, name := path.Split(p)
	if name == "" || name == "." || name == ".." {
		return -1, unix.EINVAL
	}
	base, how := "fd/"+strconv.Itoa(int(dirfd)), unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS}
	switch {
	case path.IsAbs(p):
		// The root of the program resolves an absolute path, and its links.
		base, how.Resolve = "root", unix.RESOLVE_IN_ROOT|unix.RESOLVE_NO_MAGICLINKS
	case dirfd == unix.AT_FDCWD:
		base = "cwd"
	}
	from, err := unix.Openat(proc, base, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer closeFD(from)
	parent, err := unix.Openat2(from, "./"+dir, &how)
	if err != nil {
		return -1, err
	}
	defer closeFD(parent)
	return unix.Openat(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// readPath reads the path at addr in the memory of the program proc.
func readPath(proc int, addr uint64) (string, error) {
	mem, err := unix.Openat(proc, "mem", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer closeFD(mem)
	page := uint64(os.Getpagesize()) //nolint:gosec // a page size is positive.
	var p []byte
	buf := make([]byte, page)
	for len(p) < unix.PathMax {
		// A read stops at the end of a page, after which the memory of the
		// program may end.
		n, err := unix.Pread(mem, buf[:page-addr%page], int64(addr)) //nolint:gosec // the addresses of a program are below 1<<63.
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", unix.EFAULT
		}
		if i := bytes.IndexByte(buf[:n], 0); i >= 0 {
			return string(append(p, buf[:i]...)), nil
		}
		p, addr = append(p, buf[:n]...), addr+uint64(n) //nolint:gosec // a read returns no negative count without an error.
	}
	return "", unix.ENAMETOOLONG
}

// isEmpty reports whether the folder name in the folder dir holds nothing,
// without following a symbolic link.
func isEmpty(dir int, name string) (bool, error) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	defer closeFD(fd)
	buf := make([]byte, 4096)
	n, err := unix.Getdents(fd, buf)
	if err != nil {
		return false, err
	}
	_, count, _ := unix.ParseDirent(buf[:n], 1, nil)
	return count == 0, nil
}

// readNames returns the names in the folder that fd shows as O_PATH.
func readNames(fd int) ([]string, error) {
	dir, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer closeFD(dir)
	var names []string
	buf := make([]byte, 4096)
	for {
		n, err := unix.Getdents(dir, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return names, nil
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
}

// readAt reads the file name in the folder dir.
func readAt(dir int, name string) ([]byte, error) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()
	var b bytes.Buffer
	_, err = b.ReadFrom(f)
	return b.Bytes(), err
}

// idValid reports whether the call id still waits for an answer.
func idValid(listener int, id uint64) bool {
	return ioctl(listener, unix.SECCOMP_IOCTL_NOTIF_ID_VALID, unsafe.Pointer(&id)) == nil //nolint:gosec // the ioctl reads id.
}

func ioctl(fd int, req uint, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}
