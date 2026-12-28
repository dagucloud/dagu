// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	localapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/test"
)

// hostDAG is a DAG without a sandbox, whose new harness.run step can have
// one.
const hostDAG = "steps:\n  - name: build\n    run: make\n"

// readyHost is a host that can run a sandbox.
type readyHost struct{ *fakeSandboxHost }

func (readyHost) Check(context.Context) error { return nil }

// heartbeats holds the records of the workers. A record without a time is
// one of a worker that is connected whenever it is read, however long the
// setup of the test takes.
type heartbeats struct {
	dispatch.WorkerHeartbeatStore
	records []dispatch.WorkerHeartbeatRecord
}

func (h heartbeats) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	records := slices.Clone(h.records)
	for i := range records {
		if records[i].LastHeartbeatAt == 0 {
			records[i].LastHeartbeatAt = time.Now().UnixMilli()
		}
	}
	return records, nil
}

// newStepSandboxAPI returns an API whose server host is host, with the
// configuration of the test that configure changes. With a coordinator, whose
// workers are those of records, runs go to workers by the default execution
// mode and the selector of the DAG.
func newStepSandboxAPI(t *testing.T, host localapi.ServerSandboxHost, configure func(*config.Config), withCoordinator bool, records ...dispatch.WorkerHeartbeatRecord) *localapi.API {
	t.Helper()
	helper := test.Setup(t)
	cfg := *helper.Config
	configure(&cfg)
	var cc coordinator.Client
	if withCoordinator {
		cc = struct{ coordinator.Client }{}
	}
	return localapi.New(helper.DAGRepository, helper.DAGRunRepository, helper.QueueStore, helper.ProcRepository,
		helper.DAGRunMgr, &cfg, cc, helper.ServiceRegistry, prometheus.NewRegistry(), nil,
		localapi.WithSandboxHost(host), localapi.WithWorkerHeartbeatStore(heartbeats{records: records}))
}

// inMode sets the default execution mode.
func inMode(mode config.ExecutionMode) func(*config.Config) {
	return func(cfg *config.Config) { cfg.DefaultExecMode = mode }
}

// newStepSandboxes returns the sandboxes of new steps that the validation of
// spec, the DAG Daily-report, gives.
func newStepSandboxes(t *testing.T, apiImpl *localapi.API, spec string) map[string]api.NewStepSandbox {
	t.Helper()
	name := "Daily-report"
	resp, err := apiImpl.ValidateDAGSpec(context.Background(), api.ValidateDAGSpecRequestObject{
		Body: &api.ValidateDAGSpecJSONRequestBody{Spec: spec, Name: &name},
	})
	require.NoError(t, err)
	require.IsType(t, &api.ValidateDAGSpec200JSONResponse{}, resp)
	return resp.(*api.ValidateDAGSpec200JSONResponse).NewStepSandboxes
}

// worker is a connected worker with labels, which runs sandboxes when
// sandboxes is set.
func worker(id string, labels map[string]string, sandboxes bool) dispatch.WorkerHeartbeatRecord {
	record := dispatch.WorkerHeartbeatRecord{WorkerID: id, Labels: labels}
	if sandboxes {
		record.ConnectionConsumers = []string{spec.ConnectionConsumerSandbox}
	}
	return record
}

// namedAfterDAG is the answer for a new harness.run step of Daily-report.
var namedAfterDAG = map[string]api.NewStepSandbox{"harness.run": map[string]any{"name": "daily-report"}}

// A run on the host of the server gives a new harness.run step the sandbox
// named after the DAG when the check of the host passes, and none when it
// lacks something, when the check fails, or when the server manages no
// sandbox. A failed check does not fail the validation.
func TestNewStepSandboxes_ServerHost(t *testing.T) {
	t.Parallel()
	ready := readyHost{fakeSandboxHost: newFakeSandboxHost()}
	assert.Equal(t, namedAfterDAG, newStepSandboxes(t, newStepSandboxAPI(t, ready, inMode(config.ExecutionModeLocal), false), hostDAG))
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, newFakeSandboxHost(), inMode(config.ExecutionModeLocal), false), hostDAG))
	failing := failingCheckHost{fakeSandboxHost: newFakeSandboxHost()}
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, failing, inMode(config.ExecutionModeLocal), false), hostDAG))
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, nil, inMode(config.ExecutionModeLocal), false), hostDAG))
	// A coordinator without workers does not take a run that the DAG keeps
	// on the server.
	assert.Equal(t, namedAfterDAG, newStepSandboxes(t, newStepSandboxAPI(t, ready, inMode(config.ExecutionModeLocal), true), hostDAG))
}

