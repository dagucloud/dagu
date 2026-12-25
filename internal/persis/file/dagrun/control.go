// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
)

const (
	// commandsDir is the directory of an attempt that holds the commands sent
	// to its run, one file each. It is created with the first command.
	commandsDir = "commands"
	// commandFileExt names a complete command file. An atomic write that did
	// not finish leaves a file with another extension.
	commandFileExt = ".json"
)

// ControlLog returns the control log of the attempt.
func (att *Attempt) ControlLog() dagrun.ControlLog {
	return controlLog{attemptDir: att.Dir()}
}

// controlLog is the control log in the directory of an attempt. The lock of
// the run is there too, as only the latest attempt of a run changes. In the
// directory of the run, it would change the time that the day index compares.
type controlLog struct {
	attemptDir string
}

func (l controlLog) Lock(ctx context.Context) (func() error, error) {
	// Taking the lock creates its directory, which would bring back a run
	// that was removed.
	if _, err := fileutil.Stat(l.attemptDir); err != nil {
		return nil, err
	}
	lock := l.lock()
	if err := lock.Lock(ctx); err != nil {
		return nil, err
	}
	return lock.Unlock, nil
}

func (l controlLog) AwaitUnlock(ctx context.Context) error {
	for lock := l.lock(); lock.IsLocked(); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockRetryInterval):
		}
	}
	return nil
}

func (l controlLog) lock() dirlock.DirLock {
	return dirlock.New(l.attemptDir, &dirlock.LockOptions{
		StaleThreshold: LockStaleThreshold,
		RetryInterval:  lockRetryInterval,
	})
}

func (l controlLog) Append(cmd dagrun.Command) error {
	data, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("encode command: %w", err)
	}
	path := l.path(cmd)
	if err := fileutil.MkdirAllDurable(filepath.Dir(path), 0750); err != nil {
		return fmt.Errorf("create control log: %w", err)
	}
	return fileutil.WriteFileAtomic(path, data, 0600)
}

func (l controlLog) Commands() ([]dagrun.Command, error) {
	dir := filepath.Join(l.attemptDir, commandsDir)
	entries, err := fileutil.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var (
		commands []dagrun.Command
		errs     []error
	)
	// The names sort by the time of the command, as its ID does.
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), commandFileExt) {
			continue
		}
		cmd, err := readCommand(filepath.Join(dir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // answered meanwhile
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		commands = append(commands, cmd)
	}
	return commands, errors.Join(errs...)
}

func readCommand(path string) (dagrun.Command, error) {
	data, err := fileutil.ReadFile(path)
	if err != nil {
		return dagrun.Command{}, err
	}
	var cmd dagrun.Command
	if err := json.Unmarshal(data, &cmd); err != nil {
		return dagrun.Command{}, fmt.Errorf("decode command %s: %w", path, err)
	}
	return cmd, nil
}

func (l controlLog) Remove(commands []dagrun.Command) error {
	var errs []error
	for _, cmd := range commands {
		if err := fileutil.Remove(l.path(cmd)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l controlLog) path(cmd dagrun.Command) string {
	return filepath.Join(l.attemptDir, commandsDir, cmd.ID+commandFileExt)
}
