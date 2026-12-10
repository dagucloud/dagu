// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestScheduler_StandbyHealthServerStartsBeforeLockAndStopsCleanly(t *testing.T) {
	t.Parallel()

	now := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	fixture := newHASchedulerFixture(t)
	ctx := context.Background()

	sc1 := newHASchedulerForTest(t, fixture, TestHooks{})
	sc1.SetClock(clock)
	errCh1 := startSchedulerForTest(t, sc1, ctx)
	defer func() {
		sc1.Stop(ctx)
		waitSchedulerStopForTest(t, errCh1, "leader scheduler")
	}()

	waitStarted := make(chan struct{}, 1)
	sc2 := newHASchedulerForTest(t, fixture, TestHooks{
		OnLockWait: func() {
			select {
			case waitStarted <- struct{}{}:
			default:
			}
		},
	})
	sc2.SetClock(clock)
	errCh2 := startWaitingSchedulerForTest(t, sc2, ctx, waitStarted)

	require.False(t, sc2.IsRunning(), "standby scheduler should still be waiting on the lock")

	standbyURL := requireHealthServerURL(t, sc2.healthServer)
	requireHealthySchedulerHealth(t, standbyURL)

	sc2.Stop(ctx)
	waitSchedulerStopForTest(t, errCh2, "standby scheduler")
	requireHealthServerStopped(t, standbyURL)
}

func TestHealthRole(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	ctx := context.Background()

	active := newHASchedulerForTest(t, fixture, TestHooks{})
	activeErr := startSchedulerForTest(t, active, ctx)
	defer func() {
		active.Stop(ctx)
		waitSchedulerStopForTest(t, activeErr, "active scheduler")
	}()

	waitStarted := make(chan struct{}, 1)
	standby := newHASchedulerForTest(t, fixture, TestHooks{
		OnLockWait: func() {
			select {
			case waitStarted <- struct{}{}:
			default:
			}
		},
	})
	standbyErr := startWaitingSchedulerForTest(t, standby, ctx, waitStarted)
	defer func() {
		standby.Stop(ctx)
		waitSchedulerStopForTest(t, standbyErr, "standby scheduler")
	}()

	activeURL := requireHealthServerURL(t, active.healthServer)
	standbyURL := requireHealthServerURL(t, standby.healthServer)

	requireHealth(t, activeURL+"/health", http.StatusOK, "active")
	requireHealth(t, standbyURL+"/health", http.StatusOK, "standby")

	// A load balancer asks for the role, so only the active instance passes.
	requireHealth(t, activeURL+"/health?role=active", http.StatusOK, "active")
	requireHealth(t, standbyURL+"/health?role=active", http.StatusServiceUnavailable, "standby")
}

// A scheduler is starting until it fires schedules, except while it waits on
// standby for the lock that another scheduler holds.
func TestState(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	ctx := context.Background()

	active := newHASchedulerForTest(t, fixture, TestHooks{})
	require.Equal(t, StateStarting, active.State())
	activeErr := startSchedulerForTest(t, active, ctx)
	require.Equal(t, StateActive, active.State())

	waitStarted := make(chan struct{}, 1)
	standby := newHASchedulerForTest(t, fixture, TestHooks{
		OnLockWait: func() {
			select {
			case waitStarted <- struct{}{}:
			default:
			}
		},
	})
	standbyErr := startWaitingSchedulerForTest(t, standby, ctx, waitStarted)
	defer func() {
		standby.Stop(ctx)
		waitSchedulerStopForTest(t, standbyErr, "standby scheduler")
	}()
	require.Equal(t, StateStandby, standby.State())

	active.Stop(ctx)
	waitSchedulerStopForTest(t, activeErr, "active scheduler")
	require.Eventually(t, func() bool {
		return standby.State() == StateActive
	}, 10*time.Second, 50*time.Millisecond, "the standby scheduler did not take over")
}

func requireHealth(t *testing.T, url string, wantCode int, wantRole string) {
	t.Helper()

	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(url)
	require.NoError(t, err)
	defer func() {
		_ = resp.Body.Close()
	}()

	var body HealthResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Equal(t, wantCode, resp.StatusCode)
	require.Equal(t, "healthy", body.Status)
	require.Equal(t, wantRole, body.Role)
}

type haSchedulerFixture struct {
	cfg              *config.Config
	dagRepository    *persis.DAGRepository
	dagRunRepository *persis.DAGRunRepository
	queueStore       queuedomain.QueueStore
	procRepository   *persis.ProcRepository
	dagRunMgr        runtime.Manager
}

