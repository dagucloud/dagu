// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package client

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// testSettings are the settings of a sandbox that a test makes.
func testSettings() storage.Settings {
	return storage.Settings{Image: "test", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}
}

// stopAndWait stops the sandbox name of ns, as Stop does, and waits until
// it stopped.
func stopAndWait(ctx context.Context, host storage.Host, ns storage.Namespace, name string) error {
	e, err := Stop(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}

// deleteAndWait deletes the sandbox name of ns, as Delete does, and waits
// until it was deleted.
func deleteAndWait(ctx context.Context, host storage.Host, ns storage.Namespace, name string) error {
	e, err := Delete(ctx, host, ns, name)
	if err != nil {
		return err
	}
	return e.Wait(ctx)
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
	}
}

// tempDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
