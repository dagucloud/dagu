// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/pagination"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

// Histogram bucket definitions
var (
	// dagRunDurationBuckets defines buckets for DAG run duration (workflow-appropriate timescales)
	dagRunDurationBuckets = []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600}

	// queueWaitBuckets defines buckets for queue wait time (shorter timescales)
	queueWaitBuckets = []float64{1, 5, 10, 30, 60, 120, 300, 600}
)

const (
	schedulerStatusActive  = "active"
	schedulerStatusStandby = "standby"
)

// Collector implements prometheus.Collector interface
var _ prometheus.Collector = (*Collector)(nil)

type Collector struct {
	startTime            time.Time
	version              string
	namespaces           func() []Namespace
	sharedQueues         queueLister
	serviceRegistry      serviceregistry.ServiceRegistry
	workerHeartbeatStore dispatch.WorkerHeartbeatStore
	caches               []fileutil.CacheMetrics
	now                  func() time.Time
	// timeout bounds the reads of one scrape.
	timeout time.Duration

	// Metric descriptors (aggregate - backward compatible)
	infoDesc               *prometheus.Desc
	uptimeDesc             *prometheus.Desc
	dagRunsCurrentlyDesc   *prometheus.Desc
	dagRunsQueuedDesc      *prometheus.Desc
	dagRunsTotalDesc       *prometheus.Desc
	dagsTotalDesc          *prometheus.Desc
	schedulerRunningDesc   *prometheus.Desc
	schedulerInstancesDesc *prometheus.Desc
	workersRegisteredDesc  *prometheus.Desc
	workerInfoDesc         *prometheus.Desc

	// Metric descriptors (per-DAG)
	dagRunsCurrentlyByDAGDesc *prometheus.Desc
	dagRunsQueuedByDAGDesc    *prometheus.Desc
	dagRunsTotalByDAGDesc     *prometheus.Desc
	dagRunDurationDesc        *prometheus.Desc
	queueWaitTimeDesc         *prometheus.Desc

	// Metric descriptors (per-worker)
	workerHeartbeatTimestampDesc   *prometheus.Desc
	workerHealthStatusDesc         *prometheus.Desc
	workerPollersDesc              *prometheus.Desc
	workerRunningTasksDesc         *prometheus.Desc
	workerOldestRunningTaskAgeDesc *prometheus.Desc

	// Cache metrics
	cacheEntriesDesc *prometheus.Desc

	mu sync.RWMutex
}

// Namespace holds the stores of one namespace that a scrape reads.
type Namespace struct {
	// Name is the value of the namespace label of the namespace's series.
	Name string
	// ID is the namespace's ID as queue.NamespaceItem reports it.
	ID   string
	DAGs dagLister
	// Runs lists the runs of the namespace's DAGs and of the library DAGs
	// that run in it.
	Runs []*persis.DAGRunRepository
	// Queues holds the namespace's own queues, without the queues that every
	// namespace shares.
	Queues queueLister
}

type dagLister interface {
	List(context.Context, persis.DAGListOptions) (pagination.PaginatedResult[persis.DAGListItem], []string, error)
}

type queueLister interface {
	All(context.Context) ([]queue.QueuedItemData, error)
}

