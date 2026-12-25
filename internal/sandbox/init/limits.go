// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// commandsGroup is the cgroup of the commands, in which each command
	// runs in a cgroup of its own, named by a number.
	commandsGroup = "/sys/fs/cgroup/dagu"
	// initReserve is the memory that the commands cannot take of what the
	// VM has once init runs. Init and the kernel live on it when the
	// commands run out of memory, so that init can still report it, and end
	// the sandbox.
	initReserve = 8 << 20
	// runFloor is the memory of the commands below which a command cannot
	// run. When files in memory leave the commands less, no kill frees it,
	// and the sandbox ends.
	runFloor = 8 << 20
	// diskInterval is how often init measures the disk while a command
	// runs. A measure is a statfs.
	diskInterval = 100 * time.Millisecond
	// fullMargin is the space left on the disk below which the disk counts
	// as full: a write that needs more fails as on a full disk.
	fullMargin = 1 << 20
)

// limits watches, in the VM on a Mac, how the commands reach the limits of
// the VM, for the host to name them in the logs of the steps. The memory of
// the sandbox is that of the VM: when the commands run out of it, the kernel
// kills a process, and the cgroup of each command counts the kills of its
// processes. The disk of the sandbox is that of the VM, which init measures
// while a command runs.
type limits struct {
	// disk is the folder of the disk.
	disk int
	// notify is the inotify instance that reports a change of the
	// memory.events of the commands.
	notify int
	// held tells the host that files in memory hold the memory of the
	// commands, and returns once the host began to end the sandbox for it.
	held func()

	// endMu makes a check of the memory wait for the host to begin the end
	// that another check found. ended is set once one did.
	endMu sync.Mutex
	ended bool

	mu sync.Mutex
	// next numbers the cgroup of the next command.
	next    int
	running map[*commandWatch]struct{}
	// left are the cgroups that processes held when their command ended.
	left []string
	// stopWatch ends the measures of the disk, which run while a command
	// runs.
	stopWatch chan struct{}
	// fullAt is when the disk was last found full.
	fullAt time.Time
}

// commandWatch is a command whose limits init watches.
type commandWatch struct {
	group string
	// fd is the cgroup of the command, open until the command started in it.
	fd      int
	started time.Time
}

// newLimits makes the cgroup of the commands, and returns the watch of the
// limits, which measures the disk at the folder disk, and calls held once
// files in memory hold the memory of the commands.
func newLimits(disk int, held func()) (*limits, error) {
	if err := writeControl("/sys/fs/cgroup/cgroup.subtree_control", "+memory"); err != nil {
		return nil, err
	}
	if err := os.Mkdir(commandsGroup, 0o755); err != nil { //nolint:gosec // the cgroups of the sandbox are its own.
		return nil, err
	}
	meminfo, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	available, err := memAvailable(meminfo)
	if err != nil {
		return nil, err
	}
	if available-initReserve < runFloor {
		return nil, fmt.Errorf("the VM has %d KiB of memory available once init runs, too little to run a command", available>>10)
	}
	if err := writeControl(path.Join(commandsGroup, "memory.max"), strconv.FormatInt(available-initReserve, 10)); err != nil {
		return nil, err
	}
	if err := writeControl(path.Join(commandsGroup, "cgroup.subtree_control"), "+memory"); err != nil {
		return nil, err
	}
	notify, err := unix.InotifyInit1(unix.IN_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("watch the memory of the commands: %w", err)
	}
	if _, err := unix.InotifyAddWatch(notify, path.Join(commandsGroup, "memory.events"), unix.IN_MODIFY); err != nil {
		closeFD(notify)
		return nil, fmt.Errorf("watch the memory of the commands: %w", err)
	}
	return &limits{disk: disk, notify: notify, held: held, running: map[*commandWatch]struct{}{}}, nil
}

// begin makes the cgroup of a command, which the command starts in.
func (l *limits) begin() (*commandWatch, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	group := path.Join(commandsGroup, strconv.Itoa(l.next))
	if err := os.Mkdir(group, 0o755); err != nil { //nolint:gosec // the cgroups of the sandbox are its own.
		return nil, fmt.Errorf("make the cgroup of the command: %w", err)
	}
	fd, err := unix.Open(group, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Rmdir(group)
		return nil, fmt.Errorf("open the cgroup of the command: %w", err)
	}
	c := &commandWatch{group: group, fd: fd, started: time.Now()}
	if len(l.running) == 0 {
		l.stopWatch = make(chan struct{})
		go l.watchDisk(l.stopWatch)
	}
	l.running[c] = struct{}{}
	return c, nil
}

// launched closes the cgroup of c, once its command started in it or
// failed to.
func (c *commandWatch) launched() {
	closeFD(c.fd)
}

// finish returns what the host hears of the limits that the command of c
// reached, once the command ended. A command whose process the kernel
// killed as files in memory came to hold the memory returns once the host
// began to end the sandbox for it, and hears from the host only of the end,
// before it hears how it ended.
func (l *limits) finish(c *commandWatch) []wire.Message {
	l.measureDisk()
	killed, err := oomKills(c.group)
	if err != nil {
		log.Printf("limits: %v", err)
	}
	ended := l.checkMemory(killed > 0)
	l.mu.Lock()
	defer l.mu.Unlock()
	var reports []wire.Message
	if killed > 0 && !ended {
		reports = append(reports, wire.OutOfMemory{Killed: killed})
	}
	if !l.fullAt.Before(c.started) {
		reports = append(reports, wire.DiskFull{})
	}
	l.drop(c)
	return reports
}

