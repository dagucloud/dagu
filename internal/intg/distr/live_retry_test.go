// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/test"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestLiveRetryNestedWorkers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell commands")
	}
	dir := t.TempDir()
	retry := filepath.Join(dir, "retry")
	release := filepath.Join(dir, "release")
	f := newTestFixture(t, `
name: live-retry-root
worker_selector: {test: "true"}
steps:
  - id: stage
    action: dag.run
    with:
      dag: live-retry-stage
    parallel:
      items:
        - SITE: retry
        - SITE: stable
`, withWorkerCount(0), withLogPersistence())
	defer f.cleanup()
	client := &liveRetryWireClient{Client: f.coordinatorClient, loseReplies: true}
	startLiveRetryWorker(t, f, "owner-a", map[string]string{"test": "true"}, client)
	startLiveRetryWorker(t, f, "owner-b", map[string]string{"test": "true"}, client)
	server := liveRetryHTTP(t, f)
	const actor, password = "live-retry-test", "test-password"
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "live-retry-stage", []byte(`
name: live-retry-stage
worker_selector: local
params:
  - SITE: retry
steps:
  - id: fanout
    action: dag.run
    with:
      dag: live-retry-leaf
    parallel:
      items:
        - ITEM: fail-a
          SITE: "${params.SITE}"
        - ITEM: fail-b
          SITE: "${params.SITE}"
        - ITEM: success
          SITE: "${params.SITE}"
        - ITEM: long
          SITE: "${params.SITE}"
`))
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "live-retry-leaf", []byte(fmt.Sprintf(`
name: live-retry-leaf
worker_selector: {test: "true"}
params:
  - ITEM: success
  - SITE: retry
steps:
  - id: work
    run: |
      [ "${params.SITE}" = retry ] || exit 0
      case "${params.ITEM}" in
        success) exit 0 ;;
        fail-*) [ -f %s ] || exit 1 ;;
      esac
      echo "${params.ITEM}" >> %s
      while [ ! -f %s ]; do sleep 0.1; done
`, test.PosixQuote(retry), test.PosixQuote(filepath.Join(dir, "attempts")), test.PosixQuote(release))))
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	rootStatus := f.waitForStatus(ir.Running, executionStatusTimeout())
	root := rootStatus.DAGRun()
	repo, ctx := f.coord.DAGRunRepository, f.coord.Context
	read := func(runID string) *ir.DAGRunStatus {
		attempt, err := repo.FindSubAttempt(ctx, root, runID)
		if err != nil {
			return nil
		}
		status, _ := attempt.ReadStatus(ctx)
		return status
	}
	var owner, sibling, succeeded, running *ir.DAGRunStatus
	var failed []*ir.DAGRunStatus
	require.Eventually(t, func() bool {
		rootStatus, err := f.latestStoredStatus()
		if err != nil {
			return false
		}
		stage, err := rootStatus.NodeByName("stage")
		if err != nil || len(stage.SubRuns) != 2 {
			return false
		}
		owner = read(stage.SubRuns[0].DAGRunID)
		sibling = read(stage.SubRuns[1].DAGRunID)
		if owner == nil || owner.Status != ir.Running || sibling == nil || sibling.Status != ir.Succeeded {
			return false
		}
		fanout, err := owner.NodeByName("fanout")
		if err != nil || len(fanout.SubRuns) != 4 {
			return false
		}
		failed = failed[:0]
		for _, child := range fanout.SubRuns {
			if status := read(child.DAGRunID); status != nil {
				switch status.Status {
				case ir.Failed:
					if status.FinishedAt != "" {
						failed = append(failed, status)
					}
				case ir.Succeeded:
					succeeded = status
				case ir.Running:
					running = status
				case ir.NotStarted, ir.Aborted, ir.Queued, ir.PartiallySucceeded, ir.Waiting, ir.Rejected:
					continue
				}
			}
		}
		return len(failed) == 2 && succeeded != nil && running != nil
	}, executionStatusTimeout(), 50*time.Millisecond)

	require.Equal(t, rootStatus.WorkerID, owner.WorkerID)
	require.Equal(t, rootStatus.EffectiveClaimKey(), owner.EffectiveClaimKey(), "the owner runs in the task's process")

	retryURL := fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", root.Name, root.ID)
	submit := func(target string) *test.Request {
		return server.Client().Post(retryURL, map[string]string{
			"dagRunId": root.ID, "subDAGRunId": target, "stepName": "work",
		}).WithBasicAuth(actor, password)
	}
	require.NoError(t, os.WriteFile(retry, nil, 0o600))
	requests := make([]*test.Request, 0, len(failed))
	for _, initial := range failed {
		requests = append(requests, submit(initial.DAGRunID).ExpectStatus(http.StatusOK))
	}
	var wg sync.WaitGroup
	for _, request := range requests {
		wg.Go(func() { request.Send(t) })
	}
	wg.Wait()
	// The first duplicate can race the coordinator replacing the failed attempt.
	target := failed[0]
	submit(target.DAGRunID).ExpectStatus(http.StatusConflict).Send(t)
	require.Eventually(t, func() bool {
		current := read(target.DAGRunID)
		return current != nil && current.AttemptID != target.AttemptID && current.Status == ir.Running
	}, executionStatusTimeout(), 50*time.Millisecond)
	var conflict api.Error
	submit(target.DAGRunID).ExpectStatus(http.StatusConflict).Send(t).Unmarshal(t, &conflict)
	require.Contains(t, conflict.Message, "running")
	require.EqualValues(t, 2, client.acceptReplies.Load())
	require.EqualValues(t, 2, client.confirmReplies.Load())
	var audit api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=dag&action=dag_retry").
		WithBasicAuth(actor, password).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &audit)
	var audited []string
	for _, entry := range audit.Entries {
		require.NotNil(t, entry.Details)
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		if details["outcome"] == "accepted" {
			require.Equal(t, actor, entry.Username)
			require.Equal(t, true, details["live"])
			require.Equal(t, root.ID, details["dag_run_id"])
			audited = append(audited, details["sub_dag_run_id"].(string))
		}
	}
	require.ElementsMatch(t, []string{failed[0].DAGRunID, failed[1].DAGRunID}, audited)

	require.NoError(t, os.WriteFile(release, nil, 0o600))
	result := f.waitForStatus(ir.Succeeded, executionStatusTimeout())
	require.Equal(t, rootStatus.AttemptID, result.AttemptID)
	require.Equal(t, owner.AttemptID, read(owner.DAGRunID).AttemptID)
	require.Equal(t, sibling.AttemptID, read(sibling.DAGRunID).AttemptID)
	for _, initial := range failed {
		final := read(initial.DAGRunID)
		require.Equal(t, ir.Succeeded, final.Status)
		require.NotEqual(t, initial.AttemptID, final.AttemptID)
		require.Equal(t, actor, final.TriggerActor)
	}
	require.Equal(t, succeeded.AttemptID, read(succeeded.DAGRunID).AttemptID)
	require.Equal(t, running.AttemptID, read(running.DAGRunID).AttemptID)
	runs, err := os.ReadFile(filepath.Join(dir, "attempts"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"fail-a", "fail-b", "long"}, strings.Fields(string(runs)))
}

