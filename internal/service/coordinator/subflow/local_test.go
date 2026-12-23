// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/collections"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filematerialization "github.com/dagucloud/dagu/v2/internal/persis/file/materialization"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator/subflow"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	dagutools "github.com/dagucloud/dagu/v2/internal/tools"
)

func TestLocalCancelRequestsStoredChildAttemptWhenInactive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	attempt := new(testutil.MockAttempt)
	attempt.On("Abort", ctx).Return(nil).Once()
	store := &localDAGRunStore{subAttempt: attempt}
	runner := subflow.NewLocal(runtime.Manager{}, nil, subflow.WithLocalDAGRunRepository(persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})))

	err := runner.Cancel(ctx, executor.SubWorkflowCancelRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: root,
		RunID:      "child-run",
	})

	require.NoError(t, err)
	require.Equal(t, root, store.findRoot)
	require.Equal(t, "child-run", store.findRunID)
	attempt.AssertExpectations(t)
}

func TestLocalCancelIgnoresMissingStoredChildAttemptWhenInactive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	store := &localDAGRunStore{}
	runner := subflow.NewLocal(runtime.Manager{}, nil, subflow.WithLocalDAGRunRepository(persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})))

	err := runner.Cancel(ctx, executor.SubWorkflowCancelRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: root,
		RunID:      "child-run",
	})

	require.NoError(t, err)
	require.Equal(t, root, store.findRoot)
	require.Equal(t, "child-run", store.findRunID)
}

func TestLocalCancelReturnsStoredChildAttemptLookupError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	findErr := errors.New("store unavailable")
	store := &localDAGRunStore{findErr: findErr}
	runner := subflow.NewLocal(runtime.Manager{}, nil, subflow.WithLocalDAGRunRepository(persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})))

	err := runner.Cancel(ctx, executor.SubWorkflowCancelRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: root,
		RunID:      "child-run",
	})

	require.ErrorIs(t, err, findErr)
	require.ErrorContains(t, err, "failed to find child workflow attempt")
	require.Equal(t, root, store.findRoot)
	require.Equal(t, "child-run", store.findRunID)
}

func TestLocalRetryRejectsMissingRunStateStore(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	runner := subflow.NewLocal(runtime.Manager{}, nil)

	result, err := runner.Retry(ctx, executor.SubWorkflowRetryRequest{
		SubWorkflowRequest: executor.SubWorkflowRequest{
			DAG:        &ir.DAG{Name: "child"},
			RootDAGRun: root,
			RunID:      "child-run",
		},
		StepName: "step-1",
	})

	require.Nil(t, result)
	require.ErrorContains(t, err, "child workflow run-state store is not configured")
}

func TestLocalEnqueueRecognizesExistingRunWithoutStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, "name: child\nsteps:\n  - name: ok\n    run: echo ok\n")
	runID := uuid.Must(uuid.NewV7()).String()
	_, err := th.DAGRunRepository.CreateAttempt(
		th.Context,
		child.DAG,
		time.Now(),
		runID,
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	runner := subflow.NewLocal(
		th.DAGRunMgr,
		th.DAGRepository,
		subflow.WithLocalDAGRunRepository(th.DAGRunRepository),
		subflow.WithLocalQueueStore(th.QueueStore),
	)
	result, err := runner.Enqueue(th.Context, executor.EnqueueRequest{
		DAG:   child.DAG,
		RunID: runID,
	})

	require.NoError(t, err)
	require.True(t, result.AlreadyExists)
	require.Equal(t, ir.Queued, result.Status)
}

