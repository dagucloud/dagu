// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// The VM on a Mac has these devices, which the helper that starts it gives
// it in this order:
//
//	/dev/vda   the image, an EROFS file system, read-only
//	/dev/vdb   the sandbox's own disk, ext4, or zeros when it is new
//	shares     the tag of the file system that holds the shared folders
//	vsock      the host, at wire.HostPort and wire.ConsolePort
//
// The kernel starts init from the initial RAM disk, which holds init and
// mke2fs. Init builds the root of the sandbox in newRoot, and then makes it
// the root:
//
//	/               overlay of the image below the folder upper of the disk
//	/dev            devtmpfs, with pts, shm, and the links to /proc/self/fd
//	/proc, /sys
//	/sys/fs/cgroup  cgroup2, in which each command runs in a cgroup of its own
//	/.dagu/shares   the file system of the tag shares, as wire.ShareRoot
const (
	// vmArg is the argument with which the kernel starts init in the VM.
	vmArg = "vm"

	imageDevice = "/dev/vda"
	diskDevice  = "/dev/vdb"
	shareTag    = "shares"

	// The paths of the initial RAM disk.
	mke2fs   = "/mke2fs"
	imageDir = "/image"
	diskDir  = "/disk"
	newRoot  = "/sandbox"

	// stopWait bounds the wait for the processes to end when the VM stops.
	// A process that waits in the kernel, as for a disk, may not end at once.
	stopWait = 5 * time.Second
	// stoppedTimeout bounds each wait of the stop for the host: to take
	// Stopped, and then to close the control stream once it read it.
	stoppedTimeout = time.Second

	// clockStep is the least offset of the clock of the VM from the time of
	// the host that init corrects. A smaller one matters to no program.
	clockStep = 100 * time.Millisecond

	// ext4ResizeFS is EXT4_IOC_RESIZE_FS, which grows a mounted ext4 file
	// system to a number of blocks.
	ext4ResizeFS = 0x40086610
)

// vm is the VM on a Mac that init runs in.
type vm struct {
	// console is closed by the host to stop the VM, and consoleClosed then.
	console       *os.File
	consoleClosed chan struct{}
	// control is the control stream, to which controlW writes. hostClosed
	// is closed once the host closed it.
	control    net.Conn
	controlW   *wire.Writer
	hostClosed chan struct{}
	// disk is the folder of the disk, below the root of the sandbox.
	disk   int
	limits *limits
	// stopping makes the stop run once.
	stopping sync.Once
}

// bootVM opens the console, sets the clock to the time that the host writes
// to it first, builds the root of the sandbox, and makes it the root of
// init. It runs before any other goroutine of init.
func bootVM() (*vm, error) {
	console, err := openConsole()
	if err != nil {
		return nil, err
	}
	now, err := wire.ReadClock(console)
	if err != nil {
		return nil, fmt.Errorf("read the time from the host: %w", err)
	}
	setClock(now)
	if err := mountRoot(); err != nil {
		return nil, err
	}
	// The disk stays reachable for the syncs and the stop, below the root of
	// the sandbox. A descriptor of O_PATH would not do for syncfs.
	disk, err := unix.Open(diskDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", diskDir, err)
	}
	if err := switchRoot(); err != nil {
		return nil, err
	}
	if err := confineKernelHelpers(); err != nil {
		return nil, err
	}
	v := &vm{console: console, consoleClosed: make(chan struct{}), disk: disk}
	v.limits, err = newLimits(disk, v.memoryHeld)
	if err != nil {
		return nil, fmt.Errorf("watch the limits of the VM: %w", err)
	}
	return v, nil
}

// serve opens the control stream, which tells the host that init serves,
// before any other stream. It then serves the host on the control stream
// and the console, and watches the memory of the commands.
func (v *vm) serve() error {
	conn, err := dialVM(wire.KindControl)
	if err != nil {
		return fmt.Errorf("open the control stream: %w", err)
	}
	v.control, v.controlW, v.hostClosed = conn, wire.NewWriter(conn), make(chan struct{})
	go v.serveControl()
	go v.serveConsole()
	go v.limits.watchMemory()
	return nil
}