// The client faults occur after the real coordinator commits each decision.
type liveRetryWireClient struct {
	coordinator.Client
	loseReplies                   bool
	legacy                        bool
	lost                          sync.Map
	acceptReplies, confirmReplies atomic.Int32
}

func (c *liveRetryWireClient) TransitionLiveRetryTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error) {
	client := c.Client.(interface {
		TransitionLiveRetryTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.TransitionLiveRetryRequest) (*coordinatorv1.TransitionLiveRetryResponse, error)
	})
	res, err := client.TransitionLiveRetryTo(ctx, owner, req)
	if err != nil || !c.loseReplies {
		return res, err
	}
	var dropped *atomic.Int32
	switch req.Decision {
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_ACCEPT:
		dropped = &c.acceptReplies
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM:
		dropped = &c.confirmReplies
	case coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_UNSPECIFIED,
		coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CLAIM,
		coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_REJECT:
		fallthrough
	default:
		return res, err
	}
	key := req.Offer.Id + "/" + req.Decision.String()
	if _, seen := c.lost.LoadOrStore(key, struct{}{}); !seen {
		dropped.Add(1)
		return nil, status.Error(codes.Unavailable, "injected lost decision reply")
	}
	return res, err
}

func (c *liveRetryWireClient) Poll(ctx context.Context, policy backoff.RetryPolicy, req *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
	if c.legacy {
		req.LiveRetryWithLeaf = false
	}
	return c.Client.Poll(ctx, policy, req)
}

func (c *liveRetryWireClient) Heartbeat(ctx context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	if c.legacy {
		req.LiveRetryWithLeaf = false
	}
	return c.Client.Heartbeat(ctx, req)
}

func (c *liveRetryWireClient) RunHeartbeatTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	if c.legacy {
		req.LiveRetryWithLeaf = false
	}
	return c.Client.RunHeartbeatTo(ctx, owner, req)
}

