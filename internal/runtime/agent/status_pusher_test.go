// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/stretchr/testify/require"
)

type blockingStatusPusher struct {
	calls atomic.Int32
	errCh chan error
}

func (p *blockingStatusPusher) Push(ctx context.Context, _ ir.DAGRunStatus) error {
	p.calls.Add(1)
	<-ctx.Done()
	err := ctx.Err()
	p.errCh <- err
	return err
}

func TestPushStatusUsesBoundedContext(t *testing.T) {
	oldTimeout := remoteStatusPushTimeout
	remoteStatusPushTimeout = 25 * time.Millisecond
	t.Cleanup(func() {
		remoteStatusPushTimeout = oldTimeout
	})

	parentCtx, cancelParent := context.WithCancel(context.Background())
	cancelParent()

	pusher := &blockingStatusPusher{errCh: make(chan error, 1)}
	a := &Agent{statusPusher: pusher}

	done := make(chan error, 1)
	startedAt := time.Now()
	go func() {
		done <- a.pushStatus(parentCtx, ir.DAGRunStatus{})
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(time.Second):
		t.Fatal("pushStatus did not return after its timeout")
	}

	require.Less(t, time.Since(startedAt), time.Second)
	require.Equal(t, int32(1), pusher.calls.Load())
	require.ErrorIs(t, <-pusher.errCh, context.DeadlineExceeded)
}

type orderedStatusPusher struct {
	calls        atomic.Int32
	firstStarted chan struct{}
	releaseFirst chan struct{}

	mu       sync.Mutex
	statuses []ir.DAGRunStatus
}

func (p *orderedStatusPusher) Push(ctx context.Context, status ir.DAGRunStatus) error {
	if p.calls.Add(1) == 1 {
		close(p.firstStarted)
		select {
		case <-p.releaseFirst:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	p.mu.Lock()
	p.statuses = append(p.statuses, status)
	p.mu.Unlock()
	return nil
}

func (p *orderedStatusPusher) recordedStatuses() []ir.DAGRunStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ir.DAGRunStatus(nil), p.statuses...)
}

func TestRecordCurrentStatusPreservesSnapshotOrder(t *testing.T) {
	step := ir.Step{Name: "run-child"}
	plan, err := runtime.NewPlan(step)
	require.NoError(t, err)
	node := plan.Nodes()[0]
	node.SetStatus(ir.NodeRunning)

	pusher := &orderedStatusPusher{
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
	}
	a := &Agent{
		dag:          &ir.DAG{Name: "parent", Steps: []ir.Step{step}},
		dagRunID:     "parent-run",
		rootDAGRun:   ir.NewDAGRunRef("parent", "parent-run"),
		plan:         plan,
		runner:       runtime.New(&runtime.Config{}),
		statusPusher: pusher,
	}

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := a.recordCurrentStatus(t.Context(), nil)
		firstDone <- err
	}()
	<-pusher.firstStarted

	node.SetSubRuns([]runtime.SubDAGRun{{DAGRunID: "child-run", DAGName: "child"}})
	secondStarted := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		close(secondStarted)
		_, _, err := a.recordCurrentStatus(t.Context(), nil)
		secondDone <- err
	}()

	<-secondStarted
	close(pusher.releaseFirst)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)

	statuses := pusher.recordedStatuses()
	require.Len(t, statuses, 2)
	require.Len(t, statuses[0].Nodes, 1)
	require.Len(t, statuses[1].Nodes, 1)
	require.Empty(t, statuses[0].Nodes[0].SubRuns)
	require.Equal(t, "child-run", statuses[1].Nodes[0].SubRuns[0].DAGRunID)
}

type recordingStatusPusher struct {
	mu       sync.Mutex
	statuses []ir.DAGRunStatus
}

func (p *recordingStatusPusher) Push(_ context.Context, status ir.DAGRunStatus) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statuses = append(p.statuses, status)
	return nil
}

func (p *recordingStatusPusher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.statuses)
}

// A terminal status must stay unpublished while post-run work that can still
// change it is outstanding — here, a failure notification. Publishing early
// lets observers see an outcome the final write goes on to retract.
func TestRecordCurrentStatusWithheldWhileTerminalDelayed(t *testing.T) {
	step := ir.Step{Name: "done"}
	plan, err := runtime.NewPlan(step)
	require.NoError(t, err)
	plan.Nodes()[0].SetStatus(ir.NodeSucceeded)

	mail := &ir.MailConfig{From: "sender@example.com", To: []string{"recipient@example.com"}}
	pusher := &recordingStatusPusher{}
	a := &Agent{
		dag: &ir.DAG{
			Name:   "delayed",
			Steps:  []ir.Step{step},
			MailOn: &ir.MailOn{Success: true},
		},
		dagRunID:     "run-1",
		rootDAGRun:   ir.NewDAGRunRef("delayed", "run-1"),
		plan:         plan,
		runner:       runtime.New(&runtime.Config{}),
		reporter:     newReporter(nil, reporterConfig{InfoMail: mail}),
		statusPusher: pusher,
	}

	status, written, err := a.recordCurrentStatus(t.Context(), nil)
	require.NoError(t, err, "a withheld write is not a failure")
	require.False(t, written)
	require.Equal(t, ir.Succeeded, status.Status)
	require.Zero(t, pusher.count(), "terminal status was published before the notification completed")

	// Without a notification to wait for, the same status is published.
	a.dag.MailOn = nil
	_, written, err = a.recordCurrentStatus(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, written)
	require.Equal(t, 1, pusher.count())
}