// Enqueue records the run it admits in the stores and directories that its
// option picks for the DAG, and refuses the run when the option does.
func TestLocalEnqueueUsesStoresForDAG(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, "name: child\nsteps:\n  - name: ok\n    run: echo ok\n")
	refused := errors.New("refused")
	logDir := t.TempDir()
	var picked string
	runner := subflow.NewLocal(
		th.DAGRunMgr,
		th.DAGRepository,
		subflow.WithLocalDAGRunDirs(t.TempDir(), t.TempDir()),
		subflow.WithLocalEnqueueStoresFor(func(_ context.Context, path string) (subflow.EnqueueStores, error) {
			if picked != "" {
				return subflow.EnqueueStores{}, refused
			}
			picked = path
			return subflow.EnqueueStores{
				DAGRunRepository: th.DAGRunRepository,
				QueueStore:       th.QueueStore,
				LogDir:           logDir,
				ArtifactDir:      t.TempDir(),
			}, nil
		}),
	)
	enqueue := func(runID string) error {
		_, err := runner.Enqueue(th.Context, executor.EnqueueRequest{
			DAG:      child.DAG,
			RunID:    runID,
			Location: child.Location,
		})
		return err
	}

	runID := uuid.Must(uuid.NewV7()).String()
	require.NoError(t, enqueue(runID))
	require.Equal(t, child.Location, picked)
	items, err := th.QueueStore.List(th.Context, child.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)
	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(child.Name, runID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(status.Log, logDir), "log %s is not under %s", status.Log, logDir)

	require.ErrorIs(t, enqueue(uuid.Must(uuid.NewV7()).String()), refused)
}

// A child agent keeps its DAG state in the store that its option picks for
// the child DAG.
func TestLocalRunUsesStateStoreForDAG(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, "name: state-child\nsteps:\n  - name: set\n    action: state.set\n    with:\n      key: owner\n      value: child\n")
	picked := store.NewDAGStateStore(persisfile.NewCollection(t.TempDir()))
	root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
	parentCtx := runctx.NewContext(th.Context, &ir.DAG{Name: root.Name}, root.ID,
		filepath.Join(t.TempDir(), "parent.log"), runctx.WithStateStore(th.StateStore))
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository,
		subflow.WithLocalStateStoreFor(func(_ context.Context, path string) (dagrun.StateStore, error) {
			require.Equal(t, child.Location, path)
			return picked, nil
		}),
	)

	result, err := runner.Run(parentCtx, executor.SubWorkflowRequest{
		DAG:          child.DAG,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        uuid.Must(uuid.NewV7()).String(),
	})
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, result.Status)

	ref := dagrun.StateRef{Scope: dagrun.StateScopeDAG, Store: child.Name, Key: "owner"}
	_, err = picked.Get(th.Context, ref)
	require.NoError(t, err)
	_, err = th.StateStore.Get(th.Context, ref)
	require.ErrorIs(t, err, dagrun.ErrStateNotFound)
}

func TestLocalRunRejectsBuildWorkflowOnRemoteWorker(t *testing.T) {
	t.Parallel()

	runner := subflow.NewLocal(
		runtime.Manager{},
		nil,
		subflow.WithLocalWorkerID("worker-1"),
	)
	result, err := runner.Run(context.Background(), executor.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", Type: ir.TypeBuild},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-run",
	})

	require.Nil(t, result)
	require.ErrorIs(t, err, dispatch.ErrBuildRequiresLocal)
}

func TestLocalRetryReadsStoredChildAttemptStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	readErr := errors.New("read status failed")
	attempt := new(testutil.MockAttempt)
	attempt.On("ReadStatus", ctx).Return(nil, readErr).Once()
	store := &localDAGRunStore{subAttempt: attempt}
	runner := subflow.NewLocal(runtime.Manager{}, nil, subflow.WithLocalDAGRunRepository(persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})))

	result, err := runner.Retry(ctx, executor.SubWorkflowRetryRequest{
		SubWorkflowRequest: executor.SubWorkflowRequest{
			DAG:        &ir.DAG{Name: "child"},
			RootDAGRun: root,
			RunID:      "child-run",
		},
		StepName: "step-1",
	})

	require.Nil(t, result)
	require.ErrorIs(t, err, readErr)
	require.ErrorContains(t, err, "failed to read child workflow status")
	require.Equal(t, root, store.findRoot)
	require.Equal(t, "child-run", store.findRunID)
	attempt.AssertExpectations(t)
}

func TestLocalRunWithoutStatusStoreStartsFresh(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, `name: local-no-store-child
steps:
  - name: work
    run: echo ok
`)
	root := ir.NewDAGRunRef("root", uuid.Must(uuid.NewV7()).String())
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository)

	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:          child.DAG,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        uuid.Must(uuid.NewV7()).String(),
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
}

