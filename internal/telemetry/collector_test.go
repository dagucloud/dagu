// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package telemetry

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/pagination"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Mock implementations
type mockDAGLister struct {
	mock.Mock
}

func (m *mockDAGLister) List(ctx context.Context, params persis.DAGListOptions) (pagination.PaginatedResult[persis.DAGListItem], []string, error) {
	args := m.Called(ctx, params)
	return args.Get(0).(pagination.PaginatedResult[persis.DAGListItem]), args.Get(1).([]string), args.Error(2)
}

type mockDAGRunStore struct {
	testutil.DAGRunStoreStub
	mock.Mock
}

func (m *mockDAGRunStore) repository() *persis.DAGRunRepository {
	return persis.NewDAGRunRepository(m, nil, persis.DAGRunRepositoryOptions{})
}

func newMockDAGRunRepository() *persis.DAGRunRepository {
	return (&mockDAGRunStore{}).repository()
}

func (m *mockDAGRunStore) QueryStatuses(ctx context.Context, query persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	args := m.MethodCalled("ListStatuses", ctx, query)
	if args.Get(0) == nil {
		return persis.DAGRunStatusPage{}, args.Error(1)
	}
	return persis.DAGRunStatusPage{Items: args.Get(0).([]*ir.DAGRunStatus)}, args.Error(1)
}

type mockQueueStore struct {
	mock.Mock
}

var _ queue.QueueStore = (*mockQueueStore)(nil)

// QueueWatcher implements execution.QueueStore.
func (m *mockQueueStore) QueueWatcher(_ context.Context) queue.QueueWatcher {
	panic("unimplemented")
}

// QueueList implements execution.QueueStore.
func (m *mockQueueStore) QueueList(_ context.Context) ([]string, error) {
	panic("unimplemented")
}

// ListByDAGName implements models.QueueStore.
func (m *mockQueueStore) ListByDAGName(_ context.Context, _, _ string) ([]queue.QueuedItemData, error) {
	return nil, nil
}

func (m *mockQueueStore) Enqueue(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef) error {
	args := m.Called(ctx, name, priority, dagRun)
	return args.Error(0)
}

func (m *mockQueueStore) DequeueByDAGRunID(ctx context.Context, name string, dagRun ir.DAGRunRef) ([]queue.QueuedItemData, error) {
	args := m.Called(ctx, name, dagRun)
	return args.Get(0).([]queue.QueuedItemData), args.Error(1)
}

func (m *mockQueueStore) DeleteByItemIDs(ctx context.Context, name string, itemIDs []string) (int, error) {
	args := m.Called(ctx, name, itemIDs)
	return args.Int(0), args.Error(1)
}

func (m *mockQueueStore) Len(ctx context.Context, name string) (int, error) {
	args := m.Called(ctx, name)
	return args.Int(0), args.Error(1)
}

func (m *mockQueueStore) List(ctx context.Context, name string) ([]queue.QueuedItemData, error) {
	args := m.Called(ctx, name)
	return args.Get(0).([]queue.QueuedItemData), args.Error(1)
}

func (m *mockQueueStore) GetByItemID(ctx context.Context, name, itemID string) (queue.QueuedItemData, error) {
	args := m.Called(ctx, name, itemID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(queue.QueuedItemData), args.Error(1)
}

func (m *mockQueueStore) ListCursor(ctx context.Context, name, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	args := m.Called(ctx, name, cursor, limit)
	return args.Get(0).(pagination.CursorResult[queue.QueuedItemData]), args.Error(1)
}

func (m *mockQueueStore) Revision(context.Context, string) (int64, error) {
	return 0, nil
}

func (m *mockQueueStore) All(ctx context.Context) ([]queue.QueuedItemData, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]queue.QueuedItemData), args.Error(1)
}

var _ serviceregistry.ServiceRegistry = (*mockServiceRegistry)(nil)

type mockServiceRegistry struct {
	mock.Mock
}

var _ serviceregistry.ServiceRegistry = (*mockServiceRegistry)(nil)

