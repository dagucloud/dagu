// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/queue"
)

// sharedQueue is the queue that config.yaml defines in the metrics tests,
// which every namespace shares.
const sharedQueue = "shared"

// metricsFixture is a server's setup whose namespace cache holds the default
// namespace and billing.
type metricsFixture struct {
	setup    ServerConfig
	defaults *persisfile.NamespaceStores
	billing  *persisfile.NamespaceStores
}

func newMetricsFixture(t *testing.T) metricsFixture {
	t.Helper()
	ctx := testContext(t)
	cfg := newServeConfig()
	cfg.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: sharedQueue, MaxActiveRuns: 1}}}
	setup := namespaceSetup(t, ctx, cfg, Stores{})
	_, err := setup.Stores.Namespaces.Create(ctx, namespace.CreateInput{Name: "billing"})
	require.NoError(t, err)
	cache := setup.NamespaceStores
	require.NoError(t, cache.Refresh(ctx))
	listed, _ := cache.Namespaces()
	var billing *persisfile.NamespaceStores
	for _, p := range listed {
		if p.Name == "billing" {
			billing, _ = cache.Get(p.ID)
		}
	}
	require.NotNil(t, billing)
	return metricsFixture{setup: setup, defaults: cache.Default(), billing: billing}
}

// addDAG writes a DAG file called name in the DAG directory of stores.
func addDAG(t *testing.T, stores *persisfile.NamespaceStores, name string) {
	t.Helper()
	dir := stores.Paths.DAGsDir
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".yaml"), []byte("steps:\n  - run: echo hi\n"), 0o600))
}

// addRun records a run of the DAG called name, which took a minute and ended
// with status, in repository.
func addRun(t *testing.T, repository *persis.DAGRunRepository, name, runID string, status ir.Status) {
	t.Helper()
	ctx := t.Context()
	now := time.Now()
	attempt, err := repository.CreateAttempt(ctx, &ir.DAG{Name: name}, now, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: name, DAGRunID: runID, AttemptID: attempt.ID(), Status: status,
		StartedAt:  stringutil.FormatTime(now.Add(-time.Minute)),
		FinishedAt: stringutil.FormatTime(now),
	}))
	require.NoError(t, attempt.Close(ctx))
}

// enqueue queues a run of the DAG called name in the named queue of stores.
func enqueue(t *testing.T, stores *persisfile.NamespaceStores, queueName, name, runID string) {
	t.Helper()
	require.NoError(t, stores.QueueStore.Enqueue(t.Context(), queueName, queue.QueuePriorityLow, ir.DAGRunRef{Name: name, ID: runID}))
}

// assertMetrics checks the series of the named metrics that the server's
// scrape reports against expected, in the text exposition format.
func (f metricsFixture) assertMetrics(t *testing.T, expected string, names ...string) {
	t.Helper()
	srv, err := NewServer(f.setup)
	require.NoError(t, err)
	require.NoError(t, promtestutil.GatherAndCompare(srv.metricsRegistry, strings.NewReader(expected), names...))
}