// A child whose status another host records continues from that status, with
// an artifact directory on this host.
func TestLocalRunContinuesRecordedChild(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, `name: recorded-child
artifacts:
  enabled: true
steps:
  - name: done
    run: exit 1
  - name: failed
    depends: done
    run: echo ok
`)
	root := ir.NewDAGRunRef("root", uuid.Must(uuid.NewV7()).String())
	runID := uuid.Must(uuid.NewV7()).String()
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository, subflow.WithLocalChildStatus(
		func(_ context.Context, gotRoot ir.DAGRunRef, name, gotRunID string) (*ir.DAGRunStatus, error) {
			require.Equal(t, root, gotRoot)
			require.Equal(t, runID, gotRunID)
			return &ir.DAGRunStatus{
				Name: name, DAGRunID: runID, Root: root, Parent: root, Status: ir.Failed,
				ArchiveDir: filepath.Join(th.Config.Paths.ArtifactDir, "of-another-host"),
				Nodes: []*ir.Node{
					{Step: child.Steps[0], Status: ir.NodeSucceeded},
					{Step: child.Steps[1], Status: ir.NodeFailed},
				},
			}, nil
		}))

	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG: child.DAG, RootDAGRun: root, ParentDAGRun: root, RunID: runID,
	})

	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, result.Status, "the step that succeeded does not run again")
	require.NoDirExists(t, filepath.Join(th.Config.Paths.ArtifactDir, "of-another-host"))
}

func TestLocalRunPreservesDAGBaseConfigWithWorkspace(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithStatusPersistence())
	rootDir := t.TempDir()
	outputFile := filepath.Join(t.TempDir(), "base-value.txt")
	definition := []byte(`name: workspace-base-config
steps:
  - id: write
    action: file.write
    with:
      path: "` + filepath.ToSlash(outputFile) + `"
      content: ${env.BASE_VALUE}
`)
	baseConfig := []byte("env:\n  BASE_VALUE: base\n")
	dag, err := spec.LoadYAMLAt(
		th.Context,
		definition,
		filepath.Join(rootDir, "dag.yaml"),
		spec.WithBaseConfigContent(baseConfig),
	)
	require.NoError(t, err)
	desc, archive, err := workspacebundle.PackDirectory(rootDir, workspacebundle.PackOptions{
		DAGPath: "dag.yaml",
		DAGData: definition,
	})
	require.NoError(t, err)

	root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
	childRunID := uuid.Must(uuid.NewV7()).String()
	parentWorkspace := "ops"
	parent := &ir.DAG{Name: root.Name, BaseConfigWorkspace: &parentWorkspace}
	rootAttempt, err := th.DAGRunRepository.CreateAttempt(th.Context, parent, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(th.Context))
	require.NoError(t, rootAttempt.Close(th.Context))
	dag.BaseConfigWorkspace = nil
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository, subflow.WithLocalDAGRunRepository(th.DAGRunRepository))
	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:          dag,
		ParentDAG:    parent,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        childRunID,
		Workspace: &executor.SubWorkflowWorkspace{
			Descriptor: *desc,
			Archive:    archive,
		},
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
	content, err := os.ReadFile(outputFile)
	require.NoError(t, err)
	require.Equal(t, "base", string(content))
	attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, root, childRunID)
	require.NoError(t, err)
	snapshot, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)
	require.Equal(t, &parentWorkspace, snapshot.BaseConfigWorkspace)
}