// NewCollector creates a new metrics collector. Each scrape reports the
// namespaces that namespaces returns, which must read no file, and their runs
// that wait in sharedQueues, the queues that every namespace shares.
// sharedQueues may be nil.
func NewCollector(
	version string,
	namespaces func() []Namespace,
	sharedQueues queueLister,
	serviceRegistry serviceregistry.ServiceRegistry,
) *Collector {
	return &Collector{
		startTime:       time.Now(),
		version:         version,
		namespaces:      namespaces,
		sharedQueues:    sharedQueues,
		serviceRegistry: serviceRegistry,
		now:             func() time.Time { return time.Now().UTC() },
		timeout:         5 * time.Second,

		// Initialize metric descriptors
		infoDesc: prometheus.NewDesc(
			"dagu_info",
			"Dagu build information",
			[]string{"version", "go_version"},
			nil,
		),
		uptimeDesc: prometheus.NewDesc(
			"dagu_uptime_seconds",
			"Time since server start",
			nil,
			nil,
		),
		dagRunsCurrentlyDesc: prometheus.NewDesc(
			"dagu_dag_runs_currently_running",
			"Number of currently running DAG runs",
			nil,
			nil,
		),
		dagRunsQueuedDesc: prometheus.NewDesc(
			"dagu_dag_runs_queued_total",
			"Total number of DAG runs in queue",
			nil,
			nil,
		),
		dagRunsTotalDesc: prometheus.NewDesc(
			"dagu_dag_runs_total",
			"Total number of DAG runs by status (today)",
			[]string{"status"},
			nil,
		),
		dagsTotalDesc: prometheus.NewDesc(
			"dagu_dags_total",
			"Total number of DAGs",
			nil,
			nil,
		),
		schedulerRunningDesc: prometheus.NewDesc(
			"dagu_scheduler_running",
			"Whether the scheduler is running",
			nil,
			nil,
		),
		schedulerInstancesDesc: prometheus.NewDesc(
			"dagu_scheduler_instances",
			"Number of scheduler instances by status",
			[]string{"status"},
			nil,
		),
		workersRegisteredDesc: prometheus.NewDesc(
			"dagu_workers_registered",
			"Number of workers registered via heartbeat",
			nil,
			nil,
		),
		workerInfoDesc: prometheus.NewDesc(
			"dagu_worker_info",
			"Worker label reported by heartbeat as key/value metadata",
			[]string{"worker_id", "label_name", "label_value"},
			nil,
		),

		// Per-DAG metric descriptors
		dagRunsCurrentlyByDAGDesc: prometheus.NewDesc(
			"dagu_dag_runs_currently_running_by_dag",
			"Number of currently running DAG runs per namespace and DAG",
			[]string{"namespace", "dag"},
			nil,
		),
		dagRunsQueuedByDAGDesc: prometheus.NewDesc(
			"dagu_dag_runs_queued_by_dag",
			"Number of queued DAG runs per namespace and DAG",
			[]string{"namespace", "dag"},
			nil,
		),
		dagRunsTotalByDAGDesc: prometheus.NewDesc(
			"dagu_dag_runs_total_by_dag",
			"Total number of DAG runs by namespace, DAG, and status (today)",
			[]string{"namespace", "dag", "status"},
			nil,
		),
		dagRunDurationDesc: prometheus.NewDesc(
			"dagu_dag_run_duration_seconds",
			"Duration of completed DAG runs in seconds",
			[]string{"namespace", "dag"},
			nil,
		),
		queueWaitTimeDesc: prometheus.NewDesc(
			"dagu_queue_wait_seconds",
			"Time spent waiting in queue before execution starts",
			[]string{"namespace", "dag"},
			nil,
		),

		// Per-worker metric descriptors
		workerHeartbeatTimestampDesc: prometheus.NewDesc(
			"dagu_worker_heartbeat_timestamp_seconds",
			"Unix timestamp of the worker's last heartbeat",
			[]string{"worker_id"},
			nil,
		),
		workerHealthStatusDesc: prometheus.NewDesc(
			"dagu_worker_health_status",
			"Worker health status as a one-hot gauge",
			[]string{"worker_id", "status"},
			nil,
		),
		workerPollersDesc: prometheus.NewDesc(
			"dagu_worker_pollers",
			"Number of worker pollers by state",
			[]string{"worker_id", "state"},
			nil,
		),
		workerRunningTasksDesc: prometheus.NewDesc(
			"dagu_worker_running_tasks",
			"Number of tasks currently running on the worker",
			[]string{"worker_id"},
			nil,
		),
		workerOldestRunningTaskAgeDesc: prometheus.NewDesc(
			"dagu_worker_oldest_running_task_age_seconds",
			"Age of the oldest task currently running on the worker",
			[]string{"worker_id"},
			nil,
		),

		// Cache metrics
		cacheEntriesDesc: prometheus.NewDesc(
			"dagu_cache_entries_total",
			"Number of entries in cache",
			[]string{"cache"},
			nil,
		),
	}
}

