// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestLiveRetryWorkerNamespace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options []runtime.ManagerOption
		legacy  bool
	}{
		{"unscoped", nil, true},
		{"default", []runtime.ManagerOption{runtime.WithManagerNamespace(namespace.DefaultName)}, true},
		{"other", []runtime.ManagerOption{runtime.WithManagerNamespace("finance")}, false},
		{"library", []runtime.ManagerOption{runtime.WithManagerNamespace(namespace.DefaultName), runtime.WithManagerLibrary()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := API{dagRunMgr: runtime.NewManager(nil, nil, &config.Config{}, tc.options...)}
			workers := []dispatch.WorkerHeartbeatRecord{{
				WorkerID: "worker", LiveRetryWithLeaf: true, LastHeartbeatAt: time.Now().UnixMilli(),
			}}
			require.Equal(t, tc.legacy, a.hasLiveRetryWorker(workers, "worker", nil))
			workers[0].Namespaces = true
			require.True(t, a.hasLiveRetryWorker(workers, "worker", nil))
		})
	}
}

type retryAuditCollection struct {
	persis.Collection
	onSubmit func(*persis.Record, dagrun.LiveRetry)
}

func (c retryAuditCollection) Create(ctx context.Context, rec *persis.Record) error {
	if err := c.Collection.Create(ctx, rec); err != nil {
		return err
	}
	var req dagrun.LiveRetry
	if json.Unmarshal(rec.Data, &req) == nil && req.State == dagrun.LiveRetryPending {
		c.onSubmit(rec, req)
	}
	return nil
}

func TestLiveRetryAudit(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"disconnect", "timeout", "accepted", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(auth.WithUser(t.Context(), &auth.User{ID: "user", Username: "operator"}))
			defer cancel()
			ctx = audit.WithSourceContext(ctx, &audit.SourceContext{RequestID: "http-id", CorrelationID: "trace-id"})
			root := &ir.DAGRunStatus{Name: "root", DAGRunID: "run", AttemptID: "owner", Status: ir.Running,
				Nodes: []*ir.Node{{Step: ir.Step{Name: "invoke", SubDAG: &ir.SubDAG{Name: "child"}, Parallel: &ir.ParallelConfig{}}, Status: ir.NodeRunning}}}
			target := &ir.DAGRunStatus{Name: "child", DAGRunID: "child-id", Root: root.DAGRun(), Parent: root.DAGRun(),
				Status: ir.Failed, FinishedAt: time.Now().UTC().Format(time.RFC3339),
				Nodes: []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed}}}
			records := file.NewCollection(t.TempDir())
			var id string
			repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
				LiveRetries: retryAuditCollection{records, func(record *persis.Record, req dagrun.LiveRetry) {
					id = req.ID
					if mode == "disconnect" {
						cancel()
						return
					}
					req.State = dagrun.LiveRetryAccepted
					if mode == "rejected" {
						req.State = dagrun.LiveRetryRejected
						req.Reason = "child busy"
					}
					if mode == "timeout" {
						req.State = dagrun.LiveRetryAuthorized
						req.DecisionDeadline = time.Now().Add(-time.Minute)
					}
					data, err := json.Marshal(req)
					require.NoError(t, err)
					require.NoError(t, records.CompareAndSwap(ctx, record.ID, record.Data, data))
				}},
			})
			_, err := repo.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, time.Now(), root.DAGRunID, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			child, err := repo.CreateAttempt(ctx, &ir.DAG{Name: target.Name}, time.Now(), target.DAGRunID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root.DAGRun()})
			require.NoError(t, err)
			target.AttemptID = child.ID()
			require.NoError(t, child.Open(ctx))
			require.NoError(t, child.Write(ctx, *target))
			require.NoError(t, child.Close(ctx))
			store := &restAuditStore{}
			a := &API{dagRunRepository: repo, auditService: audit.New(store)}
			path := dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "invoke", RunID: target.DAGRunID}}, Step: "work"}
			runs := []stepRetryRun{{status: root, node: root.Nodes[0]}, {status: target, node: target.Nodes[0], attempt: child}}
			err = a.retryLiveChild(ctx, path, runs, true, true)
			want := "unconfirmed"
			switch mode {
			case "disconnect":
				require.ErrorIs(t, err, context.Canceled)
				_, err = repo.LiveRetryInbox().Claim(t.Context(), root.DAGRun(), id, "", "")
				require.NoError(t, err)
			case "timeout":
				var timeout *Error
				require.ErrorAs(t, err, &timeout)
				require.Equal(t, http.StatusGatewayTimeout, timeout.HTTPStatus)
			case "accepted":
				require.NoError(t, err)
				want = "accepted"
			case "rejected":
				require.ErrorContains(t, err, "child busy")
				want = "rejected"
			}
			require.Len(t, store.entries, 1)
			entry := store.entries[0]
			require.Equal(t, "operator", entry.Username)
			require.Equal(t, "dag_retry", entry.Action)
			require.Equal(t, "trace-id", entry.CorrelationID)
			var details map[string]any
			require.NoError(t, json.Unmarshal([]byte(entry.Details), &details))
			require.Equal(t, want, details["outcome"])
			require.Equal(t, "http-id", details["request_id"])
			require.Equal(t, id, details["live_retry_id"])
			require.Equal(t, target.AttemptID, details["target_attempt_id"])
			require.Equal(t, "child-id", details["sub_dag_run_id"])
			require.Equal(t, "work", details["step_name"])
			require.Equal(t, true, details["include_downstream"])
			require.Equal(t, true, details["bypass_preconditions"])
		})
	}
}

