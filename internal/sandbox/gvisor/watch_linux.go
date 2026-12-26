// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

const (
	// watchInterval is how often the owner measures the memory and the disk
	// of a running sandbox. A measure is a stat of two files.
	watchInterval = 100 * time.Millisecond
	// killGrace is how long memory has to come free after a kill, before
	// another process is killed for the same excess.
	killGrace = time.Second
	// maxKills is how many processes are killed for one excess before the
	// sandbox ends.
	maxKills = 3
	// readers is how many processes are measured at once.
	readers = 8
	// memoryFile and filestorePrefix name the files in which the sandbox
	// keeps its memory, and what it writes to its files.
	memoryFile      = "/memfd:runsc-memory (deleted)"
	filestorePrefix = "runsc-filestore"
	// limitSaveTimeout bounds how long runsc writes the save at the memory
	// limit, while the sandbox holds its memory; a save of a full disk takes
	// minutes.
	limitSaveTimeout = 30 * time.Minute
)

// watch measures the memory and the disk of the sandbox until it ends.
// gVisor gives the memory limit to the programs as the total memory, and
// does not enforce it: above the limit, the watch kills the process that
// uses the most memory, and saves and ends the sandbox if that does not
// help, or at twice the limit, which only many processes that grow at once
// reach before a kill. Of the disk, the watch remembers when it was last
// nearly full, for FullDisk.
func (s *Sandbox) watch(ctx context.Context) error {
	pid, err := s.pid(ctx)
	if err != nil {
		return err
	}
	memory, disk, err := openUsage(pid)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return errors.Join(errors.New("the sandbox ended"), closeAll(memory, disk))
	}
	watchCtx, stop := context.WithCancel(context.Background())
	s.disk, s.stopWatch = disk, stop
	s.watching.Go(func() { s.watchUsage(watchCtx, memory, disk) })
	return nil
}

// FullDisk returns what the log of a step says when the sandbox uses
// nearly all of its disk, where a write fails as on a full disk, or did at
// a measure of the watch since since, and whether it does or did.
func (s *Sandbox) FullDisk(since time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disk == nil {
		return "", false
	}
	used := allocated(s.disk)
	if !s.nearlyFull(used) {
		if s.fullAt.Before(since) {
			return "", false
		}
		used = s.fullUsed
	}
	return fmt.Sprintf("the sandbox used %s of its disk of %s; a write past it fails as on a full disk",
		sandbox.FormatSize(used), sandbox.FormatSize(s.cfg.Disk)), true
}

// Scratch returns the bytes of the filestore while the watch runs: what the
// sandbox wrote to its files since it started, in a file that runsc
// unlinked.
func (s *Sandbox) Scratch() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disk == nil {
		return 0
	}
	return allocated(s.disk)
}

// nearlyFull tells whether used bytes of the disk come so close to its
// size that a write fails.
func (s *Sandbox) nearlyFull(used int64) bool {
	return used >= s.cfg.Disk/100*95
}

// measureDisk remembers when the disk, whose file is disk, is nearly full.
func (s *Sandbox) measureDisk(disk *os.File) {
	if used := allocated(disk); s.nearlyFull(used) {
		s.mu.Lock()
		s.fullAt, s.fullUsed = time.Now(), used
		s.mu.Unlock()
	}
}

// openUsage opens the files of the sandbox process pid whose allocated
// blocks are its memory and what it wrote to its files. No program of a step
// runs in the sandbox yet, so no other file that the process holds has such
// a name. The folder of the file tells nothing: the kernel names it from the
// root of its mount, as /dagu/... for /data/dagu/... where /data is a disk
// of its own.
func openUsage(pid int) (memory, disk *os.File, err error) {
	fds := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fds)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(fds, e.Name()))
		if err != nil {
			continue
		}
		switch {
		case memory == nil && target == memoryFile:
			memory, err = os.Open(filepath.Join(fds, e.Name())) //nolint:gosec // a file of the sandbox
		case disk == nil && strings.HasPrefix(filepath.Base(target), filestorePrefix):
			disk, err = os.Open(filepath.Join(fds, e.Name())) //nolint:gosec // a file of the sandbox
		}
		if err != nil {
			return nil, nil, errors.Join(err, closeAll(memory, disk))
		}
	}
	if memory == nil || disk == nil {
		return nil, nil, errors.Join(fmt.Errorf("the sandbox process %d lacks the file of its memory or of its disk", pid), closeAll(memory, disk))
	}
	return memory, disk, nil
}

func closeAll(files ...*os.File) error {
	var errs []error
	for _, f := range files {
		if f != nil {
			errs = append(errs, f.Close())
		}
	}
	return errors.Join(errs...)
}

// allocated returns the bytes that f takes.
func allocated(f *os.File) int64 {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return 0
	}
	return st.Blocks * 512
}

