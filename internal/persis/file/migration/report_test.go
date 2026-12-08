// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The preview of a v2 install with workspaces names the project each
// workspace becomes, the files that run in place, the paths that move, and
// each item that needs attention, and leaves every file of the install as it
// was.
func TestPreviewChangesNothing(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Queues.Enabled = true
	in.writeFile(t, "dags/nightly.yaml", "labels:\n  - workspace: billing\nqueue: batch\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/backup.yaml", "queue: batch\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/shared.yaml", "labels:\n  - workspace: billing\nqueue: shared\nsteps:\n  - run: echo\n")
	before := snapshot(t, in.root)

	report, err := Preview(context.Background(), in.cfg, []string{"cleanup:run_1"})
	require.NoError(t, err)

	assert.Equal(t, before, snapshot(t, in.root))
	require.Len(t, report.Projects, 2)
	billing, con := report.Projects[0], report.Projects[1]
	assert.Equal(t, "billing", billing.Name)
	assert.Equal(t, "billing", billing.DisplayName)
	assert.Len(t, billing.Files, 3)
	assert.True(t, billing.BaseConfigV2Order)
	assert.Equal(t, filepath.Join(in.cfg.Paths.DataDir, "projects", "billing"), billing.StateDir)
	assert.Equal(t, "con-2", con.Name)
	assert.Equal(t, "con", con.DisplayName)
	assert.Contains(t, report.Moves, ReportMove{
		From: filepath.Join(in.root, "data", "dag-runs"),
		To:   filepath.Join(in.cfg.Paths.DataDir, "projects", "default", "runs"),
	})

	kinds := make([]string, 0, len(report.Attention))
	for _, group := range report.Attention {
		kinds = append(kinds, group.Kind)
		assert.NotEmpty(t, group.Title)
		assert.NotEmpty(t, group.Action)
	}
	assert.Equal(t, []string{
		attentionLiveRun, attentionRenamed, attentionInPlace, attentionUnsettled, attentionSharedQueue,
	}, kinds)
	assert.Equal(t, []string{"cleanup:run_1"}, report.Attention[0].Items)
	assert.Equal(t, []string{`workspace "con" becomes project "con-2", since "con" is not a valid project name`},
		report.Attention[1].Items)
	require.Len(t, report.Attention[3].Items, 1)
	assert.Contains(t, report.Attention[3].Items[0], "typo.yaml (workspace=nowhere)")
	// The queue that config.yaml defines stays one queue.
	assert.Equal(t, []string{"batch (projects billing, default)"}, report.Attention[4].Items)
}

// The first start makes the projects that the preview names, from the same
// workspaces and with the same files, and refuses a preview once it moved
// state.
func TestPreviewMatchesFirstStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	report, err := Preview(ctx, in.cfg, nil)
	require.NoError(t, err)

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	registry := projectregistry.New(in.cfg.Paths.DataDir)
	registered, err := registry.List(ctx)
	require.NoError(t, err)
	registered = slices.DeleteFunc(registered, func(p project.Project) bool { return p.Name == project.DefaultName })
	require.Len(t, registered, len(report.Projects))
	for i, p := range registered {
		previewed := report.Projects[i]
		assert.Equal(t, previewed.Name, p.Name)
		assert.Equal(t, previewed.DisplayName, p.DisplayName)
		files, err := registry.InPlace(in.cfg.Paths.ProjectsDir).InPlaceFiles(ctx, p.Name)
		require.NoError(t, err)
		assert.ElementsMatch(t, previewed.Files, files)
	}

	_, err = Preview(ctx, in.cfg, nil)
	require.ErrorContains(t, err, "already migrated")
}

// fileState is what a snapshot records of each file and directory.
type fileState struct {
	mode    fs.FileMode
	size    int64
	modTime time.Time
}

// snapshot records the name, mode, size, and modification time of each file
// and directory below root.
func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	files := make(map[string]fileState)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[path] = fileState{mode: info.Mode(), size: info.Size(), modTime: info.ModTime()}
		return nil
	}))
	return files
}