// SetWorkerHeartbeatStore sets the worker heartbeat store used for worker metrics.
func (c *Collector) SetWorkerHeartbeatStore(store dispatch.WorkerHeartbeatStore) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workerHeartbeatStore = store
}

// RegisterCache adds a cache to be monitored for metrics
func (c *Collector) RegisterCache(cache fileutil.CacheMetrics) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.caches = append(c.caches, cache)
}

// Describe implements prometheus.Collector
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	// Aggregate metrics (backward compatible)
	ch <- c.infoDesc
	ch <- c.uptimeDesc
	ch <- c.dagRunsCurrentlyDesc
	ch <- c.dagRunsQueuedDesc
	ch <- c.dagRunsTotalDesc
	ch <- c.dagsTotalDesc
	ch <- c.schedulerRunningDesc
	ch <- c.schedulerInstancesDesc
	ch <- c.workersRegisteredDesc
	ch <- c.workerInfoDesc

	// Per-DAG metrics
	ch <- c.dagRunsCurrentlyByDAGDesc
	ch <- c.dagRunsQueuedByDAGDesc
	ch <- c.dagRunsTotalByDAGDesc
	ch <- c.dagRunDurationDesc
	ch <- c.queueWaitTimeDesc

	// Per-worker metrics
	ch <- c.workerHeartbeatTimestampDesc
	ch <- c.workerHealthStatusDesc
	ch <- c.workerPollersDesc
	ch <- c.workerRunningTasksDesc
	ch <- c.workerOldestRunningTaskAgeDesc

	// Cache metrics
	ch <- c.cacheEntriesDesc
}

// Collect implements prometheus.Collector
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// Create a context with timeout for metrics collection
	// This prevents metrics collection from hanging indefinitely
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	// System info
	ch <- prometheus.MustNewConstMetric(
		c.infoDesc,
		prometheus.GaugeValue,
		1,
		c.version,
		runtime.Version(),
	)

	// Uptime
	ch <- prometheus.MustNewConstMetric(
		c.uptimeDesc,
		prometheus.GaugeValue,
		time.Since(c.startTime).Seconds(),
	)

	// Scheduler status
	schedulerRunning := float64(0)
	if c.serviceRegistry != nil {
		members, err := c.serviceRegistry.GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
		if err == nil {
			var activeSchedulers, standbySchedulers float64
			for _, member := range members {
				switch member.Status {
				case serviceregistry.ServiceStatusActive:
					schedulerRunning = 1
					activeSchedulers++
				case serviceregistry.ServiceStatusInactive:
					standbySchedulers++
				case serviceregistry.ServiceStatusUnknown:
				}
			}
			ch <- prometheus.MustNewConstMetric(c.schedulerInstancesDesc, prometheus.GaugeValue, activeSchedulers, schedulerStatusActive)
			ch <- prometheus.MustNewConstMetric(c.schedulerInstancesDesc, prometheus.GaugeValue, standbySchedulers, schedulerStatusStandby)
		}
	}
	ch <- prometheus.MustNewConstMetric(
		c.schedulerRunningDesc,
		prometheus.GaugeValue,
		schedulerRunning,
	)

	c.collectWorkerMetrics(ctx, ch)

	// The namespaces are read last, so that slow storage cannot use up the
	// deadline and make a running scheduler read as down.
	c.collectNamespaceMetrics(ctx, ch)

	// Collect cache metrics
	c.collectCacheMetrics(ch)
}

func (c *Collector) collectCacheMetrics(ch chan<- prometheus.Metric) {
	for _, cache := range c.caches {
		ch <- prometheus.MustNewConstMetric(
			c.cacheEntriesDesc,
			prometheus.GaugeValue,
			float64(cache.Size()),
			cache.Name(),
		)
	}
}