func startLiveRetryWorker(t *testing.T, f *testFixture, id string, labels map[string]string, client coordinator.Client) {
	t.Helper()
	cfg := f.coord.Config
	w := worker.NewWorker(id, f.workerMaxActiveRuns, client, labels, cfg, nil)
	w.SetHandler(worker.NewRemoteTaskHandler(worker.RemoteTaskHandlerConfig{
		WorkerID: id, CoordinatorClient: f.coordinatorClient, PeerConfig: cfg.Core.Peer,
		Config: cfg, DAGRepository: f.coord.DAGRepository, DAGRunMgr: f.coord.DAGRunMgr, ServiceRegistry: f.coord.ServiceRegistry,
	}))
	f.startWorker(w, id)
}

func liveRetryHTTP(t *testing.T, f *testFixture) test.Server {
	t.Helper()
	return test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Paths = f.coord.Config.Paths
		cfg.Server.Audit = config.AuditConfig{Enabled: true, RetentionDays: 1}
		cfg.Server.Auth.Mode = config.AuthModeBasic
		cfg.Server.Auth.Basic.Username = "live-retry-test"
		cfg.Server.Auth.Basic.Password = "test-password"
	}), test.WithServerOptions(frontend.WithLicenseManager(license.NewConnectedTestManager(license.FeatureAudit))))
}

func TestLiveRetryRequiresCompatibleWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell commands")
	}
	t.Run("legacy owner", func(t *testing.T) { testLiveRetryRouting(t, "stage", false) })
	t.Run("target with preserved failure", func(t *testing.T) { testLiveRetryRouting(t, "leaf", false) })
	t.Run("target with allowed failure", func(t *testing.T) { testLiveRetryRouting(t, "leaf", true) })
}

