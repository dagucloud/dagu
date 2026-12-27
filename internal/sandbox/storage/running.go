// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// sandbox.max_memory and sandbox.max_cpus bound the sandboxes that run at
// once over every Dagu process of a host, by the sum of their memory and
// of their CPUs (Spec 117, "Configuration"):
//
//	running/<key>   one per sandbox that runs or starts, with its share;
//	                its owner holds its lock
//	waiting/<turn>  one per owner that waits for a share; the owner holds
//	                its lock, and the numbers of the names order the turns
//
// The host releases the lock of a file when its process ends, also when it
// is killed, and a file whose lock nobody holds counts no more. Both folders
// change only under running.lock. An owner holds a share while its sandbox
// starts or runs, or while a step uses or waits for it. An owner takes a
// share only when no turn comes before its own, so that small sandboxes do
// not starve a large one. The owner whose turn is first asks idle
// sandboxes to stop, the one that a step used the longest ago first, until
// the shares of those that agreed make room for its own.

// Share is what a sandbox that runs or starts holds of the limits of its
// host.
type Share struct {
	// Dir is the folder of the sandbox.
	Dir    string `json:"dir"`
	CPUs   int    `json:"cpus"`
	Memory int64  `json:"memory"`
}

// sum returns the CPUs and the memory of shares together.
func sum(shares []Share) Share {
	var s Share
	for _, sh := range shares {
		s.CPUs += sh.CPUs
		s.Memory += sh.Memory
	}
	return s
}

// Admit returns nil when a sandbox with cpus and memory, in bytes, fits
// within l while no other sandbox runs, and otherwise an error that names
// the size, the limit, and its key: such a sandbox never runs. A size of
// 0, which a description of a sandbox leaves out, fits.
func (l Limits) Admit(cpus int, memory int64) error {
	switch {
	case memory > l.MaxMemory:
		return fmt.Errorf("the sandbox asks for %s of memory, over the %s of %s of this host",
			sandbox.FormatSize(memory), sandbox.FormatSize(l.MaxMemory), config.SandboxMaxMemoryKey)
	case l.MaxCPUs > 0 && cpus > l.MaxCPUs:
		return fmt.Errorf("the sandbox asks for %d CPUs, over the %d of %s of this host", cpus, l.MaxCPUs, config.SandboxMaxCPUsKey)
	}
	return nil
}

// Fits reports whether need fits within l beside the shares of running.
func (l Limits) Fits(running []Share, need Share) bool {
	held := sum(running)
	return held.Memory+need.Memory <= l.MaxMemory && (l.MaxCPUs == 0 || held.CPUs+need.CPUs <= l.MaxCPUs)
}

// Held is a file of running/ or waiting/ whose lock this process holds.
type Held struct {
	lock *flock.Flock
	path string
	// Share is what a file of running/ holds.
	Share Share
}

// Release removes the file and releases its lock.
func (h *Held) Release() error {
	err := os.Remove(h.path)
	return errors.Join(err, h.lock.Close())
}

// Turn is the turn of an owner among those of a host that wait for a share.
// The zero value is an owner that has none yet.
type Turn struct {
	held *Held
}

// Release gives up the turn, if the owner has one.
func (t *Turn) Release() error {
	if t.held == nil {
		return nil
	}
	return t.held.Release()
}

// SlotLook is what a look for a share found while the share did not fit.
type SlotLook struct {
	// Running are the shares of the sandboxes that run or start.
	Running []Share
	// Ahead counts the owners whose turns come before this one.
	Ahead int
}

// WaitText tells why need did not fit within lim: what it needs, what the
// sandboxes that run hold, and the limit.
func (l SlotLook) WaitText(need Share, lim Limits) string {
	used := sum(l.Running)
	text := fmt.Sprintf("The sandbox needs %s of memory, and the sandboxes that run on this host hold %s of the %s of %s.",
		sandbox.FormatSize(need.Memory), sandbox.FormatSize(used.Memory), sandbox.FormatSize(lim.MaxMemory), config.SandboxMaxMemoryKey)
	if lim.MaxCPUs > 0 {
		text += fmt.Sprintf(" It needs %d CPUs, and they hold %d of the %d of %s.", need.CPUs, used.CPUs, lim.MaxCPUs, config.SandboxMaxCPUsKey)
	}
	switch {
	case l.Ahead == 1:
		text += " Another sandbox waits for its share before it."
	case l.Ahead > 1:
		text += " " + strconv.Itoa(l.Ahead) + " other sandboxes wait for their shares before it."
	}
	return text
}