// namespaceTotals sums the metrics of the namespaces that a scrape read.
type namespaceTotals struct {
	statusCounts map[string]float64
	running      float64
	dags         float64
	queued       float64
	// runsPartial, dagsPartial, and queuedPartial report that some
	// namespace's part of the total of runs, of DAGs, or of queued runs is
	// missing.
	runsPartial   bool
	dagsPartial   bool
	queuedPartial bool
}

// collectNamespaceMetrics reports the DAGs, runs, and queued runs of each
// namespace, one after another, and their totals over every namespace. No
// store call starts once the scrape's deadline has passed. What the stores
// of a namespace fail to give, or leave unread, is left out with every total
// it is part of, and is logged with the namespace that took longest. The
// other namespaces still count.
func (c *Collector) collectNamespaceMetrics(ctx context.Context, ch chan<- prometheus.Metric) {
	shared, sharedRead := c.sharedQueueItems(ctx)
	totals := namespaceTotals{statusCounts: make(map[string]float64), queuedPartial: !sharedRead}
	var (
		leftOut  []string
		firstErr error
		slowest  string
		longest  time.Duration
	)
	for _, ns := range c.namespaces() {
		started := time.Now()
		err := c.collectNamespace(ctx, ch, ns, shared[ns.ID], sharedRead, &totals)
		if took := time.Since(started); took > longest {
			slowest, longest = ns.Name, took
		}
		if err != nil {
			leftOut = append(leftOut, ns.Name)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(leftOut) > 0 {
		logger.Warn(ctx, "Failed to read some namespaces for metrics; the metrics and totals that need them are left out",
			slog.Any("namespaces", leftOut),
			slog.String("slowest_namespace", slowest),
			slog.Duration("slowest_duration", longest),
			tag.Error(firstErr))
	}
	c.emitNamespaceTotals(ch, totals)
}

// sharedQueueItems returns the items of the queues that every namespace
// shares, by the ID of the namespace that each item records, and whether
// they were read.
func (c *Collector) sharedQueueItems(ctx context.Context) (map[string][]queue.QueuedItemData, bool) {
	if c.sharedQueues == nil {
		return nil, true
	}
	var items []queue.QueuedItemData
	err := ctx.Err()
	if err == nil {
		items, err = c.sharedQueues.All(ctx)
	}
	if err != nil {
		logger.Warn(ctx, "Failed to list the queues that every namespace shares for metrics", tag.Error(err))
		return nil, false
	}
	byNamespace := make(map[string][]queue.QueuedItemData)
	for _, item := range items {
		var id string
		if owned, ok := item.(queue.NamespaceItem); ok {
			id = owned.NamespaceID()
		}
		byNamespace[id] = append(byNamespace[id], item)
	}
	return byNamespace, true
}

// collectNamespace reports the DAGs, runs, and queued runs of ns, given its
// items in the queues that every namespace shares when sharedRead, and adds
// them to totals. A store that fails leaves out the metrics it gives and
// marks their total partial, and its error is returned. Without the shared
// queues, the queued runs of ns are partial and are not read.
func (c *Collector) collectNamespace(
	ctx context.Context,
	ch chan<- prometheus.Metric,
	ns Namespace,
	shared []queue.QueuedItemData,
	sharedRead bool,
	totals *namespaceTotals,
) error {
	runsErr := c.collectDAGRunMetrics(ctx, ch, ns, totals)
	dagsErr := c.collectDAGMetrics(ctx, ns, totals)
	var queuesErr error
	if sharedRead {
		queuesErr = c.collectQueueMetrics(ctx, ch, ns, shared, totals)
	}
	totals.runsPartial = totals.runsPartial || runsErr != nil
	totals.dagsPartial = totals.dagsPartial || dagsErr != nil
	totals.queuedPartial = totals.queuedPartial || queuesErr != nil
	return errors.Join(runsErr, dagsErr, queuesErr)
}

// collectDAGRunMetrics reports the runs of ns per DAG. A library DAG and a
// DAG of the namespace that share a name share its series. When a run store
// fails, ns reports no run, since its counters would drop.
func (c *Collector) collectDAGRunMetrics(ctx context.Context, ch chan<- prometheus.Metric, ns Namespace, totals *namespaceTotals) error {
	// Get all DAG run statuses
	// NOTE: ListStatuses by default returns only today's data (from midnight),
	// at most 1000 runs of each repository
	var statuses []*ir.DAGRunStatus
	for _, runs := range ns.Runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		listed, err := runs.ListStatuses(ctx, persis.DAGRunListOptions{})
		if err != nil {
			return err
		}
		statuses = append(statuses, listed...)
	}

	// Per-DAG aggregations
	type dagMetrics struct {
		running      float64
		statusCounts map[string]float64
		durations    []float64
		queueWaits   []float64
	}
	perDAG := make(map[string]*dagMetrics)

	for _, st := range statuses {
		dagName := st.Name
		if _, ok := perDAG[dagName]; !ok {
			perDAG[dagName] = &dagMetrics{
				statusCounts: make(map[string]float64),
			}
		}
		dm := perDAG[dagName]

		statusLabel := st.Status.String()
		totals.statusCounts[statusLabel]++
		dm.statusCounts[statusLabel]++

		if st.Status == ir.Running {
			totals.running++
			dm.running++
		}

		// Collect duration for completed runs
		if isCompletedStatus(st.Status) {
			if duration := calculateDuration(st.StartedAt, st.FinishedAt); duration > 0 {
				dm.durations = append(dm.durations, duration)
			}
		}

		// Collect queue wait time
		if st.QueuedAt != "" && st.StartedAt != "" {
			if waitTime := calculateDuration(st.QueuedAt, st.StartedAt); waitTime > 0 {
				dm.queueWaits = append(dm.queueWaits, waitTime)
			}
		}
	}

	// Emit per-DAG metrics
	for dagName, dm := range perDAG {
		// Currently running per DAG
		ch <- prometheus.MustNewConstMetric(
			c.dagRunsCurrentlyByDAGDesc,
			prometheus.GaugeValue,
			dm.running,
			ns.Name,
			dagName,
		)

		// Status counts per DAG
		for status, count := range dm.statusCounts {
			ch <- prometheus.MustNewConstMetric(
				c.dagRunsTotalByDAGDesc,
				prometheus.CounterValue,
				count,
				ns.Name,
				dagName,
				status,
			)
		}

		// Duration histogram per DAG
		emitHistogram(ch, c.dagRunDurationDesc, dm.durations, dagRunDurationBuckets, ns.Name, dagName)

		// Queue wait time histogram per DAG
		emitHistogram(ch, c.queueWaitTimeDesc, dm.queueWaits, queueWaitBuckets, ns.Name, dagName)
	}
	return nil
}

func (c *Collector) collectDAGMetrics(ctx context.Context, ns Namespace, totals *namespaceTotals) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Get all DAGs using List with empty options to get all
	result, _, err := ns.DAGs.List(ctx, persis.DAGListOptions{})
	if err != nil {
		return err
	}
	totals.dags += float64(result.TotalCount)
	return nil
}

