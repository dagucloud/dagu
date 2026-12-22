// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/build"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/engine"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate/memstore"
	"github.com/stretchr/testify/require"
)

type failingMaterializationStore struct {
	err error
}

func (*failingMaterializationStore) Get(context.Context, string) (*build.Materialization, error) {
	return nil, build.ErrMaterializationNotFound
}

func (s *failingMaterializationStore) AcquirePaths(context.Context, []build.PathLockRequest) (build.MaterializationLock, error) {
	return nil, s.err
}

func (s *failingMaterializationStore) Commit(context.Context, build.MaterializationLock, build.MaterializationCommit) error {
	return s.err
}

func TestRunYAMLUsesRunStateStoreWithoutDAGRunRepository(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	runStateStore := memstore.New()
	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: memoryPersistenceFactory(runStateStore),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	run, err := eng.RunYAML(ctx, []byte(`
name: embedded-memory-state
steps:
  - name: produce
    command: echo memory-state
    output: RESULT
`), engine.RunOptions{RunID: "memory-run"})
	require.NoError(t, err)

	status, err := run.Wait(ctx)
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-memory-state", status.Name)

	outputs, err := run.Outputs(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"result": "memory-state"}, outputs)

	opened, err := runStateStore.OpenAttempt(ctx, ir.NewDAGRunRef("embedded-memory-state", "memory-run"))
	require.NoError(t, err)
	persisted, err := opened.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "succeeded", persisted.Status.String())
}

func TestRunYAMLUsesRunStateStoreWhenDAGRunRepositoryAlsoConfigured(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	runStateStore := memstore.New()
	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: hybridPersistenceFactory(runStateStore),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	run, err := eng.RunYAML(ctx, []byte(`
name: embedded-hybrid-state
steps:
  - name: produce
    command: echo hybrid-state
    output: RESULT
`), engine.RunOptions{RunID: "hybrid-run"})
	require.NoError(t, err)

	status, err := run.Wait(ctx)
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-hybrid-state", status.Name)

	outputs, err := run.Outputs(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"result": "hybrid-state"}, outputs)
}

func TestStatusAndOutputsFallBackToDAGRunRepositoryWhenRunStateMissing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	homeDir := t.TempDir()
	historyEngine, err := engine.New(ctx, engine.Options{
		HomeDir:            homeDir,
		PersistenceFactory: dagRunPersistenceFactory(),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, historyEngine.Close(context.Background()))
	})

	run, err := historyEngine.RunYAML(ctx, []byte(`
name: embedded-history-state
steps:
  - name: produce
    command: echo history-state
    output: RESULT
`), engine.RunOptions{RunID: "history-run"})
	require.NoError(t, err)

	status, err := run.Wait(ctx)
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-history-state", status.Name)

	ref := run.Ref()
	runStateStore := memstore.New()
	hybridEngine, err := engine.New(ctx, engine.Options{
		HomeDir:            homeDir,
		PersistenceFactory: hybridPersistenceFactory(runStateStore),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, hybridEngine.Close(context.Background()))
	})

	_, err = runStateStore.OpenAttempt(ctx, ir.NewDAGRunRef("embedded-history-state", "history-run"))
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)

	status, err = hybridEngine.Status(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-history-state", status.Name)

	outputs, err := hybridEngine.Outputs(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"result": "history-state"}, outputs)

	require.NoError(t, hybridEngine.Stop(ctx, ref))
}

func TestRunYAMLRejectsDuplicateRunIDWithoutDAGRunRepository(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	runStateStore := memstore.New()
	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: memoryPersistenceFactory(runStateStore),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	dagYAML := []byte(`
name: embedded-duplicate-state
steps:
  - name: done
    command: echo done
`)
	run, err := eng.RunYAML(ctx, dagYAML, engine.RunOptions{RunID: "duplicate-run"})
	require.NoError(t, err)
	_, err = run.Wait(ctx)
	require.NoError(t, err)

	secondRun, err := eng.RunYAML(ctx, dagYAML, engine.RunOptions{RunID: "duplicate-run"})
	require.ErrorIs(t, err, dagrun.ErrDAGRunAlreadyExists)
	require.Nil(t, secondRun)
}

// A DAG that sets disabled: true gets no run.
func TestRunYAMLRefusesADisabledDAG(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: memoryPersistenceFactory(memstore.New()),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	run, err := eng.RunYAML(ctx, []byte("name: embedded-disabled\ndisabled: true\nsteps:\n  - run: echo done\n"), engine.RunOptions{})
	require.ErrorIs(t, err, ir.ErrDAGDisabled)
	require.Nil(t, run)
}