func (m *mockServiceRegistry) Register(ctx context.Context, serviceName serviceregistry.ServiceName, hostInfo serviceregistry.HostInfo) error {
	args := m.Called(ctx, serviceName, hostInfo)
	return args.Error(0)
}

func (m *mockServiceRegistry) Unregister(ctx context.Context) {
	m.Called(ctx)
}

func (m *mockServiceRegistry) GetServiceMembers(ctx context.Context, serviceName serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	args := m.Called(ctx, serviceName)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]serviceregistry.HostInfo), args.Error(1)
}

func (m *mockServiceRegistry) UpdateStatus(ctx context.Context, serviceName serviceregistry.ServiceName, status serviceregistry.ServiceStatus) error {
	args := m.Called(ctx, serviceName, status)
	return args.Error(0)
}

type mockWorkerHeartbeatStore struct {
	records []dispatch.WorkerHeartbeatRecord
	err     error
}

var _ dispatch.WorkerHeartbeatStore = (*mockWorkerHeartbeatStore)(nil)

func (m *mockWorkerHeartbeatStore) Upsert(context.Context, dispatch.WorkerHeartbeatRecord) error {
	panic("unimplemented")
}

func (m *mockWorkerHeartbeatStore) Get(context.Context, string) (*dispatch.WorkerHeartbeatRecord, error) {
	panic("unimplemented")
}

func (m *mockWorkerHeartbeatStore) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.records, nil
}

func (m *mockWorkerHeartbeatStore) DeleteStale(context.Context, time.Time) (int, error) {
	panic("unimplemented")
}

// defaultNamespace returns the default namespace alone, with the given stores.
func defaultNamespace(dags dagLister, runs *persis.DAGRunRepository, queues queueLister) func() []Namespace {
	return func() []Namespace {
		return []Namespace{{Name: "default", DAGs: dags, Runs: []*persis.DAGRunRepository{runs}, Queues: queues}}
	}
}

// Tests

func TestNewCollector(t *testing.T) {
	serviceRegistry := &mockServiceRegistry{}
	serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return([]serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusActive}}, nil)

	collector := NewCollector("1.0.0", defaultNamespace(&mockDAGLister{}, newMockDAGRunRepository(), &mockQueueStore{}), nil, serviceRegistry)

	assert.NotNil(t, collector)
	assert.Equal(t, "1.0.0", collector.version)
}

func TestCollector_Describe(t *testing.T) {
	collector := NewCollector("1.0.0", defaultNamespace(&mockDAGLister{}, newMockDAGRunRepository(), &mockQueueStore{}), nil, nil)

	ch := make(chan *prometheus.Desc, 24)
	collector.Describe(ch)
	close(ch)

	count := 0
	for range ch {
		count++
	}

	// 10 aggregate/info + 5 per-DAG + 5 per-worker + 1 cache metrics
	assert.Equal(t, 21, count)
}

func TestCollector_Collect_BasicMetrics(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	serviceRegistry := &mockServiceRegistry{}
	serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return([]serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusActive}}, nil).Maybe()

	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)

	ch := make(chan prometheus.Metric, 100)
	collector.Collect(ch)
	close(ch)

	metricsCount := 0
	for range ch {
		metricsCount++
	}
	assert.Greater(t, metricsCount, 0)
}