// collectQueueMetrics reports per DAG the runs of ns that wait in its own
// queues and, given as shared, in the queues that every namespace shares.
func (c *Collector) collectQueueMetrics(
	ctx context.Context,
	ch chan<- prometheus.Metric,
	ns Namespace,
	shared []queue.QueuedItemData,
	totals *namespaceTotals,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	items, err := ns.Queues.All(ctx)
	if err != nil {
		return err
	}
	items = append(items, shared...)
	totals.queued += float64(len(items))

	// Aggregate per-DAG queue counts
	perDAGQueue := make(map[string]float64)
	for _, item := range items {
		if item == nil {
			continue
		}
		data, err := item.Data()
		if err != nil || data == nil {
			continue
		}
		perDAGQueue[data.Name]++
	}

	// Emit per-DAG queue metrics
	for dagName, count := range perDAGQueue {
		ch <- prometheus.MustNewConstMetric(
			c.dagRunsQueuedByDAGDesc,
			prometheus.GaugeValue,
			count,
			ns.Name,
			dagName,
		)
	}
	return nil
}

// emitNamespaceTotals reports each total that every namespace gave its part
// of. A partial total is left out, since it reads as a drop, and a drop of a
// counter as a reset.
func (c *Collector) emitNamespaceTotals(ch chan<- prometheus.Metric, totals namespaceTotals) {
	if !totals.runsPartial {
		ch <- prometheus.MustNewConstMetric(
			c.dagRunsCurrentlyDesc,
			prometheus.GaugeValue,
			totals.running,
		)
		for status, count := range totals.statusCounts {
			ch <- prometheus.MustNewConstMetric(
				c.dagRunsTotalDesc,
				prometheus.CounterValue,
				count,
				status,
			)
		}
	}
	if !totals.dagsPartial {
		ch <- prometheus.MustNewConstMetric(
			c.dagsTotalDesc,
			prometheus.GaugeValue,
			totals.dags,
		)
	}
	if !totals.queuedPartial {
		ch <- prometheus.MustNewConstMetric(
			c.dagRunsQueuedDesc,
			prometheus.GaugeValue,
			totals.queued,
		)
	}
}