func TestLiveRetryOwnerGone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root", "root-run")
	middle := ir.NewDAGRunRef("middle", "middle-run")
	leaf := ir.NewDAGRunRef("leaf", "leaf-run")
	var requests []dagrun.LiveRetry
	records := file.NewCollection(t.TempDir())
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		LiveRetries: retryAuditCollection{records, func(record *persis.Record, req dagrun.LiveRetry) {
			requests = append(requests, req)
			req.State, req.Reason = dagrun.LiveRetryRejected, dagrun.LiveRetryOwnerGone
			data, err := json.Marshal(req)
			require.NoError(t, err)
			require.NoError(t, records.CompareAndSwap(ctx, record.ID, record.Data, data))
		}},
	})
	store := func(ref, parent, child ir.DAGRunRef) dagrun.Attempt {
		t.Helper()
		var opts persis.DAGRunCreateAttemptOptions
		if ref != root {
			opts.RootDAGRun = root
		}
		node := &ir.Node{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed}
		if !child.Zero() {
			node.Step = ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}, Parallel: &ir.ParallelConfig{}}
			node.SubRuns = []ir.SubDAGRun{{DAGRunID: child.ID, DAGName: child.Name}}
			node.Status = ir.NodeRunning
		}
		attempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: ref.Name, Steps: []ir.Step{node.Step}}, time.Now(), ref.ID, opts)
		require.NoError(t, err)
		status := ir.DAGRunStatus{Root: root, Parent: parent, Name: ref.Name, DAGRunID: ref.ID,
			AttemptID: attempt.ID(), Status: ir.Running, Nodes: []*ir.Node{node}}
		if ref == leaf {
			status.Status, status.FinishedAt = ir.Failed, time.Now().Format(time.RFC3339)
		}
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	rootAttempt := store(root, ir.DAGRunRef{}, middle)
	middleAttempt := store(middle, root, leaf)
	leafAttempt := store(leaf, middle, ir.DAGRunRef{})
	source, err := rootAttempt.ReadStatus(ctx)
	require.NoError(t, err)
	dag, err := rootAttempt.ReadDAG(ctx)
	require.NoError(t, err)
	a := &API{dagRunRepository: repo, config: &config.Config{}, authService: struct{ AuthService }{}}
	denied := auth.WithUser(ctx, &auth.User{Role: auth.RoleViewer})
	_, _, err = a.resolveStepRetry(denied, root, dag, source, "work", leaf.ID, false)
	require.ErrorIs(t, err, errInsufficientPermissions)

	user := &auth.User{Role: auth.RoleAdmin}
	ctx = auth.WithUser(ctx, user)
	path, runs, err := a.resolveStepRetry(ctx, root, dag, source, "work", leaf.ID, false)
	require.NoError(t, err)
	// A lost owner never transfers the retry to an outer invocation.
	var conflict *Error
	require.ErrorAs(t, a.retryLiveChild(ctx, path, runs, false, false), &conflict)
	require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
	require.Len(t, requests, 1)
	require.Equal(t, middle, requests[0].Owner)
	require.Equal(t, leafAttempt.ID(), requests[0].ChildAttempt)
	require.Equal(t, path.Hops[1:], requests[0].Path.Hops)

	rewriteStatus(t, middleAttempt, func(status *ir.DAGRunStatus) {
		status.Status, status.FinishedAt = ir.Failed, time.Now().Format(time.RFC3339)
		status.Nodes[0].Status = ir.NodeFailed
	})
	_, _, err = a.resolveStepRetry(denied, root, dag, source, "work", leaf.ID, false)
	require.ErrorIs(t, err, errInsufficientPermissions)
	path, runs, err = a.resolveStepRetry(ctx, root, dag, source, "work", leaf.ID, false)
	require.NoError(t, err)
	require.ErrorAs(t, a.retryLiveChild(ctx, path, runs, false, false), &conflict)
	require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
	require.Contains(t, conflict.Message, `step "call" is no longer running`)
	require.Len(t, requests, 1)

	rewriteStatus(t, leafAttempt, func(status *ir.DAGRunStatus) { status.Nodes = nil })
	_, _, err = a.resolveStepRetry(ctx, root, dag, source, "work", leaf.ID, false)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, http.StatusNotFound, conflict.HTTPStatus)
	rewriteStatus(t, leafAttempt, func(status *ir.DAGRunStatus) { status.AttemptID = "replacement" })
	require.ErrorAs(t, a.retryLiveChild(ctx, path, runs, false, false), &conflict)
	require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
	require.Len(t, requests, 1)
}

func TestLiveRetryFallbackAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root", "run")
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	_, err := repo.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	child, err := repo.CreateAttempt(ctx, &ir.DAG{Name: "child"}, time.Now(), "child-run", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, child.Open(ctx))
	require.NoError(t, child.Write(ctx, ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-run", Root: root, Parent: root, AttemptID: "reported", Status: ir.Failed,
	}))
	require.NoError(t, child.Close(ctx))
	server := &API{dagRunRepository: repo}
	require.NoError(t, server.checkLiveRetryTarget(ctx, root, "child-run", "reported"))
	var conflict *Error
	require.ErrorAs(t, server.checkLiveRetryTarget(ctx, root, "child-run", child.ID()), &conflict)
	require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
}

func TestLiveRetryDuplicate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	open := func() *persis.LiveRetryInbox {
		return testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
		}).LiveRetryInbox()
	}
	first, second := open(), open()
	req := dagrun.LiveRetry{
		ID: "first", State: dagrun.LiveRetryPending, Root: ir.NewDAGRunRef("root", "run"),
		Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{RunID: "child"}}, Step: "work"},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := new(API).waitForLiveRetry(ctx, first, req)
		done <- err
	}()
	require.Eventually(t, func() bool {
		_, err := second.Get(t.Context(), req.Root, req.ID)
		return err == nil
	}, 3*time.Second, 10*time.Millisecond)

	duplicate := req
	duplicate.ID, duplicate.OwnerWorker, duplicate.IncludeDownstream = "duplicate", "worker", true
	checkDuplicate := func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := new(API).waitForLiveRetry(ctx, second, duplicate)
		var conflict *Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
		_, err = first.Get(t.Context(), req.Root, duplicate.ID)
		require.ErrorIs(t, err, persis.ErrNotFound)
	}
	checkDuplicate()
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	// A disconnected HTTP caller does not withdraw an owner's offer.
	checkDuplicate()
	_, err := first.Reject(t.Context(), req.Root, req.ID, "", dagrun.LiveRetryPending, dagrun.LiveRetryOwnerGone)
	require.NoError(t, err)
	// A different owner can take the next request immediately.
	duplicate.State = dagrun.LiveRetryAccepted
	answer, err := new(API).waitForLiveRetry(t.Context(), second, duplicate)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryAccepted, answer.State)
}

