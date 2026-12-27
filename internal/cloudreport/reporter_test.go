// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cloudaccess"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testTimeout bounds each wait for something the reporter must do. Under
// the race detector on a busy runner, encoding a large report alone can take
// seconds, and a longer bound costs nothing once it is done.
const testTimeout = 30 * time.Second

var (
	testStartedAt  = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	testClockStart = time.Date(2026, 10, 10, 9, 30, 0, 0, time.UTC)
)

func TestReportPayload(t *testing.T) {
	t.Parallel()

	console := newFakeConsole(t)
	registry := &fakeRegistry{members: map[serviceregistry.ServiceName][]serviceregistry.HostInfo{
		serviceregistry.ServiceNameScheduler: {
			{ID: "s1", Status: serviceregistry.ServiceStatusActive},
			{ID: "s2", Status: serviceregistry.ServiceStatusInactive},
		},
		serviceregistry.ServiceNameCoordinator: {{ID: "c1"}, {ID: "c2"}},
	}}
	clock := startReporter(t.Context(), t, newReporter(console.credentials, registry, fixedLevel(config.ReportRuns)), noJitter)

	assert.Equal(t, maxStartDelay/2, clock.wait())
	clock.elapse()
	report := console.next(t)

	assert.Equal(t, http.MethodPost, report.method)
	assert.Equal(t, "/api/v1/servers/report", report.path)
	assert.Equal(t, "application/json", report.header.Get("Content-Type"))
	assert.Equal(t, "gzip", report.header.Get("Content-Encoding"))
	assert.Equal(t, "Bearer hb-secret", report.header.Get("Authorization"))
	assert.Equal(t, "dagu-oss/"+config.Version, report.header.Get("User-Agent"))
	assert.JSONEq(t, fmt.Sprintf(`{
		"protocol": 4,
		"license_id": "lic-1",
		"server_id": "srv-1",
		"level": "runs",
		"sent_at": "2026-10-10T09:30:30Z",
		"health": {
			"version": %q,
			"os": %q,
			"arch": %q,
			"started_at": "2026-10-09T12:00:00Z",
			"services": [
				{"name": "scheduler", "instances": 1, "standby": 1},
				{"name": "coordinator", "instances": 2}
			]
		},
		"audit": {"level": "off"}
	}`, config.Version, runtime.GOOS, runtime.GOARCH), report.body)
}

// stubBacklog is an audit shipper's backlog, known or not.
type stubBacklog struct {
	unsent int64
	oldest time.Time
	known  bool
}

func (b stubBacklog) Backlog(context.Context) (int64, time.Time, bool) {
	return b.unsent, b.oldest, b.known
}

// Reports carry the audit level, and what waits to be sent while an audit
// shipper runs in the process and knows it (RFC 021 Verification 22).
func TestReportCarriesAudit(t *testing.T) {
	t.Parallel()

	oldest := time.Date(2026, 10, 10, 9, 14, 3, 0, time.UTC)
	for name, tc := range map[string]struct {
		audit Audit
		want  string
	}{
		"waiting":    {Audit{Level: config.AuditChanges, Backlog: stubBacklog{18234, oldest, true}}, `{"level":"changes","unsent_bytes":18234,"oldest_unsent_at":"2026-10-10T09:14:03Z"}`},
		"sent":       {Audit{Level: config.AuditAll, Backlog: stubBacklog{known: true}}, `{"level":"all","unsent_bytes":0}`},
		"unknown":    {Audit{Level: config.AuditAll, Backlog: stubBacklog{}}, `{"level":"all"}`},
		"no shipper": {Audit{Level: config.AuditOff}, `{"level":"off"}`},
	} {
		t.Run(name, func(t *testing.T) {
			console := newFakeConsole(t)
			r := newReporter(console.credentials, nil, fixedLevel(config.ReportHealth))
			r.audit = tc.audit
			clock := startReporter(t.Context(), t, r, noJitter)

			clock.wait()
			clock.elapse()
			var body struct {
				Audit json.RawMessage `json:"audit"`
			}
			require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))
			assert.JSONEq(t, tc.want, string(body.Audit))
		})
	}
}

// stubRemoteAccess lets calls from Dagu Cloud operate and decide waiting
// steps.
type stubRemoteAccess struct{}