// watchUsage measures memory and disk until ctx is done. A kill runs on
// its own, so that the measures, and the limit at twice the memory, go on
// meanwhile. The disk stays open for FullDisk.
func (s *Sandbox) watchUsage(ctx context.Context, memory, disk *os.File) {
	defer func() { _ = memory.Close() }()
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	hard := 2 * s.cfg.Memory
	var kills int
	var lastKill time.Time
	// killed gets whether the kill that runs found a process to kill.
	var killed chan bool
	for {
		select {
		case <-ctx.Done():
			return
		case ok := <-killed:
			killed, lastKill = nil, time.Now()
			if used := allocated(memory); !ok && used > s.cfg.Memory {
				s.endAtLimit(used)
				return
			}
			continue
		case <-ticker.C:
		}
		s.measureDisk(disk)
		switch used := allocated(memory); {
		case used <= s.cfg.Memory:
			kills = 0
		case used > hard:
			s.endAtLimit(used)
			return
		case killed != nil || time.Since(lastKill) < killGrace:
		case kills == maxKills:
			s.endAtLimit(used)
			return
		default:
			kills++
			result := make(chan bool, 1)
			killed = result
			s.watching.Go(func() { result <- s.killLargest(ctx, used) })
		}
	}
}

func (s *Sandbox) limit(l Limit) {
	if s.cfg.OnLimit != nil {
		s.cfg.OnLimit(l)
	}
}

// endAtLimit saves the files of the sandbox, which uses used bytes of
// memory, and ends it, as Stop does: the save pauses the sandbox, so that
// its memory grows no more, and keeps no file in memory. While runsc writes
// another save, which pauses the sandbox too, the save at the limit follows
// it. When a stop saves and ends the sandbox already, endAtLimit waits for
// that save instead.
func (s *Sandbox) endAtLimit(used int64) {
	text := fmt.Sprintf("the sandbox used %s of memory, over its limit of %s, and Dagu ended it",
		sandbox.FormatSize(used), sandbox.FormatSize(s.cfg.Memory))
	s.limit(Limit{Ended: true, Text: text})
	ctx, cancel := context.WithTimeout(context.Background(), limitSaveTimeout)
	defer cancel()
	if err := s.save(ctx, false); err != nil {
		s.mu.Lock()
		s.failure = fmt.Errorf("%s, without a save of its files: %w", text, err)
		s.mu.Unlock()
	}
}

// guestProcess is a process in the sandbox, as runsc lists it.
type guestProcess struct {
	PID  int    `json:"pid"`
	PGID int    `json:"pgid"`
	Cmd  string `json:"cmd"`
	// rss is the memory of the process in bytes.
	rss int64
}

// killLargest kills the process in the sandbox, other than init, that uses
// the most memory. It returns false when there is none.
func (s *Sandbox) killLargest(ctx context.Context, used int64) bool {
	ctx, cancel := context.WithTimeout(ctx, killGrace*5)
	defer cancel()
	procs, err := s.processes(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "list the processes of the sandbox: %v\n", err)
		return false
	}
	var largest *guestProcess
	for i := range procs {
		if p := &procs[i]; p.PID != 1 && (largest == nil || p.rss > largest.rss) {
			largest = p
		}
	}
	if largest == nil {
		return false
	}
	// The limit goes out first, so that it reaches the step before the end
	// of the process does.
	s.limit(Limit{Group: largest.PGID, Text: fmt.Sprintf(
		"the sandbox used %s of memory, over its limit of %s, and Dagu killed its largest process, %s (%d), which used %s",
		sandbox.FormatSize(used), sandbox.FormatSize(s.cfg.Memory), largest.Cmd, largest.PID, sandbox.FormatSize(largest.rss))})
	if _, err := s.run(ctx, "kill", "--pid", strconv.Itoa(largest.PID), containerID, "KILL"); err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "kill process %d of the sandbox: %v\n", largest.PID, err)
		return false
	}
	return true
}

// processes lists the processes of the sandbox with the memory of each.
// A process that ended since the list was taken has none.
func (s *Sandbox) processes(ctx context.Context) ([]guestProcess, error) {
	out, err := s.run(ctx, "debug", "--ps", "--format", "json", containerID)
	if err != nil {
		return nil, err
	}
	var procs []guestProcess
	if err := json.Unmarshal(out, &procs); err != nil {
		return nil, fmt.Errorf("read the processes of the sandbox: %w", err)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, readers)
	for i := range procs {
		p := &procs[i]
		if p.PID == 1 {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			// The second field of statm is the resident memory in pages.
			statm, err := s.run(ctx, "read", containerID, "/proc/"+strconv.Itoa(p.PID)+"/statm")
			if err != nil {
				return
			}
			if fields := strings.Fields(string(statm)); len(fields) > 1 {
				pages, _ := strconv.ParseInt(fields[1], 10, 64)
				p.rss = pages * int64(os.Getpagesize())
			}
		})
	}
	wg.Wait()
	return procs, nil
}
