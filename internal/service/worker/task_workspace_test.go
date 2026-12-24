// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/spec"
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

// Each attempt of a run gets a new folder that only the worker user can pass,
// so that two attempts at once, or a folder that another user made first,
// never share a workspace.
func TestRemoteWorkspaceRunDir(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{Target: "etl", DagRunId: "run-1"}
	first, err := remoteWorkspaceRunDir(task)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(first) })
	second, err := remoteWorkspaceRunDir(task)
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

// Only a relative schema path that a step can declare gets the hint. Other
// loads that fail keep their message.
func TestExplainMissingSchema(t *testing.T) {
	t.Setenv("SCHEMA_DIR", filepath.Join(t.TempDir(), "schemas"))

	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for name, tc := range map[string]struct {
		dagPath    string // dag.yaml by default
		action     string
		definition string
		want       string
	}{
		"NextToDAG":   {definition: "params: {schema: ./schemas/params.json}", want: `list "schemas/params.json" of the working directory`},
		"InlineChild": {definition: "steps: [{run: 'true'}]\n---\nname: child\nparams: {schema: ./params.json}", want: `list "params.json" of the working directory`},
		"DAGInFolder": {definition: "params: {schema: params.json}", dagPath: "dags/dag.yaml", want: `has no "dags/params.json", where params.schema "params.json" leads`},
		"AboveDAG":    {definition: "params: {schema: ../params.json}", dagPath: "dags/dag.yaml", want: `list "params.json" of the working directory`},
		"Outside":     {definition: "params: {schema: ../params.json}", want: `params.schema "../params.json" leads out of the workspace`},
		"Absolute":    {definition: "params: {schema: " + filepath.ToSlash(filepath.Join(t.TempDir(), "params.json")) + "}"},
		"Env":         {definition: "params: {schema: '${SCHEMA_DIR}/params.json'}"},
		"EnvUnset":    {definition: "params: {schema: './schemas/${NO_SUCH_REGION}.json'}"},
		"Home":        {definition: "params: {schema: ~/no-such-folder/params.json}"},
		"URL":         {definition: "params: {schema: " + server.URL + "/params.json}"},
		"Action":      {definition: "params: {schema: ./params.json}", action: "source:deploy@v1"},
		"OtherError":  {definition: "params: 5"},
	} {
		t.Run(name, func(t *testing.T) {
			desc := workspacebundle.Descriptor{DAGPath: cmp.Or(tc.dagPath, "dag.yaml"), OriginalRef: tc.action}
			_, err := spec.LoadYAMLAt(t.Context(), []byte(tc.definition), filepath.Join(t.TempDir(), filepath.FromSlash(desc.DAGPath)))
			require.Error(t, err)

			explained := explainMissingSchema(err, desc)
			if tc.want == "" {
				assert.Equal(t, err, explained)
				return
			}
			assert.ErrorIs(t, explained, err)
			assert.Contains(t, explained.Error(), tc.want)
			assert.Contains(t, explained.Error(), "dependencies of a step")
		})
	}
}