func TestWaitForLiveRetryDeadlines(t *testing.T) {
	t.Parallel()
	for _, state := range []dagrun.LiveRetryState{dagrun.LiveRetryPending, dagrun.LiveRetryClaimed, dagrun.LiveRetryAuthorized} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			repo := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
				LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
			})
			req := dagrun.LiveRetry{
				ID: "request", State: state, Root: ir.NewDAGRunRef("root", "run"),
				CreatedAt: time.Now().Add(-time.Minute),
			}
			inbox := repo.LiveRetryInbox()
			answer, err := new(API).waitForLiveRetry(t.Context(), inbox, req)
			switch state {
			case dagrun.LiveRetryPending:
				require.NoError(t, err)
				require.Equal(t, dagrun.LiveRetryRejected, answer.State)
				require.Equal(t, dagrun.LiveRetryPickupTimeout, answer.Reason)
			case dagrun.LiveRetryClaimed:
				require.NoError(t, err)
				require.Equal(t, dagrun.LiveRetryRejected, answer.State)
				require.Equal(t, dagrun.LiveRetryOwnerGone, answer.Reason)
			case dagrun.LiveRetryAuthorized:
				var timeout *Error
				require.ErrorAs(t, err, &timeout)
				require.Equal(t, http.StatusGatewayTimeout, timeout.HTTPStatus)
				require.Equal(t, dagrun.LiveRetryAuthorized, answer.State)
			case dagrun.LiveRetryAccepted, dagrun.LiveRetryRejected:
				t.Fatalf("unexpected terminal state in deadline test: %s", state)
			}
			persisted, err := inbox.Get(t.Context(), req.Root, req.ID)
			if state == dagrun.LiveRetryAuthorized {
				require.NoError(t, err)
				require.Equal(t, answer.State, persisted.State)
			} else {
				require.ErrorIs(t, err, persis.ErrNotFound)
			}
		})
	}
}

type failedRetryRejection struct{ persis.Collection }

func (failedRetryRejection) CompareAndSwap(context.Context, string, []byte, []byte) error {
	return errors.New("retry storage unavailable")
}

func TestWaitForLiveRetryRejectionFailure(t *testing.T) {
	t.Parallel()
	inbox := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		LiveRetries: failedRetryRejection{file.NewCollection(filepath.Join(t.TempDir(), "inbox"))},
	}).LiveRetryInbox()
	req := dagrun.LiveRetry{
		ID: "request", State: dagrun.LiveRetryPending, Root: ir.NewDAGRunRef("root", "run"),
		CreatedAt: time.Now().Add(-time.Minute),
	}
	answer, err := new(API).waitForLiveRetry(t.Context(), inbox, req)
	require.ErrorContains(t, err, "retry storage unavailable")
	require.Empty(t, answer.State)
	persisted, err := inbox.Get(t.Context(), req.Root, req.ID)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryPending, persisted.State)
}

func TestWaitForLiveRetryTerminalRetention(t *testing.T) {
	t.Parallel()
	for _, worker := range []string{"", "worker"} {
		inbox := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(t.TempDir(), "inbox")),
		}).LiveRetryInbox()
		req := dagrun.LiveRetry{
			ID: "request", State: dagrun.LiveRetryAccepted, Root: ir.NewDAGRunRef("root", "run"),
			OwnerWorker: worker,
		}
		answer, err := new(API).waitForLiveRetry(t.Context(), inbox, req)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryAccepted, answer.State)
		retained, err := inbox.Get(t.Context(), req.Root, req.ID)
		if worker == "" {
			require.ErrorIs(t, err, persis.ErrNotFound)
		} else {
			require.NoError(t, err)
			require.Equal(t, dagrun.LiveRetryAccepted, retained.State)
		}
	}
}
