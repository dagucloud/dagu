// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec036_mcp_execute_tool_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	pb "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestQueuedRetryUpgrade(t *testing.T) {
	legacy := os.Getenv("SPEC036_LEGACY_WORKER")
	current := test.Setup(t, test.WithBuiltExecutable()).Config.Paths.Executable
	for _, scenario := range []struct {
		name, binary string
		reported     bool
	}{
		{name: "legacy before first report", binary: legacy},
		{name: "legacy after first report", binary: legacy, reported: true},
		{name: "current before first report", binary: current},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if scenario.binary == "" {
				t.Skip("set SPEC036_LEGACY_WORKER to a pre-retry Dagu binary")
			}
			t.Parallel()
			ctx := t.Context()
			fixture := startRetryServices(t, scenario.binary)
			const name, runID, workerID = "retry_upgrade", "interrupted", "claiming-worker"
			counter := fixture.dagu.ProjectPath("executions")
			definition := fmt.Sprintf("queue: retry_queue\nworker_selector: {retry-test: 'yes'}\nsteps:\n  - name: count\n    run: %q\n",
				"echo ran >> "+test.PosixQuote(test.ShellPath(counter))+"; exit 1")
			fixture.dagu.WriteFile(name+".yaml", definition)
			conn, err := grpc.NewClient(fixture.coordinator, grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			rpc := pb.NewCoordinatorServiceClient(conn)
			labels := map[string]string{"retry-test": "yes"}
			if scenario.binary == current {
				_, err = rpc.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: workerID, Labels: labels, Stats: &pb.WorkerStats{}})
				require.NoError(t, err)
			}
			fixture.dagu.RunWithEnv(fixture.env, "enqueue", "--run-id="+runID, name+".yaml").ExpectExitCode(0)
			if scenario.binary == current {
				// A pre-upgrade worker acknowledges an ordinary start with
				// no token-reporting capability. The upgraded worker below
				// must receive the returned task and execute it exactly once.
				oldCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				first, err := rpc.Poll(oldCtx, &pb.PollRequest{WorkerId: workerID, PollerId: "old", Labels: labels})
				require.NoError(t, err)
				task := first.GetTask()
				require.NotNil(t, task)
				refused, err := rpc.AckTaskClaim(oldCtx, &pb.AckTaskClaimRequest{WorkerId: workerID, AttemptKey: task.AttemptKey, ClaimToken: task.ClaimToken})
				require.NoError(t, err)
				require.False(t, refused.Accepted)
				require.Contains(t, refused.Error, "upgrade worker")
			}
			seed := fixture.startWorker(t, "seed-worker", "yes")
			fixture.dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Failed")
			seed.Stop()
			require.Equal(t, 1, strings.Count(seed.FailureOutput(), "Executing remote task"))

			cfg := &config.Config{Paths: config.PathsConfig{DataDir: fixture.dataDir, DAGRunsDir: fixture.runsDir}}
			repo := persisfile.NewDAGRunRepository(cfg)
			stores := persisfile.NewServerStores(cfg)
			ref := ir.NewDAGRunRef(name, runID)
			read := func() *ir.DAGRunStatus {
				t.Helper()
				attempt, err := repo.FindAttempt(ctx, ref)
				require.NoError(t, err)
				saved, err := attempt.ReadStatusUncached(ctx)
				require.NoError(t, err)
				return saved
			}
			session := connectUpgradeMCP(t, fixture)
			_, err = rpc.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: workerID, Labels: labels, Stats: &pb.WorkerStats{}})
			require.NoError(t, err)
			require.False(t, callExecute(t, session, map[string]any{"action": "retry", "name": name, "dagRunId": runID}).IsError)
			pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			polled, err := rpc.Poll(pollCtx, &pb.PollRequest{WorkerId: workerID, PollerId: "poll", Labels: labels})
			require.NoError(t, err)
			task := polled.GetTask()
			require.NotNil(t, task)
			ack, err := rpc.AckTaskClaim(ctx, &pb.AckTaskClaimRequest{WorkerId: workerID, AttemptKey: task.AttemptKey, ClaimToken: task.ClaimToken})
			require.NoError(t, err)
			require.True(t, ack.Accepted, ack.Error)
			if scenario.reported {
				saved := read()
				saved.Status, saved.WorkerID, saved.Error, saved.FinishedAt = ir.Running, workerID, "", ""
				saved.AttemptKey, saved.ClaimKey = task.AttemptKey, task.AttemptKey
				wire, err := convert.DAGRunStatusToProto(saved)
				require.NoError(t, err)
				result, err := rpc.ReportStatus(ctx, &pb.ReportStatusRequest{WorkerId: workerID, Status: wire})
				require.NoError(t, err)
				require.True(t, result.Accepted, result.Error)
			}
			require.NoError(t, conn.Close())
			require.NoError(t, session.Close())
			fixture.stop()

			prior := read()
			require.NotEmpty(t, prior.QueuedAt)
			lease, err := stores.DAGRunLeaseStore.Get(ctx, task.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, task.ClaimToken, lease.ClaimToken)
			index, err := stores.ActiveDistributedRunStore.Get(ctx, task.AttemptKey)
			require.NoError(t, err)
			if scenario.binary == legacy {
				require.Empty(t, lease.QueuedAt)
				require.Empty(t, index.ClaimToken)
			} else {
				require.Equal(t, prior.QueuedAt, lease.QueuedAt)
				require.Equal(t, task.ClaimToken, index.ClaimToken)
			}

			// Run the production sweep on the same files. A short threshold
			// avoids waiting for the service's default lease expiry.
			const threshold = 600 * time.Millisecond
			startReaper := func() func() {
				reaper := coordinator.NewHandler(coordinator.HandlerConfig{
					DAGRunRepository: repo, DAGRunLeaseStore: stores.DAGRunLeaseStore,
					DispatchTaskStore: stores.DispatchTaskStore, WorkerHeartbeatStore: stores.WorkerHeartbeatStore,
					ActiveDistributedRunStore: stores.ActiveDistributedRunStore,
					StaleLeaseThreshold:       threshold, StaleHeartbeatThreshold: threshold,
				})
				reapCtx, stop := context.WithCancel(ctx)
				reaper.StartZombieDetector(reapCtx, 25*time.Millisecond)
				closeReaper := sync.OnceFunc(func() { stop(); reaper.WaitZombieDetector(); reaper.Close(context.Background()) })
				t.Cleanup(closeReaper)
				return closeReaper
			}
			removed := func() bool {
				_, le := stores.DAGRunLeaseStore.Get(ctx, task.AttemptKey)
				_, ie := stores.ActiveDistributedRunStore.Get(ctx, task.AttemptKey)
				return le == dispatch.ErrDAGRunLeaseNotFound && ie == dispatch.ErrActiveRunNotFound
			}
			stopReaper := startReaper()
			upgrade := func() *mcpsdk.ClientSession {
				fixture.dagu = fixture.dagu.WithBinary(current)
				fixture = launchRetryServices(t, fixture)
				return connectUpgradeMCP(t, fixture)
			}

			if scenario.reported || scenario.binary == current {
				require.Eventually(t, func() bool {
					return read().Status == ir.Failed && removed()
				}, 5*time.Second, 40*time.Millisecond)
				require.Equal(t, prior.QueuedAt, read().QueuedAt)
				require.Equal(t, dispatch.DistributedLeaseExpiredReason(workerID), read().Error)
				stopReaper()
				session := upgrade()
				next := fixture.startWorker(t, "upgraded-worker", "yes")
				result := callExecute(t, session, map[string]any{
					"action": "retry", "name": name, "dagRunId": runID, "wait": true, "waitTimeoutSeconds": 12,
				})
				require.False(t, result.IsError, "%+v", result)
				out := mcptest.StructuredMap(t, result)
				require.Equal(t, true, out["completed"])
				require.Equal(t, "failed", out["statusLabel"])
				require.NotEqual(t, prior.QueuedAt, read().QueuedAt)
				next.Stop()
				require.Equal(t, 1, strings.Count(next.FailureOutput(), "Executing remote task"))
				lines, err := os.ReadFile(counter)
				require.NoError(t, err)
				require.Len(t, strings.Fields(string(lines)), 2)
				t.Logf("confirmed claim recovered from %s; the next admission of the same run executed once", prior.Status)
				return
			}

			require.Never(t, func() bool { return read().Status != ir.Queued }, 3*threshold, 30*time.Millisecond)
			stopReaper()
			session = upgrade()
			action := func(action, id string, wait bool) *mcpsdk.CallToolResult {
				return callExecute(t, session, map[string]any{"action": action, "name": name, "dagRunId": id, "wait": wait})
			}
			activeRetry := action("retry", runID, true)
			requireExecuteError(t, activeRetry, "conflict", "")
			require.Contains(t, mcptest.StructuredMap(t, activeRetry)["message"], "legacy claim")
			require.False(t, action("stop", runID, false).IsError)
			fixture.dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Aborted")
			for _, wait := range []bool{false, true} {
				blocked := action("retry", runID, wait)
				requireExecuteError(t, blocked, "conflict", "")
				require.Contains(t, mcptest.StructuredMap(t, blocked)["message"], "wait for the lease to clear")
			}
			saved := read()
			require.Equal(t, ir.Aborted, saved.Status)
			require.Equal(t, prior.QueuedAt, saved.QueuedAt)
			gotLease, err := stores.DAGRunLeaseStore.Get(ctx, task.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, lease, gotLease)
			gotIndex, err := stores.ActiveDistributedRunStore.Get(ctx, task.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, index, gotIndex)
			outstanding, err := stores.DispatchTaskStore.HasOutstandingAttemptUncached(ctx, task.AttemptKey)
			require.NoError(t, err)
			require.False(t, outstanding)
			globalQueue := store.NewQueueStore(persisfile.NewCollection(filepath.Join(fixture.dataDir, "queue")))
			items, err := globalQueue.List(ctx, "retry_queue")
			require.NoError(t, err)
			require.Empty(t, items)
			startReaper()
			require.Eventually(t, removed, 5*time.Second, 40*time.Millisecond)
			attempt, err := repo.FindAttempt(ctx, ref)
			require.NoError(t, err)
			aborting, err := attempt.IsAborting(ctx)
			require.NoError(t, err)
			require.True(t, aborting)

			next := fixture.startWorker(t, "upgraded-worker", "yes")
			const freshID = "fresh-run-id"
			require.Eventually(t, func() bool {
				_, err := stores.WorkerHeartbeatStore.Get(ctx, "upgraded-worker")
				return err == nil
			}, 5*time.Second, 40*time.Millisecond)
			result := callExecute(t, session, map[string]any{
				"action": "start", "name": name, "dagRunId": freshID, "wait": true, "waitTimeoutSeconds": 12,
			})
			require.False(t, result.IsError, "%+v", result)
			out := mcptest.StructuredMap(t, result)
			require.Equal(t, true, out["completed"])
			require.Equal(t, "failed", out["statusLabel"])
			require.Equal(t, freshID, out["dagRunId"])
			next.Stop()
			require.Equal(t, 1, strings.Count(next.FailureOutput(), "Executing remote task"))
			lines, err := os.ReadFile(counter)
			require.NoError(t, err)
			require.Len(t, strings.Fields(string(lines)), 2)
			require.Equal(t, ir.Aborted, read().Status)
			t.Log("legacy claim preserved, both retries refused, and fresh ID claimed and executed exactly once")
		})
	}
}

func connectUpgradeMCP(t *testing.T, fixture retryServices) *mcpsdk.ClientSession {
	t.Helper()
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "upgrade-test", Version: "1"}, nil).
		Connect(mcptest.Context(t), &mcpsdk.StreamableClientTransport{Endpoint: fixture.baseURL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}