func TestLocalRunPreservesBuildPathBaseFromCopiedDefinition(t *testing.T) {
	t.Parallel()

	if goruntime.GOOS == "windows" {
		t.Skip("uses a POSIX command")
	}

	th := test.Setup(t)
	authoredDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(authoredDir, "source.txt"), []byte("source"), 0o600))
	authoredPath := filepath.Join(authoredDir, "child.yaml")
	require.NoError(t, os.WriteFile(authoredPath, []byte(`
name: build-child
type: build
steps:
  - id: build
    inputs:
      - name: source
        path: source.txt
    outputs:
      - name: artifact
        path: artifact.txt
    run: cp "${inputs.source}" "${outputs.artifact}"
`), 0o600))

	child, err := spec.Load(th.Context, authoredPath)
	require.NoError(t, err)
	copyDir := t.TempDir()
	child.Location = filepath.Join(copyDir, "child.yaml")
	require.NoError(t, os.WriteFile(child.Location, child.YamlData, 0o600))

	root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
	ctx := runctx.NewContext(
		th.Context,
		&ir.DAG{Name: root.Name},
		root.ID,
		filepath.Join(t.TempDir(), "parent.log"),
		runctx.WithMaterializationStore(filematerialization.New(filepath.Join(t.TempDir(), "materializations"))),
	)
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository)
	result, err := runner.Run(ctx, executor.SubWorkflowRequest{
		DAG:          child,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        uuid.Must(uuid.NewV7()).String(),
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
	content, err := os.ReadFile(filepath.Join(authoredDir, "artifact.txt"))
	require.NoError(t, err)
	require.Equal(t, "source", string(content))
}

// A child DAG that a step runs in the same process keeps the skills of the
// DAG it was resolved to: its load reads no skills directory.
func TestLocalRunKeepsTheSkillsOfTheChild(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithStatusPersistence())
	dagsDir := t.TempDir()
	folder := filepath.Join(dagsDir, spec.SkillsDirName, "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: tone\ndescription: Voice\n---\nBe kind.\n"), 0o600))
	childPath := filepath.Join(dagsDir, "child.yaml")
	// The precondition skips the chat step, so the run calls no model.
	require.NoError(t, os.WriteFile(childPath, []byte(`name: skill-child
steps:
  - id: ask
    action: chat.completion
    preconditions:
      - condition: "1"
        expected: "2"
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`), 0o600))
	child, err := spec.Load(th.Context, childPath, spec.WithDAGsDir(dagsDir))
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(dagsDir, spec.SkillsDirName)))

	root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
	parent := &ir.DAG{Name: root.Name}
	rootAttempt, err := th.DAGRunRepository.CreateAttempt(th.Context, parent, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(th.Context))
	require.NoError(t, rootAttempt.Close(th.Context))
	childRunID := uuid.Must(uuid.NewV7()).String()
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository, subflow.WithLocalDAGRunRepository(th.DAGRunRepository))
	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:          child,
		ParentDAG:    parent,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        childRunID,
	})
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, result.Status)

	attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, root, childRunID)
	require.NoError(t, err)
	stored, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)
	require.Equal(t, child.Steps[0].LLM.Skills, stored.Steps[0].LLM.Skills)
}

