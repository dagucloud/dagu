// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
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

// LeaseAsBuild asks the owner of the sandbox in dir for a lease, as a dagu
// of another build does, and reports whether the owner retired. The owner
// retires before it reads the settings of the lease.
func LeaseAsBuild(dir, build string) (bool, error) {
	conn, err := storage.Box{Dir: dir}.Dial()
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	if err := ownerwire.WriteFrame(conn, ownerwire.Request{Lease: &ownerwire.LeaseRequest{Build: build}}); err != nil {
		return false, err
	}
	var rep ownerwire.Reply
	if err := ownerwire.ReadFrame(conn, &rep); err != nil {
		return false, err
	}
	if rep.Error != "" {
		return false, errors.New(rep.Error)
	}
	return rep.Retired, nil
}

// StopAndWait stops the sandbox name of ns, as client.Stop does, and waits
// until it stopped.
func StopAndWait(ctx context.Context, host storage.Host, ns storage.Namespace, name string) error {
	e, err := client.Stop(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}

// DeleteAndWait deletes the sandbox name of ns, as client.Delete does, and
// waits until it was deleted.
func DeleteAndWait(ctx context.Context, host storage.Host, ns storage.Namespace, name string) error {
	e, err := client.Delete(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}
