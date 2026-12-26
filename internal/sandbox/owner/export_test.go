// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// SetIdleTimeout sets how long a sandbox stays idle before its owner stops
// it.
func SetIdleTimeout(d time.Duration) { idleTimeout = d }

// SetSaveDelay sets how long a named sandbox stays idle before its owner
// saves it.
func SetSaveDelay(d time.Duration) { saveDelay = d }

// SetDefaultImage sets the image of a sandbox that Dagu makes for a step or
// a shell without an image.
func SetDefaultImage(ref string) { defaultImage = ref }

// LeaseAsBuild asks the owner of the sandbox in dir for a lease of sb on
// host, as a dagu of another build does, and reports whether the owner
// retired.
func LeaseAsBuild(host Host, dir, build string, sb ir.Sandbox) (bool, error) {
	conn, err := dial(dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	set, err := settingsOf(sb, host)
	if err != nil {
		return false, err
	}
	if err := writeFrame(conn, request{Lease: &leaseRequest{Build: build, Settings: set}}); err != nil {
		return false, err
	}
	var rep reply
	if err := readFrame(conn, &rep); err != nil {
		return false, err
	}
	if rep.Error != "" {
		return false, errors.New(rep.Error)
	}
	return rep.Retired, nil
}

// StopAndWait stops the sandbox name of ns, as Stop does, and waits until
// it stopped.
func StopAndWait(ctx context.Context, host Host, ns Namespace, name string) error {
	e, err := Stop(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}

// DeleteAndWait deletes the sandbox name of ns, as Delete does, and waits
// until it was deleted.
func DeleteAndWait(ctx context.Context, host Host, ns Namespace, name string) error {
	e, err := Delete(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}
