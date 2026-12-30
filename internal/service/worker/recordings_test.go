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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// runDirs holds the run's directories and the scope of its host sessions.
type runDirs struct {
	recordings, namespaceData string
	session                   host.Run
}

// runDirsExecutor keeps the directories that each run gives its steps, by
// the ID of the run.
type runDirsExecutor struct{ seen *sync.Map }

func (runDirsExecutor) SetStdout(io.Writer) {}

func (runDirsExecutor) SetStderr(io.Writer) {}

func (runDirsExecutor) Kill(os.Signal) error { return nil }

func (e runDirsExecutor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	scope := runtime.SessionRun(ctx, env.Context)
	e.seen.Store(env.DAGRunID, runDirs{env.RecordingsDir, env.NamespaceDataDir, scope})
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
	run := func(t *testing.T, id string, library bool, name, recordings, namespaceData string) host.Run {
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
		got := dirs.(runDirs)
		assert.Equal(t, recordings, got.recordings)
		assert.Equal(t, namespaceData, got.namespaceData)
		assert.Equal(t, library, got.session.Library)
		if name == "" && id != "" {
			name = "@namespace-" + id
		}
		assert.Equal(t, name, got.session.Namespace)
		return got.session
	}
	server := func(name string, library bool) string {
		dir, err := cfg.RecordingsDir(name, library)
		require.NoError(t, err)
		return dir
	}
	weather := server("weather", false)
	ops := filepath.Join(dataDir, "@namespace-ops-id")

	run(t, "", false, "", dataDir, dataDir)
	run(t, shared.ID, false, "weather", weather, weather)
	run(t, shared.ID, true, "weather", server("weather", true), weather)
	run(t, "ops-id", true, "ops", filepath.Join(ops, "@library"), ops)
	billing := filepath.Join(dataDir, "@namespace-billing-id")
	other := run(t, "billing-id", false, "billing", billing, billing)
	older := filepath.Join(dataDir, "@namespace-older-id")
	run(t, "older-id", false, "", older, older)

	t.Run("CoordinatorUpgrade", func(t *testing.T) {
		old := run(t, "ops-id", false, "", ops, ops)
		browsers := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
		computers := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
		deadline := time.Now().Add(time.Hour)
		key := browserhost.StepKey(old, "", "login")
		require.NoError(t, browsers.Save(browserhost.Record{
			ID: key.ID, Namespace: old.Namespace, DAGName: old.DAGName, DAGRunID: old.DAGRunID,
			StepName: "login", State: browserhost.StateDetached, Deadline: deadline,
		}))
		step := computerhost.Step{Run: old, StepName: "post"}
		require.NoError(t, computers.Save(computerhost.Record{Step: step, Deadline: deadline}))

		other.DAGName, other.DAGRunID = old.DAGName, old.DAGRunID
		_, err := browserhost.StepKey(other, "", "login").Load(browsers, "")
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = computers.Load(computerhost.Step{Run: other, StepName: "post"}, "")
		require.ErrorIs(t, err, os.ErrNotExist)

		named := run(t, "ops-id", false, "ops", ops, ops)
		updated := browserhost.StepKey(named, "", "login")
		assert.Equal(t, browserhost.StepKey(named.Normalized(), "", "login").ID, updated.ID)
		_, err = updated.Load(browsers, "")
		assert.NoError(t, err)
		_, err = computers.Load(computerhost.Step{Run: named, StepName: "post"}, "")
		assert.NoError(t, err)
		require.NoError(t, updated.Release(t.Context(), browsers))
		require.NoError(t, computers.Clear(computerhost.Step{Run: named, StepName: "post"}, ""))
		_, err = browsers.Load(key.ID)
		assert.ErrorIs(t, err, os.ErrNotExist)
		_, err = computers.Load(step, "")
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	remote, err := RemoteNamespaces(dataDir)
	require.NoError(t, err)
	assert.ElementsMatch(t, []RemoteNamespace{{ID: "ops-id", Name: "ops"}, {ID: "billing-id", Name: "billing"}}, remote)

	t.Run("NameNotKept", func(t *testing.T) {
		skipWithoutPermissions(t)
		dir := filepath.Join(dataDir, "@namespace-locked-id")
		require.NoError(t, os.Mkdir(dir, 0o500))
		run(t, "locked-id", false, "locked", dir, dir)
	})
}