func TestCollector_Collect_WithDAGRuns(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	// Mock DAG store response
	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{
			Items:      []persis.DAGListItem{{DAG: &ir.DAG{}}, {DAG: &ir.DAG{}}, {DAG: &ir.DAG{}}},
			TotalCount: 3,
		},
		[]string{},
		nil,
	)

	// Mock DAG-run repository response.
	statuses := []*ir.DAGRunStatus{
		{Status: ir.Succeeded},
		{Status: ir.Succeeded},
		{Status: ir.Failed},
		{Status: ir.Running},
		{Status: ir.Queued},
		{Status: ir.Aborted},
	}
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return(statuses, nil)

	// Mock queue store response
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{nil, nil}, nil)

	serviceRegistry := &mockServiceRegistry{}
	serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return([]serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusActive}}, nil).Maybe()

	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)

	registry := prometheus.NewRegistry()
	registry.MustRegister(collector)

	// Collect metrics
	metrics, err := registry.Gather()
	assert.NoError(t, err)

	// Verify metrics
	metricMap := make(map[string]*dto.MetricFamily)
	for _, m := range metrics {
		metricMap[*m.Name] = m
	}

	// Check dagu_info
	assert.Contains(t, metricMap, "dagu_info")
	assert.Equal(t, float64(1), *metricMap["dagu_info"].Metric[0].Gauge.Value)

	// Check dagu_uptime_seconds
	assert.Contains(t, metricMap, "dagu_uptime_seconds")
	assert.GreaterOrEqual(t, *metricMap["dagu_uptime_seconds"].Metric[0].Gauge.Value, float64(0))

	// Check dagu_scheduler_running
	assert.Contains(t, metricMap, "dagu_scheduler_running")
	assert.Equal(t, float64(1), *metricMap["dagu_scheduler_running"].Metric[0].Gauge.Value)

	// Check dagu_dags_total
	assert.Contains(t, metricMap, "dagu_dags_total")
	assert.Equal(t, float64(3), *metricMap["dagu_dags_total"].Metric[0].Gauge.Value)

	// Check dagu_dag_runs_currently_running
	assert.Contains(t, metricMap, "dagu_dag_runs_currently_running")
	assert.Equal(t, float64(1), *metricMap["dagu_dag_runs_currently_running"].Metric[0].Gauge.Value)

	// Check dagu_dag_runs_queued_total
	assert.Contains(t, metricMap, "dagu_dag_runs_queued_total")
	assert.Equal(t, float64(2), *metricMap["dagu_dag_runs_queued_total"].Metric[0].Gauge.Value)

	// Check dagu_dag_runs_total by status
	assert.Contains(t, metricMap, "dagu_dag_runs_total")
	for _, metric := range metricMap["dagu_dag_runs_total"].Metric {
		for _, label := range metric.Label {
			if *label.Name == "status" {
				switch *label.Value {
				case "succeeded":
					assert.Equal(t, float64(2), *metric.Counter.Value)
				case "failed":
					assert.Equal(t, float64(1), *metric.Counter.Value)
				case "aborted":
					assert.Equal(t, float64(1), *metric.Counter.Value)
				case "running":
					assert.Equal(t, float64(1), *metric.Counter.Value)
				case "queued":
					assert.Equal(t, float64(1), *metric.Counter.Value)
				}
			}
		}
	}
}

