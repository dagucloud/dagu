// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/project"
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
	require.ErrorIs(t, err, project.ErrLifecycleBusy)
}