// An answer to a command is saved at once, also when the run is about to wait or
// end, and never after the last status of the run.
func TestRecordAnswer(t *testing.T) {
	step := ir.Step{Name: "gate"}
	plan, err := runtime.NewPlan(step)
	require.NoError(t, err)
	plan.Nodes()[0].SetStatus(ir.NodeWaiting)
	pusher := &recordingStatusPusher{}
	a := &Agent{
		dag:          &ir.DAG{Name: "gated", Steps: []ir.Step{step}},
		dagRunID:     "run-1",
		rootDAGRun:   ir.NewDAGRunRef("gated", "run-1"),
		plan:         plan,
		runner:       runtime.New(&runtime.Config{}),
		statusPusher: pusher,
	}

	require.NoError(t, a.recordAnswer(t.Context(), nil))
	require.Equal(t, 1, pusher.count())
	require.Equal(t, ir.Running, pusher.statuses[0].Status)

	plan.Finish()
	require.ErrorIs(t, a.recordAnswer(t.Context(), nil), dagrun.ErrStepsEnded)
	require.Equal(t, 1, pusher.count())
}

// failingStatusPusher returns errs in turn, and then takes each status.
type failingStatusPusher struct {
	recordingStatusPusher
	errs []error
}

func (p *failingStatusPusher) Push(ctx context.Context, status ir.DAGRunStatus) error {
	if len(p.errs) > 0 {
		err := p.errs[0]
		p.errs = p.errs[1:]
		return err
	}
	return p.recordingStatusPusher.Push(ctx, status)
}

type rejectedPush struct{}

func (rejectedPush) Error() string                 { return "rejected" }
func (rejectedPush) AttemptRejectedReason() string { return "superseded" }

// A push that failed can have reached the coordinator, so it is repeated until the
// outcome is known. A rejection is one.
func TestRecordAnswerRepeatsPush(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		saved int
	}{
		"Unavailable": {errors.New("unavailable"), 1},
		"Rejected":    {rejectedPush{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			step := ir.Step{Name: "gate"}
			plan, err := runtime.NewPlan(step)
			require.NoError(t, err)
			pusher := &failingStatusPusher{errs: []error{tc.err}}
			a := &Agent{
				dag:          &ir.DAG{Name: "gated", Steps: []ir.Step{step}},
				dagRunID:     "run-1",
				rootDAGRun:   ir.NewDAGRunRef("gated", "run-1"),
				plan:         plan,
				runner:       runtime.New(&runtime.Config{}),
				statusPusher: pusher,
			}

			err = a.recordAnswer(t.Context(), nil)

			if tc.saved == 0 {
				require.ErrorIs(t, err, tc.err)
				// The rejection stops the run in the background. Wait for that
				// stop, so a failure in it fails this test and not a later one.
				stopped := a.requestStop(t.Context(), syscall.SIGTERM, true)
				require.NotNil(t, stopped)
				<-stopped
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.saved, pusher.count())
		})
	}
}

type unusedStepSecrets struct{}

func (unusedStepSecrets) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return "", nil
}

// Spec 103: a handler that runs after the steps fetches its registry secret
// while the attempt holds its lease, which a terminal status ends. The
// terminal status stays unpublished until the handlers have run.
func TestRecordCurrentStatusWithheldForHandlerSecret(t *testing.T) {
	step := ir.Step{Name: "done"}
	plan, err := runtime.NewPlan(step)
	require.NoError(t, err)
	plan.Nodes()[0].SetStatus(ir.NodeSucceeded)

	reg := secretref.Ref{Name: "REG", Ref: "prod/reg"}
	pusher := &recordingStatusPusher{}
	a := &Agent{
		dag: &ir.DAG{
			Name:            "handler-secret",
			Steps:           []ir.Step{step},
			Secrets:         []secretref.Ref{reg},
			SecretStepScope: true,
			HandlerOn:       ir.HandlerOn{Exit: &ir.Step{Name: "onExit", Secrets: []string{"REG"}}},
		},
		dagRunID:     "run-1",
		rootDAGRun:   ir.NewDAGRunRef("handler-secret", "run-1"),
		plan:         plan,
		runner:       runtime.New(&runtime.Config{}),
		statusPusher: pusher,
		runSecrets:   runctx.NewRunSecrets([]secretref.Ref{reg}, unusedStepSecrets{}, nil),
	}

	status, written, err := a.recordCurrentStatus(t.Context(), nil)
	require.NoError(t, err)
	require.False(t, written)
	require.Equal(t, ir.Succeeded, status.Status)
	require.Zero(t, pusher.count(), "terminal status was published before the handler fetched its secret")

	// A handler that lists no deferred secret does not hold the status back.
	a.dag.HandlerOn.Exit.Secrets = nil
	_, written, err = a.recordCurrentStatus(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, written)
	require.Equal(t, 1, pusher.count())
}
