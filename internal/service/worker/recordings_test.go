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

// recordingsDirExecutor keeps the recordings directory that each run gives
// its steps, by the ID of the run.
type recordingsDirExecutor struct{ seen *sync.Map }

func (recordingsDirExecutor) SetStdout(io.Writer) {}

func (recordingsDirExecutor) SetStderr(io.Writer) {}

func (recordingsDirExecutor) Kill(os.Signal) error { return nil }

func (e recordingsDirExecutor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	e.seen.Store(env.DAGRunID, env.RecordingsDir)
	return nil
}

// A worker keeps the recordings of the runs of each namespace apart (Spec
// 102): the default namespace's in its data directory, those of a namespace
// that the registry of its host holds, as when it shares the server's data
// directory, where the server's runs keep them, and those of another by its
// ID, with the name that the coordinator gave beside them, by which commands
// on the host find it. Without a name, or where it cannot be kept, as in a
// read-only data directory, they stay apart by the ID and the run goes on.
func TestHandleTaskRecordingsDir(t *testing.T) {
	t.Parallel()
	action := "test-recordings-dir-" + t.Name()
	var seen sync.Map
	runtimeexec.RegisterExecutor(action, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return recordingsDirExecutor{seen: &seen}, nil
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
	recordings := func(t *testing.T, id string, library bool, name string) string {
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
		dir, ok := seen.Load(runID)
		require.True(t, ok, runID)
		return dir.(string)
	}
	server := func(name string, library bool) string {
		dir, err := cfg.RecordingsDir(name, library)
		require.NoError(t, err)
		return dir
	}

	assert.Equal(t, dataDir, recordings(t, "", false, ""))
	assert.Equal(t, server("weather", false), recordings(t, shared.ID, false, "weather"))
	assert.Equal(t, server("weather", true), recordings(t, shared.ID, true, "weather"))
	assert.Equal(t, filepath.Join(dataDir, "@namespace-ops-id"), recordings(t, "ops-id", false, "ops"))
	assert.Equal(t, filepath.Join(dataDir, "@namespace-ops-id", "@library"), recordings(t, "ops-id", true, "ops"))
	assert.Equal(t, filepath.Join(dataDir, "@namespace-billing-id"), recordings(t, "billing-id", false, "billing"))
	assert.Equal(t, filepath.Join(dataDir, "@namespace-older-id"), recordings(t, "older-id", false, ""))

	remote, err := RemoteNamespaces(dataDir)
	require.NoError(t, err)
	assert.ElementsMatch(t, []RemoteNamespace{{ID: "ops-id", Name: "ops"}, {ID: "billing-id", Name: "billing"}}, remote)

	t.Run("NameNotKept", func(t *testing.T) {
		skipWithoutPermissions(t)
		dir := filepath.Join(dataDir, "@namespace-locked-id")
		require.NoError(t, os.Mkdir(dir, 0o500))
		assert.Equal(t, dir, recordings(t, "locked-id", false, "locked"))
	})
}