func TestLocalRunChildParamsOverrideInheritedParentEnv(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	child := th.DAG(t, `name: precedence-child
params:
  - ENV: ""
steps:
  - name: report
    run: echo "ENV=${ENV} SHARED=${SHARED}"
    output: RESULT
`)
	root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
	// The parent run holds ENV as a param and SHARED as a DAG env value. Both
	// reach the in-process child through implicit env inheritance, but the
	// params the calling step passed are the child's own contract and win.
	parentCtx := runctx.NewContext(
		th.Context,
		&ir.DAG{Name: root.Name, Env: []string{"SHARED=from-parent-env", "ENV=from-parent-env"}},
		root.ID,
		filepath.Join(t.TempDir(), "parent.log"),
		runctx.WithParams([]string{"ENV=production"}),
	)
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository)

	result, err := runner.Run(parentCtx, executor.SubWorkflowRequest{
		DAG:          child.DAG,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        uuid.Must(uuid.NewV7()).String(),
		Params:       "ENV=staging",
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
	require.Equal(t, "ENV=staging SHARED=from-parent-env", result.Outputs["RESULT"])
}

func TestLocalRunPreparesDeclaredTools(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	binDir := t.TempDir()
	toolPath := filepath.Join(binDir, "child-tool")
	toolScript := "#!/bin/sh\nexit 0\n"
	if goruntime.GOOS == "windows" {
		toolPath += ".cmd"
		toolScript = "@echo off\r\nexit /b 0\r\n"
	}
	require.NoError(t, os.WriteFile(toolPath, []byte(toolScript), 0o755))

	installer := &staticInstaller{
		manifest: &dagutools.Manifest{
			RootDir:      binDir,
			EnvDir:       binDir,
			BinDir:       binDir,
			ManifestFile: filepath.Join(binDir, "manifest.json"),
		},
	}
	child := th.DAG(t, `name: local-tools-child
tools:
  - test/child-tool@v1.0.0
steps:
  - name: use-tool
    run: |
      child-tool
`)
	root := ir.NewDAGRunRef("root", uuid.Must(uuid.NewV7()).String())
	runner := subflow.NewLocal(
		th.DAGRunMgr,
		th.DAGRepository,
		subflow.WithLocalToolInstaller(installer),
	)

	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:          child.DAG,
		RootDAGRun:   root,
		ParentDAGRun: root,
		RunID:        uuid.Must(uuid.NewV7()).String(),
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
}

func TestLocalRunReusesSucceededChildForExternalStepRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	rootDAG := th.DAG(t, `name: retry-parent
steps:
  - name: child
    run: echo child
`)
	childDAG := th.DAG(t, `name: retry-child
steps:
  - name: work
    run: echo ok
`)

	const (
		rootRunID  = "root-run"
		childRunID = "child-run"
	)
	var outputVars collections.SyncMap
	outputVars.Store("RESULT", "RESULT=ok")
	childStatus := localRunStatus(childDAG.DAG, childRunID, ir.Succeeded, ir.NodeSucceeded)
	childStatus.Nodes[0].OutputVariables = &outputVars
	originalAttempt := createStoredRunningChildAttempt(
		t,
		th,
		rootDAG.DAG,
		childDAG.DAG,
		rootRunID,
		childRunID,
		childStatus,
	)

	rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)
	runner := subflow.NewLocal(
		th.DAGRunMgr,
		th.DAGRepository,
		subflow.WithLocalDAGRunRepository(th.DAGRunRepository),
	)
	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:               childDAG.DAG,
		RootDAGRun:        rootRef,
		ParentDAGRun:      rootRef,
		RunID:             childRunID,
		ExternalStepRetry: true,
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)
	require.Equal(t, "ok", result.Outputs["RESULT"])

	latestAttempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, rootRef, childRunID)
	require.NoError(t, err)
	require.Equal(t, originalAttempt.ID(), latestAttempt.ID())
}