func (stubRemoteAccess) Status(context.Context) (cloudaccess.Status, error) {
	return cloudaccess.Status{Level: config.RemoteAccessOperator, Approvals: true}, nil
}

func TestReportCarriesRemoteAccess(t *testing.T) {
	t.Parallel()

	console := newFakeConsole(t)
	r := newReporter(console.credentials, nil, fixedLevel(config.ReportHealth))
	r.remote = stubRemoteAccess{}
	clock := startReporter(t.Context(), t, r, noJitter)

	clock.wait()
	clock.elapse()
	var body struct {
		Health map[string]any `json:"health"`
	}
	require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))
	assert.Equal(t, "operator", body.Health["remote_access"])
	assert.Equal(t, true, body.Health["remote_approvals"])
}

// stubResources serves sample, or no sample when sampled is false, and
// records the times it was asked to average CPU use since.
type stubResources struct {
	sample  resource.Sample
	sampled bool

	mu    sync.Mutex
	since []time.Time
}

func (s *stubResources) Since(since time.Time) (resource.Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.since = append(s.since, since)
	return s.sample, s.sampled
}

func (s *stubResources) asked() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.since)
}

func TestReportCarriesResources(t *testing.T) {
	t.Parallel()

	cpu, peak, inodes := 12.5, 80.0, 3.0
	full := resource.Sample{
		At:         testClockStart,
		CPUs:       8,
		CPULimit:   1.5,
		CPUPercent: &cpu,
		CPUPeak:    &peak,
		Memory:     &resource.Usage{UsedPercent: 50, UsedBytes: 256 << 20, TotalBytes: 512 << 20, Limited: true},
		Disk: &resource.Usage{UsedPercent: 91.5, UsedBytes: 915_000_000_000, TotalBytes: 1_000_000_000_000,
			InodesUsedPercent: &inodes},
		LogDisk: &resource.Usage{UsedPercent: 20, UsedBytes: 20, TotalBytes: 100},
		Load:    &resource.LoadAverage{Load1: 1.5, Load5: 1.25, Load15: 0.75},
	}
	// A sample whose CPU and load readings failed.
	partial := resource.Sample{At: testClockStart, Disk: full.Disk}

	for _, tc := range []struct {
		name      string
		resources *stubResources
		// free puts the server on free monitoring, whose Dagu Console keeps
		// none of the machine's figures.
		free bool
		want string
	}{
		{"full", &stubResources{sample: full, sampled: true}, false, `{
			"cpus": 8,
			"cpu_limit": 1.5,
			"cpu_percent": 12.5,
			"cpu_peak_percent": 80,
			"load": {"load1": 1.5, "load5": 1.25, "load15": 0.75},
			"memory": {"used_percent": 50, "used_bytes": 268435456, "total_bytes": 536870912, "limited": true},
			"disk": {"used_percent": 91.5, "used_bytes": 915000000000, "total_bytes": 1000000000000,
				"inodes_used_percent": 3},
			"log_disk": {"used_percent": 20, "used_bytes": 20, "total_bytes": 100}
		}`},
		{"partial", &stubResources{sample: partial, sampled: true}, false, `{
			"disk": {"used_percent": 91.5, "used_bytes": 915000000000, "total_bytes": 1000000000000,
				"inodes_used_percent": 3}
		}`},
		{"not sampled yet", &stubResources{}, false, ""},
		{"free monitoring", &stubResources{sample: full, sampled: true}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			console := newFakeConsole(t)
			credentials := func() (license.CloudCredentials, bool) {
				creds, ok := console.credentials()
				creds.Free = tc.free
				return creds, ok
			}
			r := newReporter(credentials, nil, fixedLevel(config.ReportHealth))
			r.resources = tc.resources
			clock := startReporter(t.Context(), t, r, noJitter)

			clock.wait()
			clock.elapse()
			var body struct {
				Health map[string]json.RawMessage `json:"health"`
			}
			require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))
			got, ok := body.Health["resources"]
			if tc.want == "" {
				assert.False(t, ok, "resources sent: %s", got)
				return
			}
			require.True(t, ok)
			assert.JSONEq(t, tc.want, string(got))
		})
	}
}