// The metrics count the DAGs, runs, and queued runs of every namespace, each
// under its namespace's label. A run queued in a queue that every namespace
// shares counts once, for the namespace it runs in.
func TestMetricsCountEveryNamespace(t *testing.T) {
	f := newMetricsFixture(t)
	addDAG(t, f.billing, "report")
	addRun(t, f.billing.DAGRunRepository, "report", "run-1", ir.Succeeded)
	enqueue(t, f.billing, "report", "report", "queued-1")
	enqueue(t, f.billing, sharedQueue, "report", "queued-2")
	enqueue(t, f.defaults, sharedQueue, "nightly", "queued-3")

	f.assertMetrics(t, `
# HELP dagu_dags_total Total number of DAGs
# TYPE dagu_dags_total gauge
dagu_dags_total 1
# HELP dagu_dag_runs_total Total number of DAG runs by status (today)
# TYPE dagu_dag_runs_total counter
dagu_dag_runs_total{status="succeeded"} 1
# HELP dagu_dag_runs_total_by_dag Total number of DAG runs by namespace, DAG, and status (today)
# TYPE dagu_dag_runs_total_by_dag counter
dagu_dag_runs_total_by_dag{dag="report",namespace="billing",status="succeeded"} 1
# HELP dagu_dag_runs_queued_total Total number of DAG runs in queue
# TYPE dagu_dag_runs_queued_total gauge
dagu_dag_runs_queued_total 3
# HELP dagu_dag_runs_queued_by_dag Number of queued DAG runs per namespace and DAG
# TYPE dagu_dag_runs_queued_by_dag gauge
dagu_dag_runs_queued_by_dag{dag="nightly",namespace="default"} 1
dagu_dag_runs_queued_by_dag{dag="report",namespace="billing"} 2
`, "dagu_dags_total", "dagu_dag_runs_total", "dagu_dag_runs_total_by_dag", "dagu_dag_runs_queued_total", "dagu_dag_runs_queued_by_dag")
}

// The runs of a library DAG count for the namespace they run in. A library
// DAG and a DAG of the namespace that share a name share its series, since
// two series of the same labels would fail the whole scrape.
func TestMetricsCountLibraryRuns(t *testing.T) {
	f := newMetricsFixture(t)
	library, _ := f.billing.LibraryRuns()
	addRun(t, f.billing.DAGRunRepository, "report", "run-1", ir.Succeeded)
	addRun(t, library, "report", "run-2", ir.Succeeded)
	addRun(t, library, "audit", "run-3", ir.Failed)

	f.assertMetrics(t, `
# HELP dagu_dag_runs_total Total number of DAG runs by status (today)
# TYPE dagu_dag_runs_total counter
dagu_dag_runs_total{status="failed"} 1
dagu_dag_runs_total{status="succeeded"} 2
# HELP dagu_dag_runs_total_by_dag Total number of DAG runs by namespace, DAG, and status (today)
# TYPE dagu_dag_runs_total_by_dag counter
dagu_dag_runs_total_by_dag{dag="audit",namespace="billing",status="failed"} 1
dagu_dag_runs_total_by_dag{dag="report",namespace="billing",status="succeeded"} 2
# HELP dagu_dag_runs_currently_running_by_dag Number of currently running DAG runs per namespace and DAG
# TYPE dagu_dag_runs_currently_running_by_dag gauge
dagu_dag_runs_currently_running_by_dag{dag="audit",namespace="billing"} 0
dagu_dag_runs_currently_running_by_dag{dag="report",namespace="billing"} 0
`, "dagu_dag_runs_total", "dagu_dag_runs_total_by_dag", "dagu_dag_runs_currently_running_by_dag")
}

// noReleases records no released namespace.
type noReleases struct{}

func (noReleases) SetReleasedNamespaces(context.Context, []string) error { return nil }

// Until the namespace cache has read the registry, the metrics count the
// default namespace alone. A namespace whose stores have not opened is left
// out, and the scrape still reports the others.
func TestMetricsLeaveOutUnopenedNamespaces(t *testing.T) {
	f := newMetricsFixture(t)
	addDAG(t, f.defaults, "nightly")
	addDAG(t, f.billing, "report")
	unopened := func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return nil, errors.New("not open yet")
	}
	cache := persisfile.NewNamespaceStoreCache(f.setup.Stores.Namespaces, f.defaults, unopened, noReleases{})
	f.setup.NamespaceStores = cache
	expected := `
# HELP dagu_dags_total Total number of DAGs
# TYPE dagu_dags_total gauge
dagu_dags_total 1
`
	t.Run("RegistryNotRead", func(t *testing.T) {
		f.assertMetrics(t, expected, "dagu_dags_total")
	})
	t.Run("StoresNotOpen", func(t *testing.T) {
		require.NoError(t, cache.Refresh(t.Context()))
		f.assertMetrics(t, expected, "dagu_dags_total")
	})
}