// With ConfirmRecord, the result of a fresh child run names the attempt whose
// status the run lookup reads back, also for a failed run and for a run that
// a cancel of the parent ended after it wrote its status, and names none for
// a child that failed before it wrote a status, such as one with a missing
// file in dependencies. Without ConfirmRecord, the runner reads nothing back
// and names no attempt.
func TestLocalRunNamesTheRecordedAttempt(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	// The child runs are recorded below the attempt of their root run.
	rootDAG := th.DAG(t, "name: recorded-root\nsteps:\n  - name: tool\n    run: echo\n")
	root := ir.NewDAGRunRef(rootDAG.Name, uuid.Must(uuid.NewV7()).String())
	rootAttempt, err := th.DAGRunRepository.CreateAttempt(th.Context, rootDAG.DAG, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(th.Context))
	require.NoError(t, rootAttempt.Write(th.Context, localRunStatus(rootDAG.DAG, root.ID, ir.Running, ir.NodeRunning)))
	require.NoError(t, rootAttempt.Close(th.Context))
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository, subflow.WithLocalDAGRunRepository(th.DAGRunRepository))
	runIn := func(ctx context.Context, yaml string, confirm bool) (string, *ir.RunStatus, error) {
		child := th.DAG(t, yaml)
		runID := uuid.Must(uuid.NewV7()).String()
		result, err := runner.Run(ctx, executor.SubWorkflowRequest{
			DAG: child.DAG, RootDAGRun: root, ParentDAGRun: root, RunID: runID, ConfirmRecord: confirm,
		})
		return runID, result, err
	}
	run := func(yaml string) (string, *ir.RunStatus, error) { return runIn(th.Context, yaml, true) }

	for name, yaml := range map[string]string{
		"succeeded": "name: recorded-ok\nsteps:\n  - name: work\n    run: echo ok\n",
		"failed":    "name: recorded-failed\nsteps:\n  - name: work\n    run: exit 3\n",
	} {
		runID, result, _ := run(yaml)
		require.NotNil(t, result, name)
		persisted, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
		require.NoError(t, err, name)
		require.NotEmpty(t, result.AttemptID, name)
		require.Equal(t, persisted.AttemptID, result.AttemptID, name)
	}

	runID, result, err := run(fmt.Sprintf("name: recorded-missing\nworking_dir: %q\nsteps:\n  - name: work\n    run: echo ok\n    dependencies: missing.txt\n", t.TempDir()))
	require.Error(t, err)
	_, readErr := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
	require.Error(t, readErr, "the child wrote no status")
	if result != nil {
		require.Empty(t, result.AttemptID)
	}

	// The parent cancels once the child runs its step, so the child has
	// written its status.
	marker := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(th.Context)
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(marker); err == nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	commands := intgharness.PortableCommands()
	runID, result, _ = runIn(ctx, fmt.Sprintf("name: recorded-cancelled\nsteps:\n  - name: work\n    run: |\n      %s\n      %s\n",
		commands.WriteFile(marker, "started"), commands.Sleep(time.Minute)), true)
	require.NotNil(t, result)
	persisted, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
	require.NoError(t, err)
	require.Equal(t, ir.Aborted, persisted.Status, "the cancel of the parent ended the child")
	require.Equal(t, persisted.AttemptID, result.AttemptID, "a cancel of the parent does not drop the record")

	runID, result, err = runIn(th.Context, "name: recorded-default\nsteps:\n  - name: work\n    run: echo ok\n", false)
	require.NoError(t, err)
	_, err = th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
	require.NoError(t, err, "the child wrote its status")
	require.Empty(t, result.AttemptID, "without ConfirmRecord the runner reads nothing back")
}

func TestLocalRunRepairsStaleChildBeforeRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	rootDAG := th.DAG(t, `name: stale-parent
steps:
  - name: child
    run: echo child
`)
	childDAG := th.DAG(t, `name: stale-child
steps:
  - name: work
    run: echo ok
`)

	rootRunID := "root-run"
	childRunID := "child-run"
	staleAt := time.Now().Add(-3 * time.Second)
	childStatus := localRunStatus(childDAG.DAG, childRunID, ir.Running, ir.NodeRunning)
	childStatus.WorkerID = "local"
	childStatus.StartedAt = stringutil.FormatTime(staleAt)
	childStatus.CreatedAt = staleAt.UnixMilli()
	createStoredRunningChildAttempt(t, th, rootDAG.DAG, childDAG.DAG, rootRunID, childRunID, childStatus)

	rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)
	runner := subflow.NewLocal(th.DAGRunMgr, th.DAGRepository, subflow.WithLocalDAGRunRepository(th.DAGRunRepository))

	result, err := runner.Run(th.Context, executor.SubWorkflowRequest{
		DAG:          childDAG.DAG,
		RootDAGRun:   rootRef,
		ParentDAGRun: rootRef,
		RunID:        childRunID,
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ir.Succeeded, result.Status)

	persisted, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, rootRef, childRunID)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, persisted.Status)
}

func localRunStatus(dag *ir.DAG, dagRunID string, dagStatus ir.Status, nodeStatus ir.NodeStatus) ir.DAGRunStatus {
	status := ir.InitialStatus(dag)
	status.DAGRunID = dagRunID
	status.Status = dagStatus
	status.StartedAt = stringutil.FormatTime(time.Now())
	status.CreatedAt = time.Now().UnixMilli()
	for _, node := range status.Nodes {
		node.Status = nodeStatus
	}
	return status
}

