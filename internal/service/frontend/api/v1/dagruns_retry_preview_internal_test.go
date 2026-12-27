// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestPreviewStepRetrySavedChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root", "root-run")
	child := &ir.DAG{Name: "child", YamlData: []byte("name: child"), Steps: []ir.Step{{Name: "work"}}}
	call := ir.Step{Name: "invoke", SubDAG: &ir.SubDAG{Name: "${params.child}"}}
	parent := &ir.DAG{
		Name: root.Name, Steps: []ir.Step{call}, ParamDefs: []ir.ParamDef{{Name: "child"}},
		LocalDAGs: map[string]*ir.DAG{child.Name: child},
	}
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	store := func(dag *ir.DAG, status ir.DAGRunStatus) dagrun.Attempt {
		t.Helper()
		attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), status.DAGRunID, persis.DAGRunCreateAttemptOptions{RootDAGRun: status.Parent})
		require.NoError(t, err)
		status.Name, status.Root, status.AttemptID, status.Status = dag.Name, root, attempt.ID(), ir.Failed
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	target := "child-run"
	rootAttempt := store(parent, ir.DAGRunStatus{
		DAGRunID: root.ID, ParamsList: []string{"child=child"},
		Nodes: []*ir.Node{{Step: call, Status: ir.NodeFailed, SubRuns: []ir.SubDAGRun{{DAGRunID: target, DAGName: child.Name}}}},
	})
	childAttempt := store(child, ir.DAGRunStatus{DAGRunID: target, Parent: root, Nodes: ir.NewNodesFromSteps(child.Steps)})
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	a := &API{config: cfg, dagRunRepository: repo, dagRunMgr: runtime.NewManager(repo, nil, cfg)}
	request := openapiv1.RetryDAGRunRequestObject{
		Name: root.Name, DagRunId: root.ID,
		Body: &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: root.ID, SubDAGRunId: &target, StepName: &child.Steps[0].Name},
	}
	plan, err := a.PreviewStepRetry(ctx, request)
	require.NoError(t, err)
	require.Equal(t, []string{"work"}, plan[1].RerunSteps)

	for _, params := range [][]string{{"child=other"}, nil} {
		rewriteStatus(t, rootAttempt, func(status *ir.DAGRunStatus) { status.ParamsList = params })
		_, err = a.PreviewStepRetry(ctx, request)
		var conflict *Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, openapiv1.ErrorCodeConflict, conflict.Code)
	}
	rewriteStatus(t, rootAttempt, func(status *ir.DAGRunStatus) { status.ParamsList = []string{"child=child"} })
	dir := childAttempt.(interface{ Dir() string }).Dir()
	require.NoError(t, os.Remove(filepath.Join(dir, "dag.json")))
	_, err = a.PreviewStepRetry(ctx, request)
	var missing *Error
	require.ErrorAs(t, err, &missing)
	require.Equal(t, http.StatusConflict, missing.HTTPStatus)
	require.Equal(t, openapiv1.ErrorCodeConflict, missing.Code)
	source, err := rootAttempt.ReadStatus(ctx)
	require.NoError(t, err)
	path, runs, err := a.resolveStepRetry(ctx, root, parent, source, "work", target, false)
	require.NoError(t, err)
	require.Equal(t, "invoke", path.RootStep())
	require.Equal(t, "work", runs[1].node.Step.Name)
	_, _, err = a.resolveStepRetry(ctx, root, parent, source, "absent", target, false)
	require.ErrorAs(t, err, &missing)
	require.Equal(t, openapiv1.ErrorCodeNotFound, missing.Code)

	target = "no-such-child"
	_, err = a.PreviewStepRetry(ctx, request)
	require.ErrorAs(t, err, &missing)
	require.Equal(t, openapiv1.ErrorCodeNotFound, missing.Code)
}

