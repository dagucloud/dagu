// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubWorkspaceBundleClient struct {
	data []byte
	err  error
}

func (stubWorkspaceBundleClient) PutWorkspaceBundle(context.Context, workspacebundle.Descriptor, []byte) error {
	return nil
}

func (c stubWorkspaceBundleClient) GetWorkspaceBundle(context.Context, string) ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.data, nil
}

// Targets whose names differ only in characters a file name cannot hold, such
// as etl.daily and etl_daily, get separate work directories for one run ID.
func TestRemoteWorkspacePrefixKeepsSimilarTargetsApart(t *testing.T) {
	t.Parallel()

	dotted := remoteWorkspacePrefix(&coordinatorv1.Task{Target: "etl.daily", DagRunId: "run-1"})
	underscored := remoteWorkspacePrefix(&coordinatorv1.Task{Target: "etl_daily", DagRunId: "run-1"})
	assert.NotEqual(t, dotted, underscored)
}

// Each attempt of a run gets a new private folder that only the worker user
// can pass, so that two attempts at once, or a folder that another user made
// first, never share a workspace (Spec 103, "Isolation", rule 3).
func TestRemoteWorkspacePrivateDir(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{Target: "etl", DagRunId: "run-1"}
	first, _, err := remoteWorkspacePrivateDir(task, config.SandboxConfig{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(first) })
	second, _, err := remoteWorkspacePrivateDir(task, config.SandboxConfig{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(second) })

	assert.NotEqual(t, first, second)
	info, err := os.Lstat(first)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	if goruntime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
}

func TestMaterializeTaskWorkspaceCleansWorkDirOnExtractFailure(t *testing.T) {
	t.Parallel()

	data := []byte("not a gzip bundle")
	workDir := filepath.Join(t.TempDir(), "workspace")
	require.NoError(t, os.MkdirAll(workDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "stale.txt"), []byte("stale"), 0o600))

	task := &coordinatorv1.Task{
		WorkspaceBundleDigest:  workspacebundle.Digest(data),
		WorkspaceBundleSize:    int64(len(data)),
		WorkspaceBundleDagPath: "workflow.yaml",
	}

	workspace, err := materializeTaskWorkspace(context.Background(), task, stubWorkspaceBundleClient{data: data}, workDir)

	require.Error(t, err)
	assert.Nil(t, workspace)
	assert.Contains(t, err.Error(), "extract workspace bundle")
	_, statErr := os.Stat(workDir)
	require.True(t, errors.Is(statErr, os.ErrNotExist), "workDir should be removed after extract failure")
}