func (c *Collector) collectWorkerMetrics(ctx context.Context, ch chan<- prometheus.Metric) {
	if c.workerHeartbeatStore == nil {
		ch <- prometheus.MustNewConstMetric(
			c.workersRegisteredDesc,
			prometheus.GaugeValue,
			0,
		)
		return
	}

	records, err := c.workerHeartbeatStore.List(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to list worker heartbeats for metrics", tag.Error(err))
		ch <- prometheus.MustNewConstMetric(
			c.workersRegisteredDesc,
			prometheus.GaugeValue,
			0,
		)
		return
	}

	sort.Slice(records, func(i, j int) bool {
		return records[i].WorkerID < records[j].WorkerID
	})

	ch <- prometheus.MustNewConstMetric(
		c.workersRegisteredDesc,
		prometheus.GaugeValue,
		float64(len(records)),
	)

	now := c.now()

	for _, record := range records {
		c.collectWorkerRecordMetrics(ch, record, now)
	}
}

func (c *Collector) collectWorkerRecordMetrics(
	ch chan<- prometheus.Metric,
	record dispatch.WorkerHeartbeatRecord,
	now time.Time,
) {
	c.collectWorkerInfoMetrics(ch, record)

	lastHeartbeat := record.LastHeartbeatTime()
	lastHeartbeatSeconds := float64(record.LastHeartbeatAt) / 1000

	ch <- prometheus.MustNewConstMetric(
		c.workerHeartbeatTimestampDesc,
		prometheus.GaugeValue,
		lastHeartbeatSeconds,
		record.WorkerID,
	)

	health := workerHealthStatus(now.Sub(lastHeartbeat))
	for _, status := range []string{"healthy", "warning", "unhealthy"} {
		value := float64(0)
		if status == health {
			value = 1
		}
		ch <- prometheus.MustNewConstMetric(
			c.workerHealthStatusDesc,
			prometheus.GaugeValue,
			value,
			record.WorkerID,
			status,
		)
	}

	stats := workerStats(record, now)
	idlePollers := stats.totalPollers - stats.busyPollers
	if idlePollers < 0 {
		idlePollers = 0
	}
	for _, item := range []struct {
		state string
		value float64
	}{
		{state: "total", value: stats.totalPollers},
		{state: "busy", value: stats.busyPollers},
		{state: "idle", value: idlePollers},
	} {
		ch <- prometheus.MustNewConstMetric(
			c.workerPollersDesc,
			prometheus.GaugeValue,
			item.value,
			record.WorkerID,
			item.state,
		)
	}

	ch <- prometheus.MustNewConstMetric(
		c.workerRunningTasksDesc,
		prometheus.GaugeValue,
		stats.runningTasks,
		record.WorkerID,
	)

	ch <- prometheus.MustNewConstMetric(
		c.workerOldestRunningTaskAgeDesc,
		prometheus.GaugeValue,
		stats.oldestRunningTaskAge,
		record.WorkerID,
	)
}