func TestPreviewStepRetryChildFilename(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	for _, name := range []string{"child.yaml", "child.yml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("steps:\n  - name: work\n    run: echo ok\n"), 0o600))
	}
	a := &API{config: &config.Config{}, dagRepository: testutil.NewFileDAGRepository(dir)}
	// The record of a run that was queued has no Location.
	parent := &ir.DAG{SourceFile: filepath.Join(dir, "root.yaml"), LocalDAGs: map[string]*ir.DAG{
		"child": {Name: "child", YamlData: []byte("name: child")},
	}}
	for _, name := range []string{"child.yaml", "child.yml"} {
		saved, err := a.dagRepository.GetDetails(ctx, name, retryPreviewLoadOptions)
		require.NoError(t, err)
		require.Equal(t, "child", saved.Name)
		require.NoError(t, a.verifyRetryChildDefinition(ctx, parent, name, saved, parent.ChildDirs(), false))

		other := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(other, name), saved.YamlData, 0o600))
		require.ErrorContains(t, a.verifyRetryChildDefinition(ctx, parent, name, saved, []string{other}, false), "another possible child")
		saved.Name = "different"
		require.ErrorContains(t, a.verifyRetryChildDefinition(ctx, parent, name, saved, parent.ChildDirs(), false), "resolved child name differs")
	}
}

// A retry preview refuses a DAG disabled since the run, as the retry does. The
// definition of the file the run came from decides, though it names its DAG
// otherwise.
func TestPreviewStepRetryDisabledDAG(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy.yaml"), []byte("name: release\ndisabled: true\nsteps:\n  - run: echo ok\n"), 0o600))
	a := &API{config: &config.Config{}}

	snapshot := &ir.DAG{Name: "release", SourceFile: filepath.Join(dir, "deploy.yaml")}
	err := a.checkNewRunPreview(t.Context(), snapshot, "run-1")
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
	require.ErrorContains(t, err, "disabled")
}

// A retry or another new run that follows a run reads the file that run came
// from. A run of a local DAG reads its own document, so a disabled file of its
// name refuses nothing.
func TestCheckNewRunFollowsTheRunsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	const steps = "steps:\n  - run: echo ok\n"
	deploy := write("deploy.yaml", "name: release\ndisabled: true\n"+steps)
	parent := write("parent.yaml", steps+"---\nname: cleanup\n"+steps)
	write("cleanup.yaml", "disabled: true\n"+steps)
	a := &API{config: &config.Config{}, dagRepository: testutil.NewFileDAGRepository(dir)}

	release := &ir.DAG{Name: "release", SourceFile: deploy}
	var apiErr *Error
	require.ErrorAs(t, a.checkNewRunAfter(t.Context(), release, release, "run-1"), &apiErr)
	require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)

	cleanup := &ir.DAG{Name: "cleanup", SourceFile: parent}
	require.NoError(t, a.checkNewRunAfter(t.Context(), cleanup, cleanup, "run-2"))
	require.NoError(t, a.checkNewRunPreview(t.Context(), cleanup, "run-2"))
}