func TestCollector_Collect_WithWorkerHeartbeatMetrics(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	now := time.Now().UTC()
	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, nil)
	collector.now = func() time.Time { return now }
	collector.SetWorkerHeartbeatStore(&mockWorkerHeartbeatStore{
		records: []dispatch.WorkerHeartbeatRecord{
			{
				WorkerID: "worker-a",
				Labels: map[string]string{
					"pool":   "gpu",
					"region": "ap-northeast-1",
				},
				Stats: &dispatch.WorkerStats{
					TotalPollers: 4,
					BusyPollers:  2,
					RunningTasks: []*dispatch.RunningTask{
						{DAGRunID: "run-1", DAGName: "dag-1", StartedAt: now.Add(-2 * time.Minute).Unix()},
						{DAGRunID: "run-2", DAGName: "dag-2", StartedAt: now.Add(-30 * time.Second).Unix()},
					},
				},
				LastHeartbeatAt: now.Add(-2 * time.Second).UnixMilli(),
			},
		},
	})

	registry := prometheus.NewRegistry()
	registry.MustRegister(collector)

	metrics, err := registry.Gather()
	require.NoError(t, err)
	metricMap := metricFamilyMap(metrics)

	assertGaugeValue(t, metricMap["dagu_workers_registered"], nil, 1)
	assertGaugeValue(t, metricMap["dagu_worker_info"], map[string]string{
		"worker_id":   "worker-a",
		"label_name":  "pool",
		"label_value": "gpu",
	}, 1)
	assertGaugeValue(t, metricMap["dagu_worker_info"], map[string]string{
		"worker_id":   "worker-a",
		"label_name":  "region",
		"label_value": "ap-northeast-1",
	}, 1)
	assertGaugeValue(t, metricMap["dagu_worker_heartbeat_timestamp_seconds"], map[string]string{
		"worker_id": "worker-a",
	}, float64(now.Add(-2*time.Second).UnixMilli())/1000)
	assertGaugeValue(t, metricMap["dagu_worker_health_status"], map[string]string{
		"worker_id": "worker-a",
		"status":    "healthy",
	}, 1)
	assertGaugeValue(t, metricMap["dagu_worker_health_status"], map[string]string{
		"worker_id": "worker-a",
		"status":    "warning",
	}, 0)
	assertGaugeValue(t, metricMap["dagu_worker_pollers"], map[string]string{
		"worker_id": "worker-a",
		"state":     "total",
	}, 4)
	assertGaugeValue(t, metricMap["dagu_worker_pollers"], map[string]string{
		"worker_id": "worker-a",
		"state":     "busy",
	}, 2)
	assertGaugeValue(t, metricMap["dagu_worker_pollers"], map[string]string{
		"worker_id": "worker-a",
		"state":     "idle",
	}, 2)
	assertGaugeValue(t, metricMap["dagu_worker_running_tasks"], map[string]string{
		"worker_id": "worker-a",
	}, 2)
	assertGaugeAtLeast(t, metricMap["dagu_worker_oldest_running_task_age_seconds"], map[string]string{
		"worker_id": "worker-a",
	}, 119)
}

func TestCollector_Collect_WithWorkerInfoLabels(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	now := time.Now().UTC()
	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, nil)
	collector.now = func() time.Time { return now }
	collector.SetWorkerHeartbeatStore(&mockWorkerHeartbeatStore{
		records: []dispatch.WorkerHeartbeatRecord{
			{
				WorkerID: "worker-a",
				Labels: map[string]string{
					"pool-name": "gpu",
					"status":    "spot",
					"9zone":     "a",
					"a-b":       "one",
					"a b":       "two",
					"a_b":       "three",
				},
				LastHeartbeatAt: now.UnixMilli(),
			},
		},
	})

	registry := prometheus.NewRegistry()
	registry.MustRegister(collector)

	metrics, err := registry.Gather()
	require.NoError(t, err)
	metricMap := metricFamilyMap(metrics)

	for name, value := range map[string]string{
		"pool-name": "gpu",
		"status":    "spot",
		"9zone":     "a",
		"a-b":       "one",
		"a b":       "two",
		"a_b":       "three",
	} {
		assertGaugeValue(t, metricMap["dagu_worker_info"], map[string]string{
			"worker_id":   "worker-a",
			"label_name":  name,
			"label_value": value,
		}, 1)
	}
	assertGaugeValue(t, metricMap["dagu_worker_running_tasks"], map[string]string{
		"worker_id": "worker-a",
	}, 0)
}

func TestCollector_Collect_WithErrors(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{},
		[]string{},
		assert.AnError,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus(nil), assert.AnError)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData(nil), assert.AnError)

	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, nil)

	ch := make(chan prometheus.Metric, 100)
	collector.Collect(ch)
	close(ch)

	metricsCount := 0
	for range ch {
		metricsCount++
	}
	assert.Greater(t, metricsCount, 0)
}

// sharedItem is a run of the namespace with the ID namespaceID that waits in
// a queue every namespace shares.
type sharedItem struct {
	namespaceID string
	dagRun      ir.DAGRunRef
}

func (i sharedItem) ID() string                   { return i.dagRun.ID }
func (i sharedItem) Data() (*ir.DAGRunRef, error) { return &i.dagRun, nil }
func (i sharedItem) NamespaceID() string          { return i.namespaceID }

