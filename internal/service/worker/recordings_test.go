// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// runDirs are the directories that a run gives its steps.
type runDirs struct{ recordings, namespaceData string }

// runDirsExecutor keeps the directories that each run gives its steps, by
// the ID of the run.
type runDirsExecutor struct{ seen *sync.Map }

func (runDirsExecutor) SetStdout(io.Writer) {}

func (runDirsExecutor) SetStderr(io.Writer) {}

func (runDirsExecutor) Kill(os.Signal) error { return nil }

func (e runDirsExecutor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	e.seen.Store(env.DAGRunID, runDirs{env.RecordingsDir, env.NamespaceDataDir})
	return nil
}

// A worker keeps the recordings and the data of each namespace apart (Spec
// 102). It uses the server's directories for a namespace in the registry of
// its host, and a directory named by the ID for any other. The runs of a
// namespace's library DAGs have recordings of their own and the namespace's
// data directory. A name that is missing or cannot be written does not fail
// the run.
func TestHandleTaskRunDirs(t *testing.T) {
	t.Parallel()
	action := "test-recordings-dir-" + t.Name()
	var seen sync.Map
	runtimeexec.RegisterExecutor(action, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return runDirsExecutor{seen: &seen}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(action) })

	dataDir := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir(), DataDir: dataDir}}
	namespaces := namespaceregistry.New(dataDir)
	shared, err := namespaces.Create(t.Context(), namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
		WorkerID:          "test-worker",
		CoordinatorClient: newMockRemoteCoordinatorClient(),
		Config:            cfg,
		NamespaceRegistry: namespaces,
	})
	run := func(t *testing.T, id string, library bool, name string) runDirs {
		t.Helper()
		runID := fmt.Sprintf("run-%s-%t", id, library)
		var scope *coordinatorv1.NamespaceScope
		if id != "" {
			scope = &coordinatorv1.NamespaceScope{NamespaceId: id, Library: library}
		}
		require.NoError(t, handler.Handle(config.WithConfig(t.Context(), cfg), &coordinatorv1.Task{
			Operation:     coordinatorv1.Operation_OPERATION_START,
			Target:        "orders",
			Definition:    "steps:\n  - action: " + action + "\n",
			DagRunId:      runID,
			RootDagRunId:  runID,
			AttemptId:     "attempt-" + runID,
			Namespace:     scope,
			NamespaceName: name,
		}))
		dirs, ok := seen.Load(runID)
		require.True(t, ok, runID)
		return dirs.(runDirs)
	}
	server := func(name string, library bool) string {
		dir, err := cfg.RecordingsDir(name, library)
		require.NoError(t, err)
		return dir
	}
	weather := server("weather", false)
	ops := filepath.Join(dataDir, "@namespace-ops-id")

	assert.Equal(t, runDirs{dataDir, dataDir}, run(t, "", false, ""))
	assert.Equal(t, runDirs{weather, weather}, run(t, shared.ID, false, "weather"))
	assert.Equal(t, runDirs{server("weather", true), weather}, run(t, shared.ID, true, "weather"))
	assert.Equal(t, runDirs{ops, ops}, run(t, "ops-id", false, "ops"))
	assert.Equal(t, runDirs{filepath.Join(ops, "@library"), ops}, run(t, "ops-id", true, "ops"))
	assert.Equal(t, filepath.Join(dataDir, "@namespace-billing-id"), run(t, "billing-id", false, "billing").recordings)
	assert.Equal(t, filepath.Join(dataDir, "@namespace-older-id"), run(t, "older-id", false, "").recordings)

	remote, err := RemoteNamespaces(dataDir)
	require.NoError(t, err)
	assert.ElementsMatch(t, []RemoteNamespace{{ID: "ops-id", Name: "ops"}, {ID: "billing-id", Name: "billing"}}, remote)

	t.Run("NameNotKept", func(t *testing.T) {
		skipWithoutPermissions(t)
		dir := filepath.Join(dataDir, "@namespace-locked-id")
		require.NoError(t, os.Mkdir(dir, 0o500))
		assert.Equal(t, runDirs{dir, dir}, run(t, "locked-id", false, "locked"))
	})
}