// Each report averages the CPU samples after the newest one the last
// accepted report averaged, so no sample is left out or counted twice.
func TestReportAveragesCPUSinceTheLastAcceptedReport(t *testing.T) {
	t.Parallel()

	console := newFakeConsole(t)
	through := testClockStart.Add(-time.Second)
	stub := &stubResources{sample: resource.Sample{At: testClockStart, CPUThrough: through}, sampled: true}
	r := newReporter(console.credentials, nil, fixedLevel(config.ReportHealth))
	r.resources = stub
	clock := startReporter(t.Context(), t, r, noJitter)

	clock.wait()
	clock.elapse()
	console.next(t)
	clock.wait()
	clock.elapse()
	console.next(t)

	assert.Equal(t, []time.Time{{}, through}, stub.asked())
}

// A report that failed after it built a CPU window does not move the window
// when the next one, accepted, carries no CPU samples, as on a license that
// turned free meanwhile; the paid report after averages from the start.
func TestReportWithoutCPUKeepsTheWindow(t *testing.T) {
	t.Parallel()

	console := newFakeConsole(t, consoleResponse{status: http.StatusInternalServerError})
	stub := &stubResources{sample: resource.Sample{At: testClockStart, CPUThrough: testClockStart}, sampled: true}
	var free atomic.Bool
	credentials := func() (license.CloudCredentials, bool) {
		creds, ok := console.credentials()
		creds.Free = free.Load()
		return creds, ok
	}
	r := newReporter(credentials, nil, fixedLevel(config.ReportHealth))
	r.resources = stub
	clock := startReporter(t.Context(), t, r, noJitter)

	clock.wait()
	clock.elapse()
	console.next(t) // refused
	free.Store(true)
	clock.wait()
	clock.elapse()
	console.next(t) // accepted, without CPU samples
	free.Store(false)
	clock.wait()
	clock.elapse()
	console.next(t)

	assert.Equal(t, []time.Time{{}, {}}, stub.asked(), "the paid reports average from the start")
}

// fakeQueueStore sums up its queues, and counts how often it was read.
type fakeQueueStore struct {
	queues []queue.Summary
	reads  int
}

func (s *fakeQueueStore) Summaries(context.Context) ([]queue.Summary, error) {
	s.reads++
	return s.queues, nil
}

// etlQueue is a queue whose next run was queued a minute before the clock
// starts.
var etlQueue = queue.Summary{Name: "etl", Queued: 3, NextQueuedAt: testClockStart.Add(-time.Minute)}

func (s *fakeQueueStore) GetByItemID(context.Context, string, string) (queue.QueuedItemData, error) {
	return nil, queue.ErrQueueItemNotFound
}

// Reports at runs carry the queues; reports at health carry none.
func TestReportCarriesQueuesAtRuns(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		level config.ReportLevel
		want  bool
	}{{config.ReportRuns, true}, {config.ReportHealth, false}} {
		t.Run(string(tc.level), func(t *testing.T) {
			t.Parallel()
			console := newFakeConsole(t)
			queues := &fakeQueueStore{queues: []queue.Summary{etlQueue}}
			r := newReporter(console.credentials, nil, fixedLevel(tc.level))
			r.queues = Queues{Store: queues}
			r.namespaces = listedNamespaces()
			clock := startReporter(t.Context(), t, r, noJitter)

			clock.wait()
			clock.elapse()
			var body struct {
				Health map[string]any `json:"health"`
			}
			require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))
			if !tc.want {
				assert.NotContains(t, body.Health, "queues")
				assert.Zero(t, queues.reads)
				return
			}
			assert.Equal(t, []any{map[string]any{"name": "etl", "queued": float64(3), "running": float64(0),
				"max_active": float64(1), "next_queued_at": "2026-10-10T09:29:00Z"}}, body.Health["queues"])
			assert.Equal(t, float64(1), body.Health["queues_total"])
		})
	}
}

// A report whose runs in progress cannot be read leaves the queues out,
// rather than send counts that are short.
func TestReportLeavesQueuesOutWhenRunsInProgressAreUnread(t *testing.T) {
	t.Parallel()
	console := newFakeConsole(t)
	r := newReporter(console.credentials, nil, fixedLevel(config.ReportRuns))
	r.queues = Queues{Store: &fakeQueueStore{queues: []queue.Summary{etlQueue}}}
	r.namespaces = listedNamespaces(Namespace{ID: "id-default", Name: namespace.DefaultName, Procs: failingProcs{}})
	clock := startReporter(t.Context(), t, r, noJitter)

	clock.wait()
	clock.elapse()
	var body struct {
		Health map[string]any `json:"health"`
	}
	require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))
	assert.NotContains(t, body.Health, "queues")
	assert.NotContains(t, body.Health, "queues_total")
}