func testLiveRetryRouting(t *testing.T, legacyRole string, allowFailure bool) {
	t.Helper()
	dir := t.TempDir()
	retry, release := filepath.Join(dir, "retry"), filepath.Join(dir, "release")
	handlers := filepath.Join(dir, "handlers")
	f := newTestFixture(t, fmt.Sprintf(`
name: live-retry-mixed
type: graph
worker_selector: {role: owner}
handler_on:
  success:
    run: echo success >> %[2]s
  failure:
    run: echo failure >> %[2]s
  exit:
    run: echo exit >> %[2]s
steps:
  - id: stage
    action: dag.run
    with:
      dag: mixed-stage
    parallel:
      items:
        - SITE: failed
        - SITE: stable
  - id: hold
    run: |
      while [ ! -f %[1]s ]; do sleep 0.1; done
  - id: join
    depends: [stage, hold]
    run: echo joined
`, test.PosixQuote(release), test.PosixQuote(handlers)), withWorkerCount(0), withLogPersistence())
	defer f.cleanup()
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "mixed-stage", []byte(`
name: mixed-stage
type: graph
worker_selector: {role: stage}
params:
  - SITE: stable
steps:
  - id: fanout
    action: dag.run
    with:
      dag: mixed-leaf
    parallel:
      items:
        - SITE: "${params.SITE}"
          ITEM: target
        - SITE: "${params.SITE}"
          ITEM: control
        - SITE: "${params.SITE}"
          ITEM: hold
  - id: complete
    depends: [fanout]
    run: echo recovered
`))
	independent := ""
	if legacyRole == "leaf" {
		independent = "  - id: independent\n    run: '[ \"${params.SITE}\" != failed ] || [ \"${params.ITEM}\" != target ]'\n"
		if allowFailure {
			independent += "    continue_on:\n      failure: true\n"
		}
	}
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "mixed-leaf", []byte(fmt.Sprintf(`
name: mixed-leaf
type: graph
worker_selector: {role: leaf}
params:
  - SITE: stable
  - ITEM: control
steps:
  - id: work
    run: |
      if [ "${params.SITE}" = failed ] && [ "${params.ITEM}" = hold ]; then
        while [ ! -f %s ]; do sleep 0.1; done
      fi
      [ "${params.SITE}" != failed ] || [ "${params.ITEM}" != target ] || [ -f %s ]
%s`, test.PosixQuote(release), test.PosixQuote(retry), independent)))
	startLiveRetryWorker(t, f, "modern-owner", map[string]string{"role": "owner"}, f.coordinatorClient)
	for _, role := range []string{"stage", "leaf"} {
		client := &liveRetryWireClient{Client: f.coordinatorClient, legacy: role == legacyRole}
		startLiveRetryWorker(t, f, "initial-"+role, map[string]string{"role": role}, client)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	server := liveRetryHTTP(t, f)

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	rootStatus := f.waitForStatus(ir.Running, executionStatusTimeout())
	root := rootStatus.DAGRun()
	repo, ctx := f.coord.DAGRunRepository, f.coord.Context
	read := func(runID string) *ir.DAGRunStatus {
		attempt, err := repo.FindSubAttempt(ctx, root, runID)
		if err != nil {
			return nil
		}
		s, _ := attempt.ReadStatus(ctx)
		return s
	}
	var stage, target, stageControl, leafControl *ir.DAGRunStatus
	require.Eventually(t, func() bool {
		run, err := f.latestStoredStatus()
		if err != nil {
			return false
		}
		node, err := run.NodeByName("stage")
		if err != nil || node.Status != ir.NodeRunning || len(node.SubRuns) != 2 {
			return false
		}
		stage, stageControl = read(node.SubRuns[0].DAGRunID), read(node.SubRuns[1].DAGRunID)
		if stage == nil || stageControl == nil || stage.Status != ir.Running || stageControl.Status != ir.Succeeded {
			return false
		}
		fanout, err := stage.NodeByName("fanout")
		if err != nil || len(fanout.SubRuns) != 3 {
			return false
		}
		target, leafControl = read(fanout.SubRuns[0].DAGRunID), read(fanout.SubRuns[1].DAGRunID)
		return target != nil && target.Status == ir.Failed && target.FinishedAt != "" &&
			leafControl != nil && leafControl.Status == ir.Succeeded
	}, executionStatusTimeout(), 50*time.Millisecond)
	require.Equal(t, "initial-stage", stage.WorkerID)
	require.Equal(t, "initial-leaf", target.WorkerID)
	complete, err := stage.NodeByName("complete")
	require.NoError(t, err)
	require.Equal(t, ir.NodeNotStarted, complete.Status)

	submit := func() *test.Request {
		return server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", root.Name, root.ID), map[string]string{
			"dagRunId": root.ID, "subDAGRunId": target.DAGRunID, "stepName": "work",
		}).WithBasicAuth("live-retry-test", "test-password")
	}
	var conflict api.Error
	submit().ExpectStatus(http.StatusConflict).Send(t).Unmarshal(t, &conflict)
	if legacyRole == "stage" {
		require.Contains(t, conflict.Message, "does not support live retries")
		require.NoError(t, os.WriteFile(release, nil, 0o600))
		final := f.waitForStatus(ir.Failed, executionStatusTimeout())
		require.Equal(t, rootStatus.AttemptID, final.AttemptID)
		require.Equal(t, stage.AttemptID, read(stage.DAGRunID).AttemptID)
		require.Equal(t, target.AttemptID, read(target.DAGRunID).AttemptID)
		return
	}
	require.Contains(t, conflict.Message, "no compatible worker")
	require.Equal(t, stage.AttemptID, read(stage.DAGRunID).AttemptID)
	require.Equal(t, target.AttemptID, read(target.DAGRunID).AttemptID)

	startLiveRetryWorker(t, f, "modern-"+legacyRole, map[string]string{"role": legacyRole}, f.coordinatorClient)
	require.NoError(t, os.WriteFile(retry, nil, 0o600))
	submit().ExpectStatus(http.StatusOK).Send(t)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	wantRun, wantJoin, wantHandler := ir.PartiallySucceeded, ir.NodeSucceeded, "success"
	if !allowFailure {
		wantRun, wantJoin, wantHandler = ir.Failed, ir.NodeAborted, "failure"
	}
	final := f.waitForStatus(wantRun, executionStatusTimeout())
	require.Equal(t, rootStatus.AttemptID, final.AttemptID)
	join, err := final.NodeByName("join")
	require.NoError(t, err)
	require.Equal(t, wantJoin, join.Status)
	content, err := os.ReadFile(handlers)
	require.NoError(t, err)
	require.Equal(t, []string{wantHandler, "exit"}, strings.Fields(string(content)))

	recovered := read(stage.DAGRunID)
	leaf := read(target.DAGRunID)
	require.Equal(t, stage.AttemptID, recovered.AttemptID)
	require.Equal(t, wantRun, recovered.Status)
	require.Equal(t, wantRun, leaf.Status)
	require.Equal(t, "modern-leaf", leaf.WorkerID)
	failed, err := leaf.NodeByName("independent")
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, failed.Status)
	complete, err = recovered.NodeByName("complete")
	require.NoError(t, err)
	require.Equal(t, wantJoin, complete.Status)
	require.Equal(t, stageControl.AttemptID, read(stageControl.DAGRunID).AttemptID)
	require.Equal(t, leafControl.AttemptID, read(leafControl.DAGRunID).AttemptID)
	require.NotEqual(t, target.AttemptID, leaf.AttemptID)
}