// TryTakeSlot takes need, the share of the sandbox in need.Dir, among the
// sandboxes that run at once on host, if no other turn comes before turn and
// need fits within lim. Otherwise it returns what it found, and turn is the
// last turn if it was none. The caller releases turn once it waits no more.
func TryTakeSlot(host string, need Share, lim Limits, turn *Turn) (*Held, SlotLook, error) {
	runningPath, waitingPath := filepath.Join(host, runningDir), filepath.Join(host, waitingDir)
	for _, path := range []string{runningPath, waitingPath} {
		if err := os.MkdirAll(path, dirMode); err != nil {
			return nil, SlotLook{}, err
		}
	}
	unlock, err := lockRunning(context.Background(), host)
	if err != nil {
		return nil, SlotLook{}, err
	}
	defer unlock()
	running, err := readShares(runningPath)
	if err != nil {
		return nil, SlotLook{}, err
	}
	var look SlotLook
	var last uint64
	err = eachHeld(waitingPath, func(name string) error {
		n, err := strconv.ParseUint(name, 10, 64)
		if err != nil {
			return fmt.Errorf("the turn %s: %w", name, err)
		}
		if turn.held == nil || name < filepath.Base(turn.held.path) {
			look.Ahead++
		}
		last = max(last, n)
		return nil
	})
	if err != nil {
		return nil, SlotLook{}, err
	}
	if look.Ahead == 0 && lim.Fits(running, need) {
		data, err := json.Marshal(need)
		if err != nil {
			return nil, SlotLook{}, err
		}
		slot, err := hold(filepath.Join(runningPath, sandbox.Key(need.Dir)), data)
		if err != nil {
			return nil, SlotLook{}, err
		}
		slot.Share = need
		return slot, SlotLook{}, nil
	}
	if turn.held == nil {
		if turn.held, err = hold(filepath.Join(waitingPath, fmt.Sprintf("%020d", last+1)), nil); err != nil {
			return nil, SlotLook{}, err
		}
	}
	look.Running = running
	return nil, look, nil
}

// runningShares returns the shares of the sandboxes that run or start on
// host.
func runningShares(ctx context.Context, host string) ([]Share, error) {
	runningPath := filepath.Join(host, runningDir)
	if _, err := os.Stat(runningPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	unlock, err := lockRunning(ctx, host)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readShares(runningPath)
}

// lockRunning takes running.lock of host, and waits while another process
// holds it, until ctx is done.
func lockRunning(ctx context.Context, host string) (unlock func(), err error) {
	return sandbox.LockWait(ctx, sandbox.NewLock(filepath.Join(host, runningLockFile)))
}

// readShares returns the shares of the files of dir, running/. Only a
// process that holds running.lock calls it.
func readShares(dir string) ([]Share, error) {
	var shares []Share
	err := eachHeld(dir, func(name string) error {
		data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a file of running/
		if err != nil {
			return err
		}
		var s Share
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("read the share %s: %w", name, err)
		}
		shares = append(shares, s)
		return nil
	})
	return shares, err
}

// hold makes the file at path with data, and holds its lock. Only a process
// that holds running.lock calls it.
func hold(path string, data []byte) (*Held, error) {
	lock := sandbox.NewLock(path)
	ok, err := lock.TryLock()
	if err == nil && !ok {
		err = fmt.Errorf("another process holds %s", path)
	}
	if err == nil {
		err = os.WriteFile(path, data, fileMode) // #nosec G703 -- a file of running/ or waiting/ of the host
	}
	if err != nil {
		return nil, errors.Join(err, os.Remove(path), lock.Close()) // #nosec G703 -- a file of running/ or waiting/ of the host
	}
	return &Held{lock: lock, path: path}, nil
}

// eachHeld calls fn with the name of each file in dir whose lock a process
// holds, and removes the others, whose processes ended. Only a process that
// holds running.lock calls it.
func eachHeld(dir string, fn func(name string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		lock := flock.New(path, flock.SetFlag(os.O_RDWR))
		free, err := lock.TryLock()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Its owner released it meanwhile.
			continue
		case err != nil:
			return err
		case free:
			err = errors.Join(os.Remove(path), lock.Close())
		default:
			err = fn(e.Name())
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