// abandon forgets c, whose command did not start.
func (l *limits) abandon(c *commandWatch) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drop(c)
}

// drop forgets c, and removes the cgroups that no process holds any more.
// It ends the measures of the disk with the last command.
func (l *limits) drop(c *commandWatch) {
	delete(l.running, c)
	if len(l.running) == 0 {
		close(l.stopWatch)
	}
	groups := append(l.left, c.group)
	l.left = nil
	for _, group := range groups {
		if err := unix.Rmdir(group); errors.Is(err, unix.EBUSY) {
			l.left = append(l.left, group)
		} else if err != nil {
			log.Printf("limits: remove %s: %v", group, err)
		}
	}
}

// watchMemory checks the memory of the commands each time the kernel killed
// a process because they ran out of it, as notify reports a change of their
// memory.events, until files in memory hold it.
func (l *limits) watchMemory() {
	events := make([]byte, 4<<10)
	var kills int64
	for {
		if _, err := unix.Read(l.notify, events); err != nil {
			log.Printf("limits: watch the memory of the commands: %v; the sandbox no longer ends when files in memory hold it", err)
			return
		}
		n, err := readField(path.Join(commandsGroup, "memory.events"), "oom_kill")
		if err != nil {
			log.Printf("limits: %v", err)
			continue
		}
		if n == kills {
			continue
		}
		kills = n
		if l.checkMemory(true) {
			return
		}
	}
}

// checkMemory has the host end the sandbox when files in memory hold the
// memory of the commands, which no kill frees. It checks only after the
// kernel killed a process for want of memory, as killed tells, and returns
// once the host began the end, also one that another check found.
func (l *limits) checkMemory(killed bool) bool {
	l.endMu.Lock()
	defer l.endMu.Unlock()
	if !l.ended && killed && l.stuck() {
		l.ended = true
		l.held()
	}
	return l.ended
}

// stuck reports whether files in memory leave the commands too little
// memory to run a command, and logs why the sandbox ends then.
func (l *limits) stuck() bool {
	maxData, err := os.ReadFile(path.Join(commandsGroup, "memory.max"))
	if err != nil {
		log.Printf("limits: %v", err)
		return false
	}
	limit, err := strconv.ParseInt(string(bytes.TrimSpace(maxData)), 10, 64)
	if err != nil {
		// A program of the sandbox lifted the limit.
		return false
	}
	shmem, err := readField(path.Join(commandsGroup, "memory.stat"), "shmem")
	if err != nil {
		log.Printf("limits: %v", err)
		return false
	}
	if limit-shmem >= runFloor {
		return false
	}
	log.Printf("files in memory hold %d KiB of the %d KiB of the commands, which leaves too little to run a command", shmem>>10, limit>>10)
	return true
}

// watchDisk measures the disk until stop closes.
func (l *limits) watchDisk(stop <-chan struct{}) {
	ticker := time.NewTicker(diskInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			l.measureDisk()
		}
	}
}

// measureDisk records when the disk is full.
func (l *limits) measureDisk() {
	var st unix.Statfs_t
	if err := unix.Fstatfs(l.disk, &st); err != nil {
		log.Printf("limits: measure the disk: %v", err)
		return
	}
	if st.Bavail*uint64(st.Bsize) < fullMargin { //nolint:gosec // a block size is positive.
		l.mu.Lock()
		l.fullAt = time.Now()
		l.mu.Unlock()
	}
}

// oomKills returns how many processes of the cgroup group the kernel killed
// when the VM ran out of memory.
func oomKills(group string) (int, error) {
	n, err := readField(path.Join(group, "memory.events"), "oom_kill")
	return int(n), err
}

// memAvailable returns the bytes of memory that the kernel can give
// programs, from the content of /proc/meminfo.
func memAvailable(meminfo []byte) (int64, error) {
	scanner := bufio.NewScanner(bytes.NewReader(meminfo))
	for scanner.Scan() {
		var kib int64
		if _, err := fmt.Sscanf(scanner.Text(), "MemAvailable: %d kB", &kib); err == nil {
			return kib << 10, nil
		}
	}
	return 0, errors.New("/proc/meminfo has no MemAvailable")
}

// readField returns the number of key in file, a file of cgroup keys.
func readField(file, key string) (int64, error) {
	content, err := os.ReadFile(file) //nolint:gosec // a file of a cgroup of the VM
	if err != nil {
		return 0, err
	}
	n, err := field(content, key)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", file, err)
	}
	return n, nil
}

// field returns the number of a key in the content of a file of cgroup
// keys, a key and a number on each line.
func field(content []byte, key string) (int64, error) {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		k, v, ok := bytes.Cut(scanner.Bytes(), []byte{' '})
		if ok && string(k) == key {
			return strconv.ParseInt(string(v), 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s", key)
}

// writeControl writes value to a control file of a cgroup.
func writeControl(file, value string) error {
	if err := os.WriteFile(file, []byte(value), 0); err != nil {
		return fmt.Errorf("write %s to %s: %w", value, file, err)
	}
	return nil
}
