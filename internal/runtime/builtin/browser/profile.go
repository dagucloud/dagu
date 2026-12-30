// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
)

const (
	profilesDirName   = "profiles"
	profileLockSuffix = ".lock"
	profileDirMode    = 0o700
)

// profileLease holds exclusive use of a persistent browser profile. Chrome
// cannot share a profile directory between processes, so runs using the same
// profile wait for each other.
type profileLease struct {
	dir  string
	lock dirlock.DirLock
	stop context.CancelFunc
	// onRelease, if set, runs once the profile is unlocked.
	onRelease func()
}

// profileHeldError reports a profile whose browser something else keeps
// open: a step waiting for input, a browser session, or a running step.
type profileHeldError struct {
	message string
}

func (e *profileHeldError) Error() string { return e.message }

// profilesDir returns the directory of the profiles of the namespace whose
// data directory is namespaceDataDir. Each profile is a directory there,
// named by the profile.
func profilesDir(namespaceDataDir string) string {
	return filepath.Join(namespaceDataDir, browserhost.DataDirName, profilesDirName)
}

// acquireProfile takes the profile in dir for the record ownRecordID. When
// wait is set, it waits while another browser uses the profile; otherwise
// it fails at once. Either way it fails fast when a step waiting for input
// or a browser session keeps the profile's browser open between uses.
func acquireProfile(ctx context.Context, browserDir, dir, ownRecordID string, wait bool) (*profileLease, error) {
	name := filepath.Base(dir)
	lockDir := dir + profileLockSuffix
	if err := os.MkdirAll(dir, profileDirMode); err != nil {
		return nil, fmt.Errorf("create browser profile %q: %w", name, err)
	}
	if err := os.MkdirAll(lockDir, profileDirMode); err != nil {
		return nil, fmt.Errorf("create browser profile lock %q: %w", name, err)
	}
	lock := dirlock.New(lockDir, nil)
	var err error
	if wait {
		err = lock.Lock(ctx)
	} else {
		err = lock.TryLock()
	}
	if errors.Is(err, dirlock.ErrLockConflict) {
		if heldErr := profileHolder(browserDir, dir, ownRecordID); heldErr != nil {
			return nil, heldErr
		}
		return nil, &profileHeldError{message: fmt.Sprintf("browser profile %q is in use by a running browser step", name)}
	}
	if err != nil {
		return nil, fmt.Errorf("lock browser profile %q: %w", name, err)
	}
	if heldErr := profileHolder(browserDir, dir, ownRecordID); heldErr != nil {
		_ = lock.Unlock()
		return nil, heldErr
	}
	stop := agentstep.KeepLockAlive(ctx, lock)
	return &profileLease{dir: dir, lock: lock, stop: stop}, nil
}

// profileHolder returns why a browser kept open between uses holds the
// profile in dir, or nil when none does. ownRecordID is not counted. A
// browser holds the profile whose directory it runs on, also when its
// record spells that directory another way, as through a symbolic link.
func profileHolder(browserDir, dir, ownRecordID string) error {
	profile, err := os.Stat(dir)
	if err != nil {
		return err
	}
	holds := func(record browserhost.Record) bool {
		if record.ID == ownRecordID {
			return false
		}
		info, err := os.Stat(record.UserDataDir)
		return err == nil && os.SameFile(info, profile)
	}
	name := filepath.Base(dir)
	steps, err := browserhost.NewStore(browserDir).List()
	if err != nil {
		return err
	}
	for _, record := range steps {
		if record.State == browserhost.StateDetached && holds(record) {
			return &profileHeldError{message: fmt.Sprintf("browser profile %q is held by DAG run %s, which is waiting for input", name, record.DAGRunID)}
		}
	}
	sessions, err := browserhost.NewInteractiveStore(browserDir).List()
	if err != nil {
		return err
	}
	for _, record := range sessions {
		held := record.State == browserhost.StateInteractive || record.State == browserhost.StateRunning
		if held && holds(record) {
			return &profileHeldError{message: fmt.Sprintf("browser profile %q is held by browser session %s; close it with \"dagu browser session close %s\"",
				name, record.ID, record.ID)}
		}
	}
	return nil
}

func (l *profileLease) release() {
	if l == nil {
		return
	}
	l.stop()
	_ = l.lock.Unlock()
	if l.onRelease != nil {
		l.onRelease()
		l.onRelease = nil
	}
}