// Reports sent within a minute of a read of the queues reuse it; a later
// read leaves what an earlier report was given as it was. A read that
// finds no busy queue is sent as an empty list.
func TestReportReadsQueuesAtMostEveryMinute(t *testing.T) {
	t.Parallel()
	queues := &fakeQueueStore{queues: []queue.Summary{etlQueue}}
	r := newReporter(nil, nil, fixedLevel(config.ReportRuns))
	r.queues = Queues{Store: queues}
	r.namespaces = listedNamespaces()

	_, first := r.readQueues(t.Context(), testClockStart)
	r.readQueues(t.Context(), testClockStart.Add(queuesEvery/2))
	assert.Equal(t, 1, queues.reads)
	queues.queues = nil
	listed, _ := r.readQueues(t.Context(), testClockStart.Add(queuesEvery))
	assert.Equal(t, 2, queues.reads)
	assert.Equal(t, 1, *first)

	body, err := json.Marshal(health{Queues: listed, QueuesTotal: new(0)})
	require.NoError(t, err)
	assert.Contains(t, string(body), `"queues":[]`)
}

func TestReportWithoutServices(t *testing.T) {
	t.Parallel()

	registries := map[string]serviceregistry.ServiceRegistry{
		"no registry":         nil,
		"unreadable registry": &fakeRegistry{err: errors.New("registry unavailable")},
	}
	for name, registry := range registries {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			console := newFakeConsole(t)
			clock := startReporter(t.Context(), t, newReporter(console.credentials, registry, fixedLevel(config.ReportRuns)), noJitter)

			clock.wait()
			clock.elapse()
			var body struct {
				Health map[string]any `json:"health"`
			}
			require.NoError(t, json.Unmarshal([]byte(console.next(t).body), &body))

			assert.Equal(t, config.Version, body.Health["version"])
			assert.NotContains(t, body.Health, "services")
		})
	}
}

func TestReportNextInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want time.Duration
	}{
		{name: "requested", body: `{"next_report_seconds": 120}`, want: 2 * time.Minute},
		{name: "below minimum", body: `{"next_report_seconds": 5}`, want: 30 * time.Second},
		{name: "above maximum", body: `{"next_report_seconds": 7200}`, want: time.Hour},
		{name: "absent", body: `{}`, want: time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			console := newFakeConsole(t, consoleResponse{status: http.StatusOK, body: tc.body})
			clock := startReporter(t.Context(), t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

			clock.wait()
			assert.Equal(t, tc.want, clock.next())
		})
	}
}

// A report that Dagu Console answers with license_refresh, as when the
// workspace started a trial, checks in for the license at once; within
// refreshEvery, further answers ask for nothing more.
func TestReportRefreshesTheLicenseWhenAsked(t *testing.T) {
	t.Parallel()

	refresh := `{"next_report_seconds": 60, "license_refresh": true}`
	console := newFakeConsole(t,
		consoleResponse{status: http.StatusOK, body: refresh},
		consoleResponse{status: http.StatusOK, body: refresh},
		consoleResponse{status: http.StatusOK, body: `{"next_report_seconds": 60}`})
	r := newReporter(console.credentials, nil, fixedLevel(config.ReportRuns))
	var refreshed atomic.Int32
	r.refresh = func(context.Context) error {
		refreshed.Add(1)
		return errors.New("console unreachable")
	}
	clock := startReporter(t.Context(), t, r, noJitter)

	clock.wait()
	clock.next()
	assert.Equal(t, int32(1), refreshed.Load())
	clock.next()
	assert.Equal(t, int32(1), refreshed.Load(), "a failed refresh is not retried within refreshEvery")
}

func TestReportJitter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		random    float64
		wantFirst time.Duration
		wantNext  time.Duration
	}{
		{name: "low", random: 0, wantFirst: 0, wantNext: 54 * time.Second},
		{name: "high", random: 0.75, wantFirst: 45 * time.Second, wantNext: 63 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			console := newFakeConsole(t)
			clock := startReporter(t.Context(), t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)),
				func() float64 { return tc.random })

			assert.Equal(t, tc.wantFirst, clock.wait())
			assert.Equal(t, tc.wantNext, clock.next())
		})
	}
}