func TestPreviewStepRetryParallel(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	child := &ir.DAG{Name: "child-first", YamlData: []byte("name: child-first"), Steps: []ir.Step{{Name: "work"}}}
	step := ir.Step{
		Name: "fanout", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		Parallel: &ir.ParallelConfig{Variable: "${env.SHARDS}"},
		SubDAG:   &ir.SubDAG{Name: "${env.PREFIX}-${ITEM}", Params: "shard=${ITEM}"},
		Env:      []string{"PREFIX=${params.prefix}"},
	}
	dag := &ir.DAG{Name: "root", Steps: []ir.Step{step}, LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	root := &ir.DAGRunStatus{DAGRunID: "root-run", ParamsList: []string{"prefix=child"}, Nodes: ir.NewNodesFromSteps(dag.Steps)}
	env := runtime.WithEnv(ctx, runtime.Env{Context: runtime.Context{DAGRunID: root.DAGRunID}, Step: step})
	id := func(item string) string {
		return runtime.GenerateSubDAGRunIDForTarget(env, "child-"+item, "shard="+item, false)
	}
	for _, item := range []string{"first", "second", "third"} {
		root.Nodes[0].SubRuns = append(root.Nodes[0].SubRuns, ir.SubDAGRun{DAGRunID: id(item), DAGName: "child-" + item})
	}
	target := &ir.DAGRunStatus{DAGRunID: id("first"), Nodes: ir.NewNodesFromSteps(child.Steps)}
	runs := []stepRetryRun{
		{dag: dag, status: root, node: root.Nodes[0], step: &dag.Steps[0]},
		{dag: child, status: target, node: target.Nodes[0], step: &child.Steps[0]},
	}
	path := dagrun.RetryPath{Step: "work", Hops: []dagrun.RetryHop{{Step: step.Name, RunID: target.DAGRunID}}}
	a := &API{config: &config.Config{}}
	for _, tc := range []struct {
		shards string
		want   []string
	}{
		{"first", []string{}},
		{"first,third,third", []string{id("third")}},
		{"third,first,second", []string{id("third"), id("second")}},
	} {
		a.config.Core.BaseEnv = config.NewBaseEnv([]string{"SHARDS=" + tc.shards})
		plan, err := a.previewStepRetry(ctx, runs, path, false, false)
		require.NoError(t, err, tc.shards)
		require.Equal(t, tc.want, plan[0].ReusedSubDAGRunIDs, tc.shards)
	}

	var conflict *Error
	a.config.Core.BaseEnv = config.NewBaseEnv([]string{"SHARDS=first,third,new"})
	_, err := a.previewStepRetry(ctx, runs, path, false, false)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, openapiv1.ErrorCodeConflict, conflict.Code)

	// A push-back replaced the child runs, so the list names other ones.
	a.config.Core.BaseEnv = config.NewBaseEnv([]string{"SHARDS=first"})
	root.Nodes[0].ReplacedSubRuns = &ir.ReplacedSubRuns{Iteration: 1}
	_, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.ErrorAs(t, err, &conflict)
	root.Nodes[0].ReplacedSubRuns = nil

	// A worker's env is not the server's; a captured DAG env is still available.
	_, err = a.previewStepRetry(ctx, runs, path, false, true)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, openapiv1.ErrorCodeConflict, conflict.Code)
	dag.PresolvedBuildEnv = map[string]string{"SHARDS": "first,second"}
	plan, err := a.previewStepRetry(ctx, runs, path, false, true)
	require.NoError(t, err)
	require.Equal(t, []string{id("second")}, plan[0].ReusedSubDAGRunIDs)
	dag.PresolvedBuildEnv = nil

	// A local invocation may get the current list from a dotenv file.
	dag.WorkingDir = t.TempDir()
	dag.Dotenv = []string{"shards.env"}
	require.NoError(t, os.WriteFile(filepath.Join(dag.WorkingDir, "shards.env"), []byte("SHARDS=first,third\n"), 0o600))
	plan, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.NoError(t, err)
	require.Equal(t, []string{id("third")}, plan[0].ReusedSubDAGRunIDs)
	dag.Dotenv = nil

	// Changing the item list must not silently redirect the retry to another run.
	a.config.Core.BaseEnv = config.NewBaseEnv([]string{"SHARDS=second"})
	_, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, openapiv1.ErrorCodeConflict, conflict.Code)

	// A resolved item name is not a substitute for matching the definition.
	dag.Steps[0].Parallel = &ir.ParallelConfig{Items: []ir.ParallelItem{{Value: "first"}, {Value: "second"}}}
	plan, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.NoError(t, err)
	require.Equal(t, []string{id("second")}, plan[0].ReusedSubDAGRunIDs)
	dag.LocalDAGs[child.Name] = &ir.DAG{Name: child.Name, YamlData: child.YamlData, BaseConfigData: []byte("shell: bash")}
	_, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.ErrorAs(t, err, &conflict)
	require.Contains(t, conflict.Message, "base configuration differs")
	dag.LocalDAGs[child.Name] = &ir.DAG{Name: child.Name, YamlData: []byte("name: child-first\nshell: sh")}
	_, err = a.previewStepRetry(ctx, runs, path, false, false)
	require.ErrorAs(t, err, &conflict)
	require.Contains(t, conflict.Message, "definition differs")
}
