// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespacerecord"
)

// TestNamespaceState proves Spec 102 "Changed on Disk": a namespace whose DAG
// directory is gone is missing, and one marked deleting says so.
func TestNamespaceState(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	state := func() persisfile.NamespaceState {
		p, err := f.registry.Get(ctx, "weather")
		require.NoError(t, err)
		state, err := f.server.NamespaceState(ctx, p)
		require.NoError(t, err)
		return state
	}

	assert.Equal(t, persisfile.NamespaceStateActive, state())
	require.NoError(t, fileutil.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, "weather")))
	assert.Equal(t, persisfile.NamespaceStateMissing, state())
	_, err := f.registry.SetDeleting(ctx, f.weather.ID, true)
	require.NoError(t, err)
	assert.Equal(t, persisfile.NamespaceStateDeleting, state())
}

// TestUnattachedStateDirs proves that a state directory recording a namespace
// the registry lacks is listed, and one recording a registered namespace is
// not.
func TestUnattachedStateDirs(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	old := filepath.Join(f.cfg.Paths.DataDir, "namespaces", "intraday")
	require.NoError(t, namespacerecord.Write(old, namespacerecord.Record{ID: "an-older-id", Name: "intraday"}))
	require.NoError(t, os.MkdirAll(filepath.Join(f.cfg.Paths.DataDir, "namespaces", "no-record"), 0o750))

	dirs, err := f.server.UnattachedStateDirs(ctx, f.registry)
	require.NoError(t, err)
	assert.Equal(t, []persisfile.UnattachedStateDir{{Path: old, Name: "intraday", ID: "an-older-id"}}, dirs)

	// Create refuses on a state directory in a path set apart, so the
	// listing names it too.
	f.cfg.Paths.Explicit.LogDir = true
	setApart := filepath.Join(f.cfg.Paths.LogDir, ".namespaces", "billing")
	require.NoError(t, namespacerecord.Write(setApart, namespacerecord.Record{ID: "a-billing-id", Name: "billing"}))
	_, err = persisfile.CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "billing"})
	require.ErrorIs(t, err, namespace.ErrStateDirTaken)
	dirs, err = f.server.UnattachedStateDirs(ctx, f.registry)
	require.NoError(t, err)
	assert.Contains(t, dirs, persisfile.UnattachedStateDir{Path: setApart, Name: "billing", ID: "a-billing-id"})
}