// A server that is to report but has no license yet checks again within
// seconds, so that its first report follows an approval in Dagu Console
// closely. One that reports nothing keeps its interval.
func TestReportWithoutCredentials(t *testing.T) {
	t.Parallel()

	t.Run("reporting", func(t *testing.T) {
		t.Parallel()

		console := newFakeConsole(t)
		var activated atomic.Bool
		credentials := func() (license.CloudCredentials, bool) {
			if !activated.Load() {
				return license.CloudCredentials{}, false
			}
			return console.credentials()
		}
		clock := startReporter(t.Context(), t, newReporter(credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

		clock.wait()
		assert.Equal(t, 5*time.Second, clock.next())
		assert.Empty(t, console.reports, "nothing is sent without credentials")

		activated.Store(true)
		clock.elapse()
		assert.Equal(t, "srv-1", decodeReport(t, console.next(t)).ServerID)
	})

	// Choosing a level while connecting ends a long wait, so that the first
	// report follows the console's approval within seconds.
	t.Run("turned on while waiting", func(t *testing.T) {
		t.Parallel()

		console := newFakeConsole(t)
		var activated atomic.Bool
		credentials := func() (license.CloudCredentials, bool) {
			if !activated.Load() {
				return license.CloudCredentials{}, false
			}
			return console.credentials()
		}
		monitoring := NewMonitoring("", &memoryStore{})
		clock := startReporter(t.Context(), t, newReporter(credentials, nil, monitoring), noJitter)

		assert.Equal(t, maxStartDelay/2, clock.wait())
		require.NoError(t, monitoring.SetLevel(t.Context(), config.ReportRuns))
		assert.Equal(t, 5*time.Second, clock.wait(), "the start delay ends once reporting is on")

		activated.Store(true)
		clock.elapse()
		assert.Equal(t, "srv-1", decodeReport(t, console.next(t)).ServerID)
	})

	t.Run("off", func(t *testing.T) {
		t.Parallel()

		noCredentials := func() (license.CloudCredentials, bool) { return license.CloudCredentials{}, false }
		clock := startReporter(t.Context(), t, newReporter(noCredentials, nil, NewMonitoring("", &memoryStore{})), noJitter)

		clock.wait()
		assert.Equal(t, time.Minute, clock.next())
	})
}

func TestReportTooManyRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		retryAfter string
		want       time.Duration
	}{
		{name: "retry after", retryAfter: "7", want: 7 * time.Second},
		{name: "missing", retryAfter: "", want: time.Minute},
		{name: "invalid", retryAfter: "soon", want: time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			console := newFakeConsole(t, consoleResponse{status: http.StatusTooManyRequests, retryAfter: tc.retryAfter})
			clock := startReporter(t.Context(), t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

			clock.wait()
			assert.Equal(t, tc.want, clock.next())
		})
	}
}

