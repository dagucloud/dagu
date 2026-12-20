// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// TestLifecycleLockTakenOver proves that held reports a lock that another
// process took over, also once a background renewal has found it lost.
func TestLifecycleLockTakenOver(t *testing.T) {
	prev := lifecycleLockBeat
	lifecycleLockBeat = 10 * time.Millisecond
	t.Cleanup(func() { lifecycleLockBeat = prev })
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}}

	err := withLifecycleLock(context.Background(), cfg, func(held func() error) error {
		require.NoError(t, held())
		dir := filepath.Join(cfg.Paths.DataDir, lifecycleLockDirName)
		require.NoError(t, dirlock.ForceUnlock(dir))
		taker := dirlock.New(dir, nil)
		require.NoError(t, taker.TryLock())
		t.Cleanup(func() { _ = taker.Unlock() })
		// Several background renewals run before held is called again.
		time.Sleep(10 * lifecycleLockBeat)
		return held()
	})
	require.ErrorIs(t, err, namespace.ErrLifecycleBusy)
}

// TestLifecycleLockUncheckable proves that held fails when it cannot read
// the lock to check that it is held.
func TestLifecycleLockUncheckable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not stop this user's reads")
	}
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}}

	err := withLifecycleLock(context.Background(), cfg, func(held func() error) error {
		dir := filepath.Join(cfg.Paths.DataDir, lifecycleLockDirName)
		require.NoError(t, os.Chmod(dir, 0))
		defer func() { require.NoError(t, os.Chmod(dir, 0o750)) }()
		return held()
	})
	require.ErrorContains(t, err, "renew the namespace lifecycle lock")
	require.NotErrorIs(t, err, namespace.ErrLifecycleBusy)
}

// TestCreateNamespaceLockTakenOver proves that a create whose lifecycle lock
// another process took over registers and makes nothing.
func TestCreateNamespaceLockTakenOver(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{NamespacesEnabled: true, Paths: config.PathsConfig{
		DAGsDir:       filepath.Join(t.TempDir(), "dags"),
		NamespacesDir: filepath.Join(t.TempDir(), "namespaces"),
		DataDir:       t.TempDir(),
	}}
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	// The lock is lost before the registry changes, or after.
	for checks := range 2 {
		var made int
		held := func() error {
			if made == checks {
				return namespace.ErrLifecycleBusy
			}
			made++
			return nil
		}
		_, err := createNamespace(ctx, cfg, registry, namespace.CreateInput{Name: "weather"}, held)
		require.ErrorIs(t, err, namespace.ErrLifecycleBusy)
		_, err = registry.Get(ctx, "weather")
		require.ErrorIs(t, err, namespace.ErrNotFound)
		require.NoDirExists(t, filepath.Join(cfg.Paths.NamespacesDir, "weather"))
	}
}