// serveControl answers each Sync of the host once the disk is written, until
// the host closes the control stream.
func (v *vm) serveControl() {
	defer close(v.hostClosed)
	r := wire.NewInitControlReader(v.control)
	for {
		m, err := r.Read()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				log.Printf("control: %v", err)
			}
			return
		}
		if _, ok := m.(wire.Sync); ok {
			_ = v.controlW.Write(wire.Synced{Err: errorText(v.syncDisk())})
		}
	}
}

// memoryHeld tells the host that files in memory hold the memory of the
// commands, which no kill frees, and returns once the host began to stop the
// VM for it, as it closes the console.
func (v *vm) memoryHeld() {
	if err := v.controlW.Write(wire.MemoryHeld{}); err != nil {
		log.Printf("tell the host that files in memory hold the memory: %v", err)
		return
	}
	<-v.consoleClosed
}

// syncDisk writes to the disk what the sandbox wrote to its files. It fails
// also when a write to the disk failed since it last returned.
func (v *vm) syncDisk() error {
	if err := unix.Syncfs(v.disk); err != nil {
		return fmt.Errorf("write the disk of the sandbox: %w", err)
	}
	return nil
}

// errorText returns the text of err, or "" for nil.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// serveConsole sets the clock to each time that the host writes to the
// console, and stops the VM once the host closes the console.
func (v *vm) serveConsole() {
	for {
		t, err := wire.ReadClock(v.console)
		if err != nil {
			break
		}
		setClock(t)
	}
	close(v.consoleClosed)
	v.stop()
}

// setClock steps the clock of the VM to t, unless it is off by less than
// clockStep. The clock of the VM can fall behind while the Mac sleeps.
func setClock(t time.Time) {
	offset := time.Until(t)
	if offset.Abs() < clockStep {
		return
	}
	ts := unix.NsecToTimespec(t.UnixNano())
	if err := unix.ClockSettime(unix.CLOCK_REALTIME, &ts); err != nil {
		log.Printf("set the clock: %v", err)
		return
	}
	log.Printf("set the clock by %v", offset.Round(time.Millisecond))
}

// dialVM opens a stream of a kind to the host over vsock.
func dialVM(kind wire.Kind) (net.Conn, error) {
	conn, err := dialVsock(wire.HostPort)
	if err != nil {
		return nil, err
	}
	return startStream(conn, kind)
}

// openConsole makes the console at wire.ConsolePort the standard error of
// init, and returns it.
func openConsole() (*os.File, error) {
	// The socket stays in blocking mode, which standard error is in: a
	// write to it would fail instead of waiting when the host reads slowly.
	fd, err := connectVsock(wire.ConsolePort)
	if err != nil {
		return nil, fmt.Errorf("open the console: %w", err)
	}
	if err := unix.Dup3(fd, unix.Stderr, 0); err != nil {
		closeFD(fd)
		return nil, fmt.Errorf("open the console: %w", err)
	}
	// A write to standard error after the host closed the console fails,
	// instead of ending init before the VM stops.
	signal.Notify(make(chan os.Signal, 1), unix.SIGPIPE)
	return os.NewFile(uintptr(fd), "console"), nil
}

// stop stops the VM once the host closed the console. It ends every
// process, writes the sandbox's disk, tells the host whether it could, and
// powers the VM off.
func (v *vm) stop() {
	v.stopping.Do(func() {
		_ = unix.Kill(-1, unix.SIGKILL)
		// Every process of the sandbox descends from init, which reaps them.
		for deadline := time.Now().Add(stopWait); hasChildren() && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		// The remount writes the disk and leaves it clean, as an unmount
		// does. It fails while a process that did not end holds a file open
		// to write, and the sync then writes the disk.
		_ = unix.Mount("", fdPath(v.disk), "", unix.MS_REMOUNT|unix.MS_RDONLY, "")
		// The sync can take long, and the deadline bounds only the wait for
		// the host.
		synced := v.syncDisk()
		_ = v.control.SetWriteDeadline(time.Now().Add(stoppedTimeout))
		if v.controlW.Write(wire.Stopped{Err: errorText(synced)}) == nil {
			// Stopped could be lost on its way, as the VM powers off.
			select {
			case <-v.hostClosed:
			case <-time.After(stoppedTimeout):
			}
		}
		// Power off returns only when it fails. The end of init then stops
		// the VM too: the kernel panics and restarts the VM, which the helper
		// ends.
		_ = unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF)
		os.Exit(1)
	})
}