func (c *Collector) collectWorkerInfoMetrics(ch chan<- prometheus.Metric, record dispatch.WorkerHeartbeatRecord) {
	keys := make([]string, 0, len(record.Labels))
	for key := range record.Labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		ch <- prometheus.MustNewConstMetric(
			c.workerInfoDesc,
			prometheus.GaugeValue,
			1,
			record.WorkerID,
			key,
			record.Labels[key],
		)
	}
}

type workerStatsSnapshot struct {
	totalPollers         float64
	busyPollers          float64
	runningTasks         float64
	oldestRunningTaskAge float64
}

func workerHealthStatus(sinceLastHeartbeat time.Duration) string {
	const (
		healthyThreshold = 5 * time.Second
		warningThreshold = 15 * time.Second
	)

	switch {
	case sinceLastHeartbeat < healthyThreshold:
		return "healthy"
	case sinceLastHeartbeat < warningThreshold:
		return "warning"
	default:
		return "unhealthy"
	}
}

func workerStats(record dispatch.WorkerHeartbeatRecord, now time.Time) workerStatsSnapshot {
	if record.Stats == nil {
		return workerStatsSnapshot{}
	}

	stats := workerStatsSnapshot{
		totalPollers: float64(record.Stats.TotalPollers),
		busyPollers:  float64(record.Stats.BusyPollers),
		runningTasks: float64(len(record.Stats.RunningTasks)),
	}

	for _, task := range record.Stats.RunningTasks {
		if task == nil || task.StartedAt <= 0 {
			continue
		}
		age := now.Sub(time.Unix(task.StartedAt, 0)).Seconds()
		if age > stats.oldestRunningTaskAge {
			stats.oldestRunningTaskAge = age
		}
	}
	return stats
}

// isCompletedStatus returns true if the status represents a terminal state
func isCompletedStatus(s ir.Status) bool {
	switch s {
	case ir.Succeeded, ir.Failed, ir.Aborted, ir.PartiallySucceeded, ir.Rejected:
		return true
	case ir.NotStarted, ir.Running, ir.Queued, ir.Waiting:
		return false
	}
	return false
}

// calculateDuration computes the duration in seconds between two RFC3339 time strings
func calculateDuration(start, end string) float64 {
	if start == "" || end == "" {
		return 0
	}
	startTime, err := stringutil.ParseTime(start)
	if err != nil || startTime.IsZero() {
		return 0
	}
	endTime, err := stringutil.ParseTime(end)
	if err != nil || endTime.IsZero() {
		return 0
	}
	duration := endTime.Sub(startTime).Seconds()
	if duration < 0 {
		return 0
	}
	return duration
}

// emitHistogram creates and sends a histogram metric from observed values
func emitHistogram(
	ch chan<- prometheus.Metric,
	desc *prometheus.Desc,
	observations []float64,
	buckets []float64,
	labelValues ...string,
) {
	if len(observations) == 0 {
		return
	}

	// Build bucket counts
	bucketCounts := make(map[float64]uint64)
	for _, bucket := range buckets {
		bucketCounts[bucket] = 0
	}

	var sum float64
	for _, obs := range observations {
		sum += obs
		for _, bucket := range buckets {
			if obs <= bucket {
				bucketCounts[bucket]++
			}
		}
	}

	ch <- prometheus.MustNewConstHistogram(
		desc,
		uint64(len(observations)),
		sum,
		bucketCounts,
		labelValues...,
	)
}

// NewRegistry creates a new Prometheus registry with Dagu collectors
func NewRegistry(collector *Collector) *prometheus.Registry {
	registry := prometheus.NewRegistry()

	// Register custom Dagu collector
	registry.MustRegister(collector)

	// Optionally register Go runtime metrics
	registry.MustRegister(collectors.NewGoCollector())
	registry.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	return registry
}