func newHASchedulerFixture(t *testing.T) *haSchedulerFixture {
	t.Helper()

	tmpDir := t.TempDir()
	cfg := &config.Config{
		Core: config.Core{
			Location: time.UTC,
		},
		Paths: config.PathsConfig{
			DataDir:            filepath.Join(tmpDir, "data"),
			DAGsDir:            filepath.Join(tmpDir, "dags"),
			DAGRunsDir:         filepath.Join(tmpDir, "data", "dag-runs"),
			ArtifactDir:        filepath.Join(tmpDir, "data", "artifacts"),
			QueueDir:           filepath.Join(tmpDir, "data", "queue"),
			ProcDir:            filepath.Join(tmpDir, "data", "proc"),
			ServiceRegistryDir: filepath.Join(tmpDir, "data", "service-registry"),
			LogDir:             filepath.Join(tmpDir, "logs"),
		},
		Proc: config.Proc{
			HeartbeatInterval: 5 * time.Second,
			StaleThreshold:    90 * time.Second,
		},
		Scheduler: config.Scheduler{
			Port:               0,
			LockStaleThreshold: 30 * time.Second,
			LockRetryInterval:  50 * time.Millisecond,
		},
		DefaultExecMode: config.ExecutionModeLocal,
	}

	dagRunRepository := testutil.NewFileDAGRunRepository(
		cfg.Paths.DAGRunsDir,
		persis.DAGRunRepositoryOptions{LatestStatusToday: true},
		filedagrun.WithArtifactDir(cfg.Paths.ArtifactDir),
	)
	queueStore := store.NewQueueStore(file.NewCollection(cfg.Paths.QueueDir))
	procRepository := newSchedulerTestProcRepository(cfg.Paths.ProcDir, cfg)

	return &haSchedulerFixture{
		cfg:              cfg,
		dagRepository:    testutil.NewFileDAGRepository(cfg.Paths.DAGsDir),
		dagRunRepository: dagRunRepository,
		queueStore:       queueStore,
		procRepository:   procRepository,
		dagRunMgr:        runtime.NewManager(dagRunRepository, procRepository, cfg),
	}
}

func newHASchedulerForTest(t *testing.T, fixture *haSchedulerFixture, hooks TestHooks) *Scheduler {
	t.Helper()

	sc, err := NewWithHooksForTest(
		fixture.cfg,
		Dependencies{
			EntryReader:      &staticEntryReader{},
			DAGRunManager:    fixture.dagRunMgr,
			DAGRepository:    fixture.dagRepository,
			DAGRunRepository: fixture.dagRunRepository,
			QueueStore:       fixture.queueStore,
			ProcRepository:   fixture.procRepository,
		},
		hooks,
	)
	require.NoError(t, err)

	sc.healthServer = newHealthServerWithAddr("127.0.0.1:0")
	return sc
}

func startSchedulerForTest(t *testing.T, sc *Scheduler, ctx context.Context) chan error {
	t.Helper()

	errCh := make(chan error, 1)
	go func() {
		errCh <- sc.Start(ctx)
	}()

	var startErr error
	var exited bool
	require.Eventually(t, func() bool {
		if sc.IsRunning() {
			return true
		}
		select {
		case err := <-errCh:
			startErr = err
			exited = true
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, "scheduler did not start in time")

	if exited {
		require.NoError(t, startErr)
		t.Fatal("scheduler exited before reporting running")
	}

	return errCh
}

func startWaitingSchedulerForTest(t *testing.T, sc *Scheduler, ctx context.Context, waitStarted <-chan struct{}) chan error {
	t.Helper()

	errCh := make(chan error, 1)
	go func() {
		errCh <- sc.Start(ctx)
	}()

	select {
	case <-waitStarted:
		return errCh
	case err := <-errCh:
		require.NoError(t, err)
		t.Fatal("scheduler exited before waiting on the lock")
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not begin waiting on the lock")
	}

	return errCh
}

func waitSchedulerStopForTest(t *testing.T, errCh <-chan error, name string) {
	t.Helper()

	select {
	case err := <-errCh:
		require.NoError(t, err, "%s returned an unexpected error", name)
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not stop in time", name)
	}
}

func requireHealthServerURL(t *testing.T, hs *HealthServer) string {
	t.Helper()

	var url string
	require.Eventually(t, func() bool {
		url = hs.URL()
		return url != ""
	}, 5*time.Second, 10*time.Millisecond, "health server did not bind an address")
	return url
}

func requireHealthySchedulerHealth(t *testing.T, baseURL string) {
	t.Helper()

	client := &http.Client{Timeout: time.Second}

	require.Eventually(t, func() bool {
		resp, err := client.Get(baseURL + "/health")
		if err != nil {
			return false
		}
		defer func() {
			_ = resp.Body.Close()
		}()
		if resp.StatusCode != http.StatusOK {
			return false
		}

		var healthResp HealthResponse
		if err := json.NewDecoder(resp.Body).Decode(&healthResp); err != nil {
			return false
		}

		return healthResp.Status == "healthy"
	}, 5*time.Second, 10*time.Millisecond, "health endpoint did not become healthy")
}

func requireHealthServerStopped(t *testing.T, baseURL string) {
	t.Helper()

	client := &http.Client{Timeout: 200 * time.Millisecond}

	require.Eventually(t, func() bool {
		resp, err := client.Get(baseURL + "/health")
		if err == nil {
			_ = resp.Body.Close()
			return false
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "health server still responded after stop")
}

type staticEntryReader struct{}

func (*staticEntryReader) Init(context.Context) error {
	return nil
}

func (*staticEntryReader) Start(context.Context) {}

func (*staticEntryReader) Stop() {}

func (*staticEntryReader) Entries() []DAGEntry {
	return nil
}

func (*staticEntryReader) Events() <-chan DAGChangeEvent {
	return nil
}