// A store that fails leaves out the metrics it gives and every total that
// they are part of, so that no total reads as a drop. The other namespaces
// keep their series, and the scrape succeeds.
func TestCollector_NamespaceFailure(t *testing.T) {
	complete := map[string]float64{
		`dagu_dags_total`:                                                                 3,
		`dagu_dag_runs_currently_running`:                                                 0,
		`dagu_dag_runs_total{status="succeeded"}`:                                         3,
		`dagu_dag_runs_currently_running_by_dag{dag="etl",namespace="sales"}`:             0,
		`dagu_dag_runs_currently_running_by_dag{dag="report",namespace="billing"}`:        0,
		`dagu_dag_runs_total_by_dag{dag="etl",namespace="sales",status="succeeded"}`:      2,
		`dagu_dag_runs_total_by_dag{dag="report",namespace="billing",status="succeeded"}`: 1,
		`dagu_dag_runs_queued_total`:                                                      2,
		`dagu_dag_runs_queued_by_dag{dag="etl",namespace="sales"}`:                        1,
		`dagu_dag_runs_queued_by_dag{dag="report",namespace="billing"}`:                   1,
	}
	salesRuns := []string{
		`dagu_dag_runs_currently_running`,
		`dagu_dag_runs_total{status="succeeded"}`,
		`dagu_dag_runs_currently_running_by_dag{dag="etl",namespace="sales"}`,
		`dagu_dag_runs_total_by_dag{dag="etl",namespace="sales",status="succeeded"}`,
	}
	for _, tc := range []struct {
		name    string
		failing string
		leftOut []string
	}{
		{name: "NoFailure"},
		{name: "LibraryRuns", failing: "sales library runs", leftOut: salesRuns},
		{name: "DAGs", failing: "sales DAGs", leftOut: []string{`dagu_dags_total`}},
		{name: "OwnQueues", failing: "sales queues", leftOut: []string{
			`dagu_dag_runs_queued_total`,
			`dagu_dag_runs_queued_by_dag{dag="etl",namespace="sales"}`,
		}},
		{name: "SharedQueues", failing: "shared queues", leftOut: []string{
			`dagu_dag_runs_queued_total`,
			`dagu_dag_runs_queued_by_dag{dag="etl",namespace="sales"}`,
			`dagu_dag_runs_queued_by_dag{dag="report",namespace="billing"}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errOf := func(store string) error {
				if store == tc.failing {
					return assert.AnError
				}
				return nil
			}
			namespaces := func() []Namespace {
				return []Namespace{
					{
						Name: "sales", ID: "sales-id",
						DAGs: dagsOf(1, errOf("sales DAGs")),
						Runs: []*persis.DAGRunRepository{
							runsOf(nil, &ir.DAGRunStatus{Name: "etl", Status: ir.Succeeded}),
							runsOf(errOf("sales library runs"), &ir.DAGRunStatus{Name: "etl", Status: ir.Succeeded}),
						},
						Queues: queueOf(errOf("sales queues"), sharedItem{dagRun: ir.NewDAGRunRef("etl", "queued-1")}),
					},
					{
						Name: "billing", ID: "billing-id",
						DAGs:   dagsOf(2, nil),
						Runs:   []*persis.DAGRunRepository{runsOf(nil, &ir.DAGRunStatus{Name: "report", Status: ir.Succeeded})},
						Queues: queueOf(nil),
					},
				}
			}
			shared := queueOf(errOf("shared queues"),
				sharedItem{namespaceID: "billing-id", dagRun: ir.NewDAGRunRef("report", "queued-2")})
			want := maps.Clone(complete)
			for _, key := range tc.leftOut {
				delete(want, key)
			}

			assert.Equal(t, want, samples(t, NewCollector("1.0.0", namespaces, shared, nil), "dagu_dag"))
		})
	}
}

// dagsOf returns a DAG store that holds count DAGs, or fails with err.
func dagsOf(count int, err error) *mockDAGLister {
	dags := &mockDAGLister{}
	dags.On("List", mock.Anything, mock.Anything).Return(pagination.PaginatedResult[persis.DAGListItem]{TotalCount: count}, []string{}, err)
	return dags
}

// runsOf returns a run store that lists statuses, or fails with err.
func runsOf(err error, statuses ...*ir.DAGRunStatus) *persis.DAGRunRepository {
	runs := &mockDAGRunStore{}
	runs.On("ListStatuses", mock.Anything, mock.Anything).Return(statuses, err)
	return runs.repository()
}

// queueOf returns a queue store that holds items, or fails with err.
func queueOf(err error, items ...queue.QueuedItemData) *mockQueueStore {
	queues := &mockQueueStore{}
	queues.On("All", mock.Anything).Return(items, err)
	return queues
}

// samples gathers collector and returns the value of each gauge and counter
// sample whose name starts with prefix, keyed as name{labels}.
func samples(t *testing.T, collector prometheus.Collector, prefix string) map[string]float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(collector))
	families, err := registry.Gather()
	require.NoError(t, err)
	samples := make(map[string]float64)
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), prefix) {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := make([]string, 0, len(metric.GetLabel()))
			for _, pair := range metric.GetLabel() {
				labels = append(labels, fmt.Sprintf("%s=%q", pair.GetName(), pair.GetValue()))
			}
			key := family.GetName()
			if len(labels) > 0 {
				key += "{" + strings.Join(labels, ",") + "}"
			}
			switch {
			case metric.GetGauge() != nil:
				samples[key] = metric.GetGauge().GetValue()
			case metric.GetCounter() != nil:
				samples[key] = metric.GetCounter().GetValue()
			}
		}
	}
	return samples
}

// A namespace whose stores use up the scrape's deadline cannot make a running
// scheduler read as down, and no store call starts after the deadline. What
// it leaves unread is left out with its totals.
func TestCollector_SlowNamespace(t *testing.T) {
	slowRuns := &mockDAGRunStore{}
	slowRuns.On("ListStatuses", mock.Anything, mock.Anything).Return(nil, context.DeadlineExceeded).
		Run(func(args mock.Arguments) { <-args.Get(0).(context.Context).Done() })
	libraryRuns, nextRuns := &mockDAGRunStore{}, &mockDAGRunStore{}
	for _, runs := range []*mockDAGRunStore{libraryRuns, nextRuns} {
		runs.On("ListStatuses", mock.Anything, mock.Anything).Return(nil, nil)
	}
	dags, queues, nextDAGs, nextQueues := dagsOf(1, nil), queueOf(nil), dagsOf(1, nil), queueOf(nil)
	namespaces := func() []Namespace {
		return []Namespace{
			{Name: "slow", DAGs: dags, Runs: []*persis.DAGRunRepository{slowRuns.repository(), libraryRuns.repository()}, Queues: queues},
			{Name: "next", DAGs: nextDAGs, Runs: []*persis.DAGRunRepository{nextRuns.repository()}, Queues: nextQueues},
		}
	}
	collector := NewCollector("1.0.0", namespaces, nil, &activeUntilDeadline{})
	collector.timeout = 50 * time.Millisecond

	got := samples(t, collector, "dagu_")
	assert.Equal(t, float64(1), got["dagu_scheduler_running"])
	assert.NotContains(t, got, "dagu_dags_total")
	for _, store := range []*mock.Mock{&libraryRuns.Mock, &dags.Mock, &queues.Mock, &nextRuns.Mock, &nextDAGs.Mock, &nextQueues.Mock} {
		assert.Empty(t, store.Calls)
	}
}

// activeUntilDeadline reports one active scheduler until ctx is done, and
// ctx's error after, as the file registry does once its cache expires.
type activeUntilDeadline struct {
	mockServiceRegistry
}

func (*activeUntilDeadline) GetServiceMembers(ctx context.Context, _ serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusActive}}, nil
}

func TestNewRegistry(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	// Setup mocks
	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, nil)

	registry := NewRegistry(collector)
	assert.NotNil(t, registry)

	// Verify it can gather metrics without panic
	metrics, err := registry.Gather()
	assert.NoError(t, err)
	assert.Greater(t, len(metrics), 0)

	// Should include Go runtime metrics
	metricNames := make(map[string]bool)
	for _, m := range metrics {
		metricNames[*m.Name] = true
	}
	assert.True(t, metricNames["go_goroutines"]) // Example Go metric
}

func TestCollector_SchedulerStatus(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}

	// Set up default mock responses
	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{Items: []persis.DAGListItem{}, TotalCount: 0},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	t.Run("ActiveScheduler", func(t *testing.T) {
		serviceRegistry := &mockServiceRegistry{}
		serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return(
			[]serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusActive}},
			nil,
		).Maybe()

		collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)

		ch := make(chan prometheus.Metric, 100)
		collector.Collect(ch)
		close(ch)

		// Check scheduler_running metric is 1
		schedulerRunningFound := false
		for metric := range ch {
			dto := &dto.Metric{}
			_ = metric.Write(dto)
			if strings.Contains(metric.Desc().String(), "scheduler_running") {
				schedulerRunningFound = true
				assert.Equal(t, float64(1), dto.Gauge.GetValue())
			}
		}
		assert.True(t, schedulerRunningFound, "scheduler_running metric not found")
	})

	t.Run("InactiveScheduler", func(t *testing.T) {
		serviceRegistry := &mockServiceRegistry{}
		serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return(
			[]serviceregistry.HostInfo{{Host: "localhost", Status: serviceregistry.ServiceStatusInactive}},
			nil,
		).Maybe()

		collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)

		ch := make(chan prometheus.Metric, 100)
		collector.Collect(ch)
		close(ch)

		// Check scheduler_running metric is 0
		schedulerRunningFound := false
		for metric := range ch {
			dto := &dto.Metric{}
			_ = metric.Write(dto)
			if strings.Contains(metric.Desc().String(), "scheduler_running") {
				schedulerRunningFound = true
				assert.Equal(t, float64(0), dto.Gauge.GetValue())
			}
		}
		assert.True(t, schedulerRunningFound, "scheduler_running metric not found")
	})

	t.Run("NoSchedulerInstances", func(t *testing.T) {
		serviceRegistry := &mockServiceRegistry{}
		serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return(
			[]serviceregistry.HostInfo{},
			nil,
		).Maybe()

		collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)

		ch := make(chan prometheus.Metric, 100)
		collector.Collect(ch)
		close(ch)

		// Check scheduler_running metric is 0
		schedulerRunningFound := false
		for metric := range ch {
			dto := &dto.Metric{}
			_ = metric.Write(dto)
			if strings.Contains(metric.Desc().String(), "scheduler_running") {
				schedulerRunningFound = true
				assert.Equal(t, float64(0), dto.Gauge.GetValue())
			}
		}
		assert.True(t, schedulerRunningFound, "scheduler_running metric not found")
	})
}

func metricFamilyMap(metrics []*dto.MetricFamily) map[string]*dto.MetricFamily {
	result := make(map[string]*dto.MetricFamily, len(metrics))
	for _, metric := range metrics {
		result[metric.GetName()] = metric
	}
	return result
}

func assertGaugeValue(t *testing.T, family *dto.MetricFamily, labels map[string]string, expected float64) {
	t.Helper()
	metric := findMetric(t, family, labels)
	require.NotNil(t, metric.Gauge)
	assert.InDelta(t, expected, metric.Gauge.GetValue(), 0.001)
}

func assertGaugeAtLeast(t *testing.T, family *dto.MetricFamily, labels map[string]string, expectedMin float64) {
	t.Helper()
	metric := findMetric(t, family, labels)
	require.NotNil(t, metric.Gauge)
	assert.GreaterOrEqual(t, metric.Gauge.GetValue(), expectedMin)
}

func findMetric(t *testing.T, family *dto.MetricFamily, labels map[string]string) *dto.Metric {
	t.Helper()
	require.NotNil(t, family)
	for _, metric := range family.GetMetric() {
		if metricLabelsMatch(metric, labels) {
			return metric
		}
	}
	require.Failf(t, "metric not found", "metric %s with labels %v not found", family.GetName(), labels)
	return nil
}

func metricLabelsMatch(metric *dto.Metric, expected map[string]string) bool {
	actual := make(map[string]string, len(metric.GetLabel()))
	for _, label := range metric.GetLabel() {
		actual[label.GetName()] = label.GetValue()
	}
	if len(actual) != len(expected) {
		return false
	}
	for name, value := range expected {
		if actual[name] != value {
			return false
		}
	}
	return true
}

// One instance holds the lock while the others wait, so an operator can see
// that a standby is ready before it is needed.
func TestCollector_SchedulerInstances(t *testing.T) {
	dagRepository := &mockDAGLister{}
	dagRunRepository := &mockDAGRunStore{}
	queueStore := &mockQueueStore{}
	dagRepository.On("List", mock.Anything, mock.Anything).Return(
		pagination.PaginatedResult[persis.DAGListItem]{Items: []persis.DAGListItem{}, TotalCount: 0},
		[]string{},
		nil,
	)
	dagRunRepository.On("ListStatuses", mock.Anything, mock.Anything).Return([]*ir.DAGRunStatus{}, nil)
	queueStore.On("All", mock.Anything).Return([]queue.QueuedItemData{}, nil)

	collect := func(t *testing.T, members []serviceregistry.HostInfo) map[string]float64 {
		t.Helper()
		serviceRegistry := &mockServiceRegistry{}
		serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameScheduler).Return(members, nil).Maybe()
		serviceRegistry.On("GetServiceMembers", mock.Anything, serviceregistry.ServiceNameCoordinator).Return([]serviceregistry.HostInfo{}, nil).Maybe()

		collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)
		registry := prometheus.NewRegistry()
		require.NoError(t, registry.Register(collector))
		families, err := registry.Gather()
		require.NoError(t, err)

		got := map[string]float64{}
		for _, family := range families {
			if family.GetName() != "dagu_scheduler_instances" {
				continue
			}
			for _, metric := range family.GetMetric() {
				require.Len(t, metric.GetLabel(), 1)
				got[metric.GetLabel()[0].GetValue()] = metric.GetGauge().GetValue()
			}
		}
		return got
	}

	t.Run("active and standby", func(t *testing.T) {
		got := collect(t, []serviceregistry.HostInfo{
			{Host: "a", Status: serviceregistry.ServiceStatusActive},
			{Host: "b", Status: serviceregistry.ServiceStatusInactive},
			{Host: "c", Status: serviceregistry.ServiceStatusInactive},
		})
		assert.Equal(t, map[string]float64{"active": 1, "standby": 2}, got)
	})

	t.Run("none", func(t *testing.T) {
		assert.Equal(t, map[string]float64{"active": 0, "standby": 0}, collect(t, nil))
	})

	// An unreadable registry says nothing about the standby, so no count is
	// reported rather than a count of zero.
	t.Run("lookup error", func(t *testing.T) {
		serviceRegistry := &mockServiceRegistry{}
		serviceRegistry.On("GetServiceMembers", mock.Anything, mock.Anything).Return([]serviceregistry.HostInfo(nil), errors.New("unreadable"))

		collector := NewCollector("1.0.0", defaultNamespace(dagRepository, dagRunRepository.repository(), queueStore), nil, serviceRegistry)
		registry := prometheus.NewRegistry()
		require.NoError(t, registry.Register(collector))
		families, err := registry.Gather()
		require.NoError(t, err)
		for _, family := range families {
			assert.NotEqual(t, "dagu_scheduler_instances", family.GetName())
		}
	})
}
