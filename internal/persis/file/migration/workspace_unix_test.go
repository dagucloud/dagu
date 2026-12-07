// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DAG directory that is a link, as to a checkout, still has its labelled
// files that discovery leaves out recorded.
func TestRunRecordsUnlistedFilesBehindLinkedDAGsDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := &workspaceInstall{root: t.TempDir()}
	in.cfg = v2Install(in.root)
	checkout := t.TempDir()
	require.NoError(t, os.Symlink(checkout, in.cfg.Paths.DAGsDir))
	nested := filepath.Join(checkout, "sub", "nested.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
	require.NoError(t, os.WriteFile(nested, []byte("labels:\n  - workspace: gone\nsteps:\n  - run: echo\n"), 0o600))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	real, err := filepath.EvalSymlinks(nested)
	require.NoError(t, err)
	label, hideOnly, err := projectregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.ProjectsDir).UnsettledLabel(ctx, real)
	require.NoError(t, err)
	assert.Equal(t, "workspace=gone", label)
	assert.True(t, hideOnly)
}