func createStoredRunningChildAttempt(
	t *testing.T,
	th test.Helper,
	rootDAG *ir.DAG,
	childDAG *ir.DAG,
	rootRunID string,
	childRunID string,
	status ir.DAGRunStatus,
) dagrun.Attempt {
	t.Helper()

	ctx := th.Context
	rootRef := ir.NewDAGRunRef(rootDAG.Name, rootRunID)

	rootAttempt, err := th.DAGRunRepository.CreateAttempt(ctx, rootDAG, time.Now(), rootRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(ctx))
	rootStatus := localRunStatus(rootDAG, rootRunID, ir.Running, ir.NodeRunning)
	rootStatus.AttemptID = rootAttempt.ID()
	rootStatus.AttemptKey = ir.GenerateAttemptKey(rootDAG.Name, rootRunID, rootDAG.Name, rootRunID, rootStatus.AttemptID)
	require.NoError(t, rootAttempt.Write(ctx, rootStatus))
	require.NoError(t, rootAttempt.Close(ctx))

	childAttempt, err := th.DAGRunRepository.CreateAttempt(ctx, childDAG, time.Now(), childRunID, persis.DAGRunCreateAttemptOptions{
		RootDAGRun: rootRef,
	})
	require.NoError(t, err)
	require.NoError(t, childAttempt.Open(ctx))
	status.AttemptID = childAttempt.ID()
	status.AttemptKey = ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, childDAG.Name, childRunID, status.AttemptID)
	status.Root = rootRef
	status.Parent = rootRef
	status.DAGRunID = childRunID
	require.NoError(t, childAttempt.Write(ctx, status))
	require.NoError(t, childAttempt.Close(ctx))
	return childAttempt
}

type localDAGRunStore struct {
	testutil.DAGRunStoreStub
	subAttempt dagrun.Attempt
	findErr    error
	findRoot   ir.DAGRunRef
	findRunID  string
}

type staticInstaller struct {
	manifest *dagutools.Manifest
}

func (i *staticInstaller) Install(
	_ context.Context,
	_ *ir.ToolConfig,
	_ dagutools.InstallOptions,
) (*dagutools.Manifest, error) {
	return i.manifest, nil
}

func (s *localDAGRunStore) FindSubAttempt(_ context.Context, root ir.DAGRunRef, childRunID string) (dagrun.Attempt, error) {
	s.findRoot = root
	s.findRunID = childRunID
	if s.findErr != nil {
		return nil, s.findErr
	}
	if s.subAttempt == nil {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return s.subAttempt, nil
}

// A child that is read again from its file is named by its entry in the DAG
// directory for the text it was resolved to, and for another text only while
// the entry leads to the file.
func TestLoadInProcessDAGIdentityFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source, entry := filepath.Join(dir, "job.yaml"), filepath.Join(dir, "gone.yaml")
	load := func(text string) string {
		require.NoError(t, os.WriteFile(source, []byte(text), 0o600))
		dag, err := subflow.LoadInProcessDAG(context.Background(), executor.SubWorkflowRequest{
			DAG: &ir.DAG{
				Name: "job", Location: source, SourceFile: source, IdentityFile: entry,
				YamlData: []byte("steps:\n  - run: echo hi\n"), BaseConfigData: []byte("{}\n"),
			},
			RunID:      "child-1",
			RootDAGRun: ir.NewDAGRunRef("parent", "run-1"),
		})
		require.NoError(t, err)
		return dag.IdentityFile
	}
	require.Equal(t, entry, load("steps:\n  - run: echo hi\n"))
	require.Empty(t, load("steps:\n  - run: echo edited\n"))
}

// An in-memory child definition with the file it was written at loads with the
// defaults of that file, its working directory and its location, without a
// read of the file, which does not exist here.
func TestLoadInProcessDAGAtSourceFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := filepath.Join(dir, "tool.yaml")
	dag, err := subflow.LoadInProcessDAG(context.Background(), executor.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name: "tool", YamlData: []byte("steps:\n  - run: echo hi\n"),
			SourceFile: source, BaseConfigData: []byte("{}\n"),
		},
		RunID:      "child-1",
		RootDAGRun: ir.NewDAGRunRef("parent", "run-1"),
	})
	require.NoError(t, err)
	require.Equal(t, dir, dag.WorkingDir)
	require.Equal(t, source, dag.Location)
}