// A spec with errors and a DAG whose new step gets no sandbox by its rules
// give none, whatever the host can.
func TestNewStepSandboxes_Rules(t *testing.T) {
	t.Parallel()
	apiImpl := newStepSandboxAPI(t, readyHost{fakeSandboxHost: newFakeSandboxHost()}, inMode(config.ExecutionModeLocal), false)
	assert.Nil(t, newStepSandboxes(t, apiImpl, hostDAG+"  - name: broken\n    run: 3\n    unknown: 1\n"))
	assert.Nil(t, newStepSandboxes(t, apiImpl, "sandbox: true\n"+hostDAG))
}

// A run that goes to workers, by the default mode or by worker_selector,
// gives a new harness.run step a sandbox only when a connected worker that
// takes the run can run one, whatever the host of the server can.
func TestNewStepSandboxes_Workers(t *testing.T) {
	t.Parallel()
	ready := readyHost{fakeSandboxHost: newFakeSandboxHost()}
	gpu := map[string]string{"gpu": "true"}
	const selected = "worker_selector:\n  gpu: \"true\"\n" + hostDAG
	for _, tc := range []struct {
		name    string
		mode    config.ExecutionMode
		spec    string
		workers []dispatch.WorkerHeartbeatRecord
		want    map[string]api.NewStepSandbox
	}{
		{"matching worker", config.ExecutionModeLocal, selected, []dispatch.WorkerHeartbeatRecord{worker("w1", gpu, true)}, namedAfterDAG},
		{"matching worker without sandboxes", config.ExecutionModeLocal, selected, []dispatch.WorkerHeartbeatRecord{
			worker("w1", gpu, false), worker("w2", map[string]string{"gpu": "false"}, true),
		}, nil},
		{"silent worker", config.ExecutionModeLocal, selected, []dispatch.WorkerHeartbeatRecord{{
			WorkerID: "w1", Labels: gpu, ConnectionConsumers: []string{spec.ConnectionConsumerSandbox},
			LastHeartbeatAt: time.Now().Add(-time.Minute).UnixMilli(),
		}}, nil},
		{"selector with a reference", config.ExecutionModeLocal, "worker_selector:\n  gpu: ${GPU}\n" + hostDAG,
			[]dispatch.WorkerHeartbeatRecord{worker("w1", gpu, true)}, nil},
		{"distributed mode", config.ExecutionModeDistributed, hostDAG, []dispatch.WorkerHeartbeatRecord{worker("w1", nil, true)}, namedAfterDAG},
		{"distributed mode without such a worker", config.ExecutionModeDistributed, hostDAG, []dispatch.WorkerHeartbeatRecord{worker("w1", nil, false)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, newStepSandboxes(t, newStepSandboxAPI(t, ready, inMode(tc.mode), true, tc.workers...), tc.spec))
		})
	}
}

// On the host of the server, a new step gets no sandbox that the limits of
// the host never fit: a sandbox that the DAG describes with more memory or
// CPUs. A size left out takes a default within the limits, so the sandbox
// named after the DAG fits whatever they are. A worker does not report its
// limits, so a run on workers gets one whatever the limits of the server.
func TestNewStepSandboxes_Limits(t *testing.T) {
	t.Parallel()
	const described = "steps:\n  - name: build\n    run: make\n    sandbox: { name: daily-report, memory: 8GiB, cpus: 4 }\n"
	for _, tc := range []struct {
		name   string
		limits storage.Limits
		spec   string
		want   map[string]api.NewStepSandbox
	}{
		{"sizes left out", storage.Limits{MaxMemory: 512 << 20, MaxCPUs: 1}, hostDAG, namedAfterDAG},
		{"described memory over the limit", storage.Limits{MaxMemory: 4 << 30}, described, nil},
		{"described CPUs over the limit", storage.Limits{MaxMemory: 8 << 30, MaxCPUs: 2}, described, nil},
		{"described sizes at the limits", storage.Limits{MaxMemory: 8 << 30, MaxCPUs: 4}, described, namedAfterDAG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := readyHost{fakeSandboxHost: newFakeSandboxHost()}
			host.limits = tc.limits
			apiImpl := newStepSandboxAPI(t, host, inMode(config.ExecutionModeLocal), false)
			assert.Equal(t, tc.want, newStepSandboxes(t, apiImpl, tc.spec))
		})
	}
	t.Run("run on workers", func(t *testing.T) {
		t.Parallel()
		host := readyHost{fakeSandboxHost: newFakeSandboxHost()}
		host.limits = storage.Limits{MaxMemory: 2 << 30}
		apiImpl := newStepSandboxAPI(t, host, inMode(config.ExecutionModeDistributed), true, worker("w1", nil, true))
		assert.Equal(t, namedAfterDAG, newStepSandboxes(t, apiImpl, described))
	})
}