func TestReportServerErrorsBackOff(t *testing.T) {
	t.Parallel()

	t.Run("console errors", func(t *testing.T) {
		t.Parallel()

		failure := consoleResponse{status: http.StatusServiceUnavailable, body: `{"error":"unavailable","message":"try later"}`}
		console := newFakeConsole(t,
			failure, failure, failure, failure, failure,
			consoleResponse{status: http.StatusOK, body: `{"next_report_seconds": 120}`},
			failure,
		)
		clock := startReporter(t.Context(), t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

		clock.wait()
		var waits []time.Duration
		for range 7 {
			waits = append(waits, clock.next())
		}

		// A success resets the backoff, so the last failure waits a minute.
		assert.Equal(t, []time.Duration{
			time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute,
			2 * time.Minute,
			time.Minute,
		}, waits)
	})

	t.Run("any answer from the console ends the failures", func(t *testing.T) {
		t.Parallel()

		failure := consoleResponse{status: http.StatusServiceUnavailable}
		console := newFakeConsole(t,
			failure, failure, failure,
			consoleResponse{status: http.StatusUnauthorized, body: `{"message":"unauthorized"}`},
			failure,
			consoleResponse{status: http.StatusTooManyRequests, retryAfter: "7"},
			failure,
		)
		clock := startReporter(t.Context(), t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

		clock.wait()
		var waits []time.Duration
		for range 7 {
			waits = append(waits, clock.next())
		}

		assert.Equal(t, []time.Duration{
			time.Minute, 2 * time.Minute, 4 * time.Minute,
			time.Minute,
			time.Minute,
			7 * time.Second,
			time.Minute,
		}, waits)
	})

	t.Run("unreachable console", func(t *testing.T) {
		t.Parallel()

		credentials := func() (license.CloudCredentials, bool) {
			return license.CloudCredentials{CloudURL: "http://" + nettest.RefusedAddr, LicenseID: "lic-1", ServerID: "srv-1"}, true
		}
		clock := startReporter(t.Context(), t, newReporter(credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

		clock.wait()
		assert.Equal(t, time.Minute, clock.next())
		assert.Equal(t, 2*time.Minute, clock.next())
	})
}

// Rejections are left to the license manager's heartbeat, so the reporter
// keeps its normal schedule and logs only when the rejection changes.
func TestReportRejected(t *testing.T) {
	t.Parallel()

	rejection := func(status int) consoleResponse {
		return consoleResponse{status: status, body: `{"error":"rejected","message":"activation not found"}`}
	}
	console := newFakeConsole(t,
		rejection(http.StatusUnauthorized), rejection(http.StatusUnauthorized), rejection(http.StatusUnauthorized),
		rejection(http.StatusGone), rejection(http.StatusGone),
		rejection(http.StatusBadRequest),
	)
	var logs bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(
		logger.WithFormat("text"),
		logger.WithWriter(&logs),
		logger.WithQuiet(),
	))
	clock := startReporter(ctx, t, newReporter(console.credentials, nil, fixedLevel(config.ReportRuns)), noJitter)

	clock.wait()
	for range 6 {
		assert.Equal(t, time.Minute, clock.next())
	}

	assert.Equal(t, 3, strings.Count(logs.String(), "Dagu Console rejected the server report"))
	assert.Contains(t, logs.String(), "activation not found")
}

// noJitter makes every wait exact and the first report wait half of
// maxStartDelay.
func noJitter() float64 { return 0.5 }

// fixedLevel is monitoring whose level configuration fixes.
func fixedLevel(level config.ReportLevel) *Monitoring {
	return NewMonitoring(level, &memoryStore{})
}

// memoryStore is a StateStore that keeps the state in memory.
type memoryStore struct {
	mu   sync.Mutex
	data []byte
}

func (s *memoryStore) Load(context.Context) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data, s.data != nil, nil
}

func (s *memoryStore) Save(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = data
	return nil
}

// startReporter runs r with fixed randomness and a clock the test controls.
func startReporter(ctx context.Context, t *testing.T, r *Reporter, random func() float64) *fakeClock {
	t.Helper()
	return startReporterAt(ctx, t, r, random, testClockStart)
}

// startReporterAt is startReporter with a clock that starts at start. It
// lists the runs in progress before the report loop goes on, so that tests
// see them when they expect.
func startReporterAt(ctx context.Context, t *testing.T, r *Reporter, random func() float64, start time.Time) *fakeClock {
	t.Helper()
	return startReporterSpawning(ctx, t, r, random, start, func(fn func()) { fn() })
}

// startReporterSpawning is startReporterAt with spawn running the listings of
// runs in progress.
func startReporterSpawning(
	ctx context.Context,
	t *testing.T,
	r *Reporter,
	random func() float64,
	start time.Time,
	spawn func(func()),
) *fakeClock {
	t.Helper()
	clock := &fakeClock{t: t, waits: make(chan time.Duration, 16), fire: make(chan time.Time), at: start}
	// Each reporter keeps its connections to itself. The shared default
	// pool can hold a connection to a fake console that an earlier test
	// closed, and a later fake console on the same port would make a report
	// fail on it.
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r.client.Transport = transport
	r.after = clock.after
	r.random = random
	r.now = clock.now
	r.startedAt = testStartedAt
	if r.events != nil {
		r.events.now = clock.now
		r.events.spawn = spawn
		// As Start does, reports list the namespaces whose events the feed
		// reads.
		if r.namespaces == nil {
			r.namespaces = r.events.namespaces
		}
	}
	r.start(ctx)
	t.Cleanup(r.Stop)
	return clock
}

// fakeClock hands each wait the reporter asks for to the test, and ends it
// only when the test says so. Its time moves only by the waits that end.
type fakeClock struct {
	t     *testing.T
	waits chan time.Duration
	fire  chan time.Time

	mu      sync.Mutex
	current time.Duration
	at      time.Time
}

func (c *fakeClock) after(d time.Duration) <-chan time.Time {
	c.waits <- d
	return c.fire
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// wait returns the reporter's current wait.
func (c *fakeClock) wait() time.Duration {
	c.t.Helper()
	select {
	case d := <-c.waits:
		c.mu.Lock()
		c.current = d
		c.mu.Unlock()
		return d
	case <-time.After(testTimeout):
		c.t.Fatal("reporter did not wait")
		return 0
	}
}

// elapse ends the reporter's current wait.
func (c *fakeClock) elapse() {
	c.t.Helper()
	c.mu.Lock()
	c.at = c.at.Add(c.current)
	c.mu.Unlock()
	select {
	case c.fire <- time.Time{}:
	case <-time.After(testTimeout):
		c.t.Fatal("reporter is not waiting")
	}
}

// next ends the current wait and returns the wait that follows the report.
func (c *fakeClock) next() time.Duration {
	c.t.Helper()
	c.elapse()
	return c.wait()
}

type consoleResponse struct {
	status     int
	retryAfter string
	body       string
}

type receivedReport struct {
	method string
	path   string
	header http.Header
	body   string
}

// fakeConsole stands in for Dagu Console. It answers reports with the queued
// responses in order, then with 200 and an acknowledgement of the report's
// cursor.
type fakeConsole struct {
	url     string
	reports chan receivedReport

	mu        sync.Mutex
	responses []consoleResponse
}

func newFakeConsole(t *testing.T, responses ...consoleResponse) *fakeConsole {
	t.Helper()
	c := &fakeConsole{reports: make(chan receivedReport, 16), responses: responses}
	srv := httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

// readBody reads r's body as Dagu Console does: decompressed when it is
// gzip-compressed. A body it cannot read reads as empty.
func readBody(r *http.Request) []byte {
	body := io.Reader(r.Body)
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil
		}
		body = zr
	}
	data, _ := io.ReadAll(body)
	return data
}

func (c *fakeConsole) serve(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	c.reports <- receivedReport{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: string(body)}

	var report struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(body, &report)
	ack, _ := json.Marshal(map[string]string{"ack": report.Cursor})
	resp := consoleResponse{status: http.StatusOK, body: string(ack)}
	c.mu.Lock()
	if len(c.responses) > 0 {
		resp, c.responses = c.responses[0], c.responses[1:]
	}
	c.mu.Unlock()

	if resp.retryAfter != "" {
		w.Header().Set("Retry-After", resp.retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.status)
	_, _ = io.WriteString(w, resp.body)
}

func (c *fakeConsole) credentials() (license.CloudCredentials, bool) {
	return license.CloudCredentials{
		CloudURL:        c.url,
		LicenseID:       "lic-1",
		ServerID:        "srv-1",
		HeartbeatSecret: "hb-secret",
	}, true
}

// next returns the next report the console received.
func (c *fakeConsole) next(t *testing.T) receivedReport {
	t.Helper()
	select {
	case report := <-c.reports:
		return report
	case <-time.After(testTimeout):
		t.Fatal("console received no report")
		return receivedReport{}
	}
}

func decodeReport(t *testing.T, report receivedReport) reportRequest {
	t.Helper()
	var req reportRequest
	require.NoError(t, json.Unmarshal([]byte(report.body), &req))
	return req
}

type fakeRegistry struct {
	members map[serviceregistry.ServiceName][]serviceregistry.HostInfo
	err     error
}

func (r *fakeRegistry) Register(context.Context, serviceregistry.ServiceName, serviceregistry.HostInfo) error {
	return nil
}

func (r *fakeRegistry) Unregister(context.Context) {}

func (r *fakeRegistry) GetServiceMembers(_ context.Context, name serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	return r.members[name], r.err
}

func (r *fakeRegistry) UpdateStatus(context.Context, serviceregistry.ServiceName, serviceregistry.ServiceStatus) error {
	return nil
}
