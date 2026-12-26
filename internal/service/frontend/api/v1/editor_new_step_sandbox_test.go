// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// agentDAG is a DAG without a sandbox, whose new harness.run step can have
// one.
const agentDAG = "steps:\n  - name: build\n    run: make\n"

// readyHost is a host that can run a sandbox.
type readyHost struct{ *fakeSandboxHost }

func (readyHost) Check(context.Context) error { return nil }

// heartbeats holds the records of the workers.
type heartbeats struct {
	dispatch.WorkerHeartbeatStore
	records []dispatch.WorkerHeartbeatRecord
}

func (h heartbeats) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	return h.records, nil
}

// newStepSandboxAPI returns an API whose server host is host. With a
// coordinator, whose workers are those of records, runs go to workers by mode
// and the selector of the DAG.
func newStepSandboxAPI(t *testing.T, host localapi.ServerSandboxHost, mode config.ExecutionMode, withCoordinator bool, records ...dispatch.WorkerHeartbeatRecord) *localapi.API {
	t.Helper()
	helper := test.Setup(t)
	cfg := *helper.Config
	cfg.DefaultExecMode = mode
	var cc coordinator.Client
	if withCoordinator {
		cc = struct{ coordinator.Client }{}
	}
	return localapi.New(helper.DAGRepository, helper.DAGRunRepository, helper.QueueStore, helper.ProcRepository,
		helper.DAGRunMgr, &cfg, cc, helper.ServiceRegistry, prometheus.NewRegistry(), nil,
		localapi.WithSandboxHost(host), localapi.WithWorkerHeartbeatStore(heartbeats{records: records}))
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
	record := dispatch.WorkerHeartbeatRecord{WorkerID: id, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli()}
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
	assert.Equal(t, namedAfterDAG, newStepSandboxes(t, newStepSandboxAPI(t, ready, config.ExecutionModeLocal, false), agentDAG))
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, newFakeSandboxHost(), config.ExecutionModeLocal, false), agentDAG))
	failing := failingCheckHost{fakeSandboxHost: newFakeSandboxHost()}
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, failing, config.ExecutionModeLocal, false), agentDAG))
	assert.Nil(t, newStepSandboxes(t, newStepSandboxAPI(t, nil, config.ExecutionModeLocal, false), agentDAG))
	// A coordinator without workers does not take a run that the DAG keeps
	// on the server.
	assert.Equal(t, namedAfterDAG, newStepSandboxes(t, newStepSandboxAPI(t, ready, config.ExecutionModeLocal, true), agentDAG))
}

// A spec with errors and a DAG whose new step gets no sandbox by its rules
// give none, whatever the host can.
func TestNewStepSandboxes_Rules(t *testing.T) {
	t.Parallel()
	apiImpl := newStepSandboxAPI(t, readyHost{fakeSandboxHost: newFakeSandboxHost()}, config.ExecutionModeLocal, false)
	assert.Nil(t, newStepSandboxes(t, apiImpl, agentDAG+"  - name: broken\n    run: 3\n    unknown: 1\n"))
	assert.Nil(t, newStepSandboxes(t, apiImpl, "sandbox: true\n"+agentDAG))
}

// A run that goes to workers, by the default mode or by worker_selector,
// gives a new harness.run step a sandbox only when a connected worker that
// takes the run can run one, whatever the host of the server can.
func TestNewStepSandboxes_Workers(t *testing.T) {
	t.Parallel()
	ready := readyHost{fakeSandboxHost: newFakeSandboxHost()}
	gpu := map[string]string{"gpu": "true"}
	const selected = "worker_selector:\n  gpu: \"true\"\n" + agentDAG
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
		{"selector with a reference", config.ExecutionModeLocal, "worker_selector:\n  gpu: ${GPU}\n" + agentDAG,
			[]dispatch.WorkerHeartbeatRecord{worker("w1", gpu, true)}, nil},
		{"distributed mode", config.ExecutionModeDistributed, agentDAG, []dispatch.WorkerHeartbeatRecord{worker("w1", nil, true)}, namedAfterDAG},
		{"distributed mode without such a worker", config.ExecutionModeDistributed, agentDAG, []dispatch.WorkerHeartbeatRecord{worker("w1", nil, false)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, newStepSandboxes(t, newStepSandboxAPI(t, ready, tc.mode, true, tc.workers...), tc.spec))
		})
	}
}