// hasChildren reports whether init has a child process, which runs or is
// not reaped yet.
func hasChildren() bool {
	var info unix.Siginfo
	return !errors.Is(unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil), unix.ECHILD)
}

// mountRoot builds the root of the sandbox in newRoot.
func mountRoot() error {
	// The RAM disk is new at each start, and only init sees these folders.
	for _, dir := range []string{"/proc", imageDir, diskDir, newRoot} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := mount("devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID, "mode=0755"); err != nil {
		return err
	}
	if err := mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	if err := mount(imageDevice, imageDir, "erofs", unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("the image: %w", err)
	}
	if err := formatBlank(diskDevice); err != nil {
		return err
	}
	// The Mac frees the space of what the sandbox deletes.
	if err := mount(diskDevice, diskDir, "ext4", 0, "discard"); err != nil {
		return fmt.Errorf("the disk of the sandbox: %w", err)
	}
	if err := growDisk(diskDevice, diskDir); err != nil {
		return fmt.Errorf("grow the file system of the disk to its size: %w", err)
	}
	upper, work := path.Join(diskDir, "upper"), path.Join(diskDir, "work")
	// The upper folder is the root folder of the sandbox, which its every
	// user reads.
	if err := os.MkdirAll(upper, 0o755); err != nil { //nolint:gosec // the root folder keeps the usual mode.
		return err
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	options := "lowerdir=" + imageDir + ",upperdir=" + upper + ",workdir=" + work
	if err := mount("overlay", newRoot, "overlay", 0, options); err != nil {
		return err
	}
	return mountSystem()
}

// growDisk grows the file system of device, mounted at dir, to the size of
// device, which grows when the sandbox gets a larger disk. A file system of
// that size already stays as it is.
func growDisk(device, dir string) error {
	f, err := os.Open(device) //nolint:gosec // a disk of the VM.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	size, err := unix.IoctlGetUint64(int(f.Fd()), unix.BLKGETSIZE64)
	if err != nil {
		return fmt.Errorf("measure %s: %w", device, err)
	}
	d, err := os.Open(dir) //nolint:gosec // the folder of the disk.
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(d.Fd()), &st); err != nil {
		return err
	}
	blocks := size / uint64(st.Bsize) //nolint:gosec // a block size is positive.

	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, d.Fd(), ext4ResizeFS, uintptr(unsafe.Pointer(&blocks))); errno != 0 { //nolint:gosec // the ioctl takes the address of the block count
		return errno
	}
	return nil
}

// formatBlank formats a device as ext4 when its first block holds only
// zeros, as a new disk of a sandbox does. A disk of ext4 has its superblock
// there.
func formatBlank(device string) error {
	blank, err := isBlank(device)
	if err != nil || !blank {
		return err
	}
	// The disk is a sparse file of zeros on the Mac: mke2fs need not write
	// zeros or discard, which would make the file take its whole size. No
	// block is kept for root, as every program of a sandbox runs as root.
	// The host checks the superblock of the disk by its checksum before a
	// start.
	out, err := exec.Command(mke2fs, "-q", "-t", "ext4", "-m", "0", "-O", "metadata_csum", //nolint:gosec // the mke2fs of the RAM disk.
		"-E", "assume_storage_prezeroed=1,nodiscard", device).CombinedOutput()
	if err != nil {
		return fmt.Errorf("format %s: %w: %s", device, err, bytes.TrimSpace(out))
	}
	log.Printf("formatted the new disk %s", device)
	return nil
}