func TestRunYAMLUsesRuntimeMaterializationStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	storeErr := errors.New("materialization backend unavailable")
	persistenceFactory := memoryPersistenceFactory(memstore.New())
	eng, err := engine.New(ctx, engine.Options{
		HomeDir: t.TempDir(),
		PersistenceFactory: func(ctx context.Context, cfg *config.Config) (engine.Persistence, error) {
			persistence, err := persistenceFactory(ctx, cfg)
			if err != nil {
				return engine.Persistence{}, err
			}
			persistence.RuntimeStoresFactory = func(context.Context, *config.Config) engine.RuntimeStores {
				return engine.RuntimeStores{MaterializationStore: &failingMaterializationStore{err: storeErr}}
			}
			return persistence, nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	run, err := eng.RunYAML(ctx, []byte(`
name: embedded-materialization-store
type: build
steps:
  - id: build
    command: echo build
    outputs:
      - name: result
        path: result.txt
`), engine.RunOptions{
		RunID:             "materialization-run",
		DefaultWorkingDir: t.TempDir(),
	})
	require.NoError(t, err)

	_, err = run.Wait(ctx)
	require.ErrorIs(t, err, storeErr)
}

func TestRunYAMLBuildWorksWithoutRuntimeStoresFactory(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: memoryPersistenceFactory(memstore.New()),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, eng.Close(context.Background()))
	})

	run, err := eng.RunYAML(ctx, []byte(`
name: embedded-materialization-fallback
type: build
steps:
  - id: build
    run: echo build > "${outputs.result}"
    outputs:
      - name: result
        path: result.txt
`), engine.RunOptions{
		RunID:             "materialization-fallback-run",
		DefaultWorkingDir: t.TempDir(),
	})
	require.NoError(t, err)

	// Budget the run separately from engine setup on busy Windows hosts.
	waitCtx, stopWait := context.WithTimeout(ctx, time.Minute)
	defer stopWait()
	_, err = run.Wait(waitCtx)
	if waitCtx.Err() != nil {
		// Let the run release its materialization locks before TempDir
		// cleanup removes the engine home that holds them.
		cancel()
		drainCtx, stopDrain := context.WithTimeout(context.Background(), 30*time.Second)
		defer stopDrain()
		_, _ = run.Wait(drainCtx)
	}
	require.NoError(t, err)
}

func memoryPersistenceFactory(runStateStore *memstore.Store) engine.PersistenceFactory {
	return func(_ context.Context, cfg *config.Config) (engine.Persistence, error) {
		backend := testutil.NewMemoryBackend()
		dagRepository, err := file.NewDAGRepository(cfg, file.WithDAGSkipExamples(true))
		if err != nil {
			return engine.Persistence{}, err
		}
		persistence := engine.Persistence{
			DAGRepository:   dagRepository,
			ProcRepository:  file.NewProcRepository(cfg),
			StateStore:      store.NewDAGStateStore(backend.Collection("dag_state")),
			ServiceRegistry: file.NewServiceRegistry(cfg),
			DAGRepositoryFactory: func(_ context.Context, cfg *config.Config, opts engine.DAGRepositoryFactoryOptions) (*persis.DAGRepository, error) {
				fileOpts := []file.DAGRepositoryOption{file.WithDAGSkipExamples(true)}
				if len(opts.SearchPaths) > 0 {
					fileOpts = append(fileOpts, file.WithDAGSearchPaths(opts.SearchPaths))
				}
				return file.NewDAGRepository(cfg, fileOpts...)
			},
		}
		if runStateStore != nil {
			persistence.RunStateStore = runStateStore
		}
		return persistence, nil
	}
}

func dagRunPersistenceFactory() engine.PersistenceFactory {
	return func(ctx context.Context, cfg *config.Config) (engine.Persistence, error) {
		persistence, err := memoryPersistenceFactory(nil)(ctx, cfg)
		if err != nil {
			return engine.Persistence{}, err
		}
		persistence.DAGRunRepository = file.NewDAGRunRepository(cfg, file.WithDAGRunLatestStatusToday(false))
		return persistence, nil
	}
}

func hybridPersistenceFactory(runStateStore *memstore.Store) engine.PersistenceFactory {
	return func(ctx context.Context, cfg *config.Config) (engine.Persistence, error) {
		persistence, err := memoryPersistenceFactory(runStateStore)(ctx, cfg)
		if err != nil {
			return engine.Persistence{}, err
		}
		persistence.DAGRunRepository = file.NewDAGRunRepository(cfg, file.WithDAGRunLatestStatusToday(false))
		return persistence, nil
	}
}