// isBlank reports whether the first 4 KiB of a file or device are zeros.
func isBlank(device string) (bool, error) {
	f, err := os.Open(device) //nolint:gosec // a disk of the VM.
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	block := make([]byte, 4096)
	if _, err := io.ReadFull(f, block); err != nil {
		return false, fmt.Errorf("read %s: %w", device, err)
	}
	return bytes.Count(block, []byte{0}) == len(block), nil
}

// mountSystem mounts what programs expect below newRoot: the /dev and /proc
// of the RAM disk, which move there, /sys, and the shared folders. The image
// and the disk can hold any file at these paths, so none of them is followed
// if it is a symbolic link.
func mountSystem() error {
	var dirs [4]int
	for i, p := range []string{"/dev", "/sys", wire.ShareRoot, "/proc"} {
		fd, err := openDir(newRoot+p, true)
		if err != nil {
			return err
		}
		defer closeFD(fd)
		dirs[i] = fd
	}
	dev, sys, shares, proc := dirs[0], dirs[1], dirs[2], dirs[3]
	if err := moveMount("/dev", dev, "/dev"); err != nil {
		return err
	}
	if err := mountDev(); err != nil {
		return err
	}
	if err := mountAt("sysfs", sys, "/sys", "sysfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	if err := mountAt(shareTag, shares, wire.ShareRoot, "virtiofs", 0, ""); err != nil {
		return err
	}
	// The cgroups, below /sys, which init runs each command in.
	cgroups, err := openDir(newRoot+"/sys/fs/cgroup", false)
	if err != nil {
		return err
	}
	defer closeFD(cgroups)
	if err := mountAt("cgroup2", cgroups, "/sys/fs/cgroup", "cgroup2", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	// The other mounts reach their folders through /proc, so it moves last.
	return moveMount("/proc", proc, "/proc")
}

// mountDev adds to the /dev of newRoot what devtmpfs lacks: terminals,
// shared memory, and the links that programs use for their descriptors.
func mountDev() error {
	pts, err := openDir(newRoot+"/dev/pts", true)
	if err != nil {
		return err
	}
	defer closeFD(pts)
	if err := mountAt("devpts", pts, "/dev/pts", "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=0620,ptmxmode=0666,gid=5"); err != nil {
		return err
	}
	shm, err := openDir(newRoot+"/dev/shm", true)
	if err != nil {
		return err
	}
	defer closeFD(shm)
	if err := mountAt("shm", shm, "/dev/shm", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
		return err
	}
	for name, target := range map[string]string{
		"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0", "stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2",
	} {
		if err := os.Symlink(target, path.Join(newRoot, "dev", name)); err != nil {
			return err
		}
	}
	return nil
}

// switchRoot makes newRoot the root of init, as switch_root does: the RAM
// disk cannot be unmounted, so newRoot moves over it.
func switchRoot() error {
	if err := unix.Chdir(newRoot); err != nil {
		return err
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move %s to the root: %w", newRoot, err)
	}
	if err := unix.Chroot("."); err != nil {
		return err
	}
	return unix.Chdir("/")
}

// mount mounts source at a path of the RAM disk.
func mount(source, target, fstype string, flags uintptr, data string) error {
	if err := unix.Mount(source, target, fstype, flags, data); err != nil {
		return fmt.Errorf("mount %s on %s: %w", source, target, err)
	}
	return nil
}

// mountAt mounts source at the folder fd, whose path in the sandbox is at.
func mountAt(source string, fd int, at, fstype string, flags uintptr, data string) error {
	if err := unix.Mount(source, fdPath(fd), fstype, flags, data); err != nil {
		return fmt.Errorf("mount %s on %s: %w", source, at, err)
	}
	return nil
}

// moveMount moves the mount at a path of the RAM disk to the folder fd, whose
// path in the sandbox is at.
func moveMount(source string, fd int, at string) error {
	if err := unix.Mount(source, fdPath(fd), "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move %s to %s: %w", source, at, err)
	}
	return nil
}
