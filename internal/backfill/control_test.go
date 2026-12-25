// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package backfill_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// control withdraws a queued run as a dequeue does, which removes it, and
// records the runs it stops.
func (f *dispatchFixture) control(stopped *[]string) backfill.RunControl {
	return backfill.RunControl{
		ReadRun: f.dispatcher.ReadRun,
		Withdraw: func(ctx context.Context, ref ir.DAGRunRef) error {
			return f.repository.RemoveDAGRun(ctx, ref, persis.DAGRunRemoveOptions{})
		},
		Stop: func(_ context.Context, ref ir.DAGRunRef) error {
			*stopped = append(*stopped, ref.ID)
			return nil
		},
	}
}

func (f *dispatchFixture) states(id string) []backfill.SlotState {
	f.t.Helper()
	report, err := backfill.Describe(f.ctx, f.store, f.dispatcher.ReadRun, f.record(id))
	require.NoError(f.t, err)
	var states []backfill.SlotState
	for _, slot := range report.Slots {
		states = append(states, slot.State)
	}
	return states
}

// Cancel withdraws the queued runs, so their slots count as missing again,
// lets a running one finish, and cancels the slots not reached.
func TestCancelWithdrawsQueuedRuns(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{MaxConcurrency: 2})
	f.tick()
	f.finish(f.queued[0], ir.Running)

	var stopped []string
	cancelled, err := f.service.Cancel(f.ctx, record.ID, f.control(&stopped), false)
	require.NoError(t, err)

	assert.Equal(t, backfill.StatusCancelled, cancelled.Status)
	assert.Empty(t, stopped)
	assert.Equal(t, []backfill.SlotState{backfill.SlotStateRunning, backfill.SlotStateCancelled, backfill.SlotStateCancelled}, f.states(record.ID))
	history, err := backfill.LoadHistory(f.ctx, f.repository, f.dag, f.sched, at(2, 2), at(2, 2))
	require.NoError(t, err)
	assert.Equal(t, backfill.SlotMissing, backfill.SlotStates([]time.Time{at(2, 2)}, f.sched, history)[0].Status)

	f.tick()
	assert.Len(t, f.queued, 2, "a cancelled backfill queues nothing more")
	_, err = f.service.Cancel(f.ctx, record.ID, f.control(&stopped), false)
	require.ErrorIs(t, err, backfill.ErrEnded)
}

func TestCancelStopsRunningRuns(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	f.tick()
	f.finish(f.queued[0], ir.Running)

	var stopped []string
	_, err := f.service.Cancel(f.ctx, record.ID, f.control(&stopped), true)
	require.NoError(t, err)
	assert.Equal(t, []string{f.queued[0]}, stopped)
}

// Resume after a failure runs the failed slot and those not reached again,
// with new runs.
func TestResumeRunsSlotsThatDidNotSucceed(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	f.tick()
	f.finish(f.queued[0], ir.Failed)
	f.tick()
	require.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)
	_, changed, dismissErr := f.service.Dismiss(f.ctx, record.ID, "alice")
	require.NoError(t, dismissErr)
	require.True(t, changed)

	req := backfill.ResumeRequest{ID: record.ID, DAG: f.dag, Schedule: f.sched, DryRun: true}
	var stopped []string
	preview, err := f.service.Resume(f.ctx, req, f.control(&stopped))
	require.NoError(t, err)
	assert.Equal(t, []backfill.Action{backfill.ActionRun, backfill.ActionRun, backfill.ActionRun}, actions(preview.Plan))

	req.DryRun = false
	resumed, err := f.service.Resume(f.ctx, req, f.control(&stopped))
	require.NoError(t, err)
	assert.Equal(t, preview.Plan.Revision, resumed.Plan.Revision, "the dry run shows the resume")
	require.NotNil(t, resumed.Record)
	assert.True(t, resumed.Record.Open())
	assert.False(t, f.record(record.ID).Dismissed())
	assert.Equal(t, 1, resumed.Record.Generation)

	f.tick()
	require.Len(t, f.queued, 2)
	assert.Equal(t, backfill.RunID(resumed.Record, at(1, 2)), f.queued[1], "the slot gets a new run")
	assert.NotEqual(t, f.queued[0], f.queued[1])
}

// A backfill of a DAG that now sets disabled: true does not resume until the
// DAG is enabled again.
func TestResumeRefusesADisabledDAG(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	f.tick()
	f.finish(f.queued[0], ir.Failed)
	f.tick()
	require.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)

	disabled := *f.dag
	disabled.Disabled = true
	var stopped []string
	_, err := f.service.Resume(f.ctx, backfill.ResumeRequest{ID: record.ID, DAG: &disabled, Schedule: f.sched}, f.control(&stopped))
	require.ErrorIs(t, err, backfill.ErrInvalidRequest)
	require.ErrorIs(t, err, ir.ErrDAGDisabled)
	assert.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)
}

// A resume of a DAG edited since the backfill started says so, and marks the
// slot whose run, still active, runs the earlier definition. The slots it
// queues again run the current one.
func TestResumeOfAnEditedDAG(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{MaxConcurrency: 2})
	f.tick()
	require.Len(t, f.queued, 2)
	f.finish(f.queued[0], ir.Running)

	edited, err := spec.LoadYAML(f.ctx, []byte("name: etl\nschedule: \"0 2 * * *\"\nsteps:\n  - run: echo edited\n"))
	require.NoError(t, err)
	edited.SourceFile, edited.IdentityFile = "/dags/moved/..data-v2/etl.yaml", "/dags/moved/etl.yaml"
	var stopped []string
	resumed, err := f.service.Resume(f.ctx, backfill.ResumeRequest{ID: record.ID, DAG: edited, Schedule: f.sched}, f.control(&stopped))
	require.NoError(t, err)
	assert.True(t, resumed.Plan.DefinitionChanged)
	assert.Equal(t, "/dags/moved/etl.yaml", resumed.Record.SourceFile, "the file of the current definition")
	planJSON, err := json.Marshal(resumed.Plan)
	require.NoError(t, err)
	assert.Contains(t, string(planJSON), `"definitionChanged":true`)
	assert.Contains(t, resumed.Plan.Warnings(backfill.WarningInput{SchedulerRunning: true}),
		"The DAG's definition changed since the backfill started: new runs run the current one, and active runs keep theirs.")

	f.tick()
	f.finish(f.queued[2], ir.Succeeded)
	// The tick records how the run ended, so the report reads its digest
	// from the progress event rather than from the run.
	f.tick()
	report, err := backfill.Describe(f.ctx, f.store, f.dispatcher.ReadRun, f.record(record.ID))
	require.NoError(t, err)
	assert.True(t, report.Slots[0].OtherDefinition, "the active run runs the earlier definition")
	assert.Equal(t, backfill.SlotStateSucceeded, report.Slots[1].State)
	assert.False(t, report.Slots[1].OtherDefinition, "the slot queued again runs the current definition")
}

// Resume on an open backfill withdraws its queued runs and continues with the
// new concurrency.
func TestResumeAnOpenBackfill(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{MaxConcurrency: 2})
	f.tick()
	require.Len(t, f.queued, 2)

	var stopped []string
	resumed, err := f.service.Resume(f.ctx, backfill.ResumeRequest{
		ID: record.ID, DAG: f.dag, Schedule: f.sched, MaxConcurrency: 3,
	}, f.control(&stopped))
	require.NoError(t, err)
	require.NotNil(t, resumed.Record)
	assert.Equal(t, 3, resumed.Record.Options.MaxConcurrency)
	assert.Len(t, resumed.Record.Slots, 3)

	f.tick()
	assert.Len(t, f.queued, 5, "every slot gets a new run at once")
}

// A resume keeps following a run that is still active: it counts against the
// concurrency and decides how its slot ends.
func TestResumeKeepsActiveRuns(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{MaxConcurrency: 2})
	f.tick()
	require.Len(t, f.queued, 2)
	f.finish(f.queued[0], ir.Running)

	var stopped []string
	resumed, err := f.service.Resume(f.ctx, backfill.ResumeRequest{ID: record.ID, DAG: f.dag, Schedule: f.sched}, f.control(&stopped))
	require.NoError(t, err)
	require.NotNil(t, resumed.Record)
	assert.Len(t, resumed.Record.Slots, 3)
	assert.Equal(t, []backfill.SlotState{backfill.SlotStateRunning, backfill.SlotStatePending, backfill.SlotStatePending}, f.states(record.ID))

	f.tick()
	assert.Len(t, f.queued, 3, "the running run takes one place of two")
	f.finish(f.queued[0], ir.Failed)
	assert.Equal(t, backfill.SlotStateFailed, f.states(record.ID)[0])
}

// After a resume, a slot that gained a successful run since is skipped at
// its turn, whatever --rerun the backfill was submitted with.
func TestResumedBackfillSkipsSlotThatSucceededSince(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	result, err := f.service.Submit(f.ctx, backfill.SubmitRequest{
		Plan:    backfill.PlanRequest{DAG: f.dag, Schedule: f.sched, From: at(1, 0), To: at(3, 23), Rerun: backfill.RerunAll},
		Options: backfill.Options{From: at(1, 0), To: at(3, 23), Rerun: backfill.RerunAll, MaxConcurrency: 1, OnFailure: backfill.OnFailureStop},
	})
	require.NoError(t, err)
	record := result.Record
	f.tick()
	f.finish(f.queued[0], ir.Failed)
	f.tick()
	require.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)

	var stopped []string
	_, err = f.service.Resume(f.ctx, backfill.ResumeRequest{ID: record.ID, DAG: f.dag, Schedule: f.sched}, f.control(&stopped))
	require.NoError(t, err)
	require.NoError(t, f.write("live", at(2, 2), ir.Succeeded, ir.TriggerTypeScheduler, ""))

	f.tick()
	f.finish(f.queued[1], ir.Succeeded)
	f.tick()
	assert.Equal(t, backfill.SlotStateSkipped, f.states(record.ID)[1])
}

// A cancel that fails part way records the runs it withdrew, so they are not
// taken for failed runs.
func TestCancelRecordsRunsWithdrawnBeforeAFailure(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{MaxConcurrency: 3})
	f.tick()
	require.Len(t, f.queued, 3)

	var stopped []string
	control := f.control(&stopped)
	withdraw := control.Withdraw
	control.Withdraw = func(ctx context.Context, ref ir.DAGRunRef) error {
		if ref.ID == f.queued[1] {
			return errors.New("queue unavailable")
		}
		return withdraw(ctx, ref)
	}
	_, err := f.service.Cancel(f.ctx, record.ID, control, false)
	require.ErrorContains(t, err, "queue unavailable")
	assert.Equal(t, backfill.SlotStateCancelled, f.states(record.ID)[0])
	assert.True(t, f.record(record.ID).Open(), "the cancel did not finish")
}

// A retry that opens the backfill while a resume plans it makes the resume's
// plan stale: the resume writes nothing over the retry.
func TestResumeYieldsToARetryThatOpensTheBackfill(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	f.tick()
	runID := f.queued[0]
	f.finish(runID, ir.Failed)
	f.tick()
	require.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)

	var stopped []string
	history := f.service.History
	f.service.History = historyHook{HistoryReader: history, before: func() { f.retry(runID) }}
	req := backfill.ResumeRequest{ID: record.ID, DAG: f.dag, Schedule: f.sched}
	_, err := f.service.Resume(f.ctx, req, f.control(&stopped))
	f.service.History = history
	require.ErrorIs(t, err, backfill.ErrStalePlan)
	current := f.record(record.ID)
	assert.True(t, current.Open(), "the retry opened the backfill")
	assert.Zero(t, current.Generation, "the resume wrote nothing")
	report, err := backfill.Describe(f.ctx, f.store, f.dispatcher.ReadRun, current)
	require.NoError(t, err)
	assert.Equal(t, backfill.SlotStateQueued, report.Slots[0].State, "the backfill follows the retry")
}

// historyHook runs before once, as the history is first read.
type historyHook struct {
	backfill.HistoryReader
	before func()
}

func (h historyHook) SlotEvents(ctx context.Context, dag *ir.DAG, from, to time.Time) ([]persis.SlotEvent, error) {
	if h.before != nil {
		h.before()
	}
	return h.HistoryReader.SlotEvents(ctx, dag, from, to)
}

// A resume between a retry's queueing of the slot and the retry's start
// carries the retried run instead of planning a new run for its slot.
func TestResumeCarriesARunARetryIsAboutToStart(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	f.tick()
	runID := f.queued[0]
	f.finish(runID, ir.Failed)
	f.tick()
	require.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)
	_, changed, dismissErr := f.service.Dismiss(f.ctx, record.ID, "alice")
	require.NoError(t, dismissErr)
	require.True(t, changed)

	attempt, err := f.repository.FindAttempt(f.ctx, ir.NewDAGRunRef(f.dag.Name, runID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	// The retry has queued the slot again and not yet made the run active.
	require.NoError(t, backfill.FollowRetry(f.ctx, f.store, status, time.Now()))
	assert.False(t, f.record(record.ID).Dismissed())

	var stopped []string
	resumed, err := f.service.Resume(f.ctx, backfill.ResumeRequest{ID: record.ID, DAG: f.dag, Schedule: f.sched}, f.control(&stopped))
	require.NoError(t, err)
	require.NotNil(t, resumed.Record)
	assert.Equal(t, runID, resumed.Record.Slots[0].RunID, "the resumed backfill follows the retried run")
	assert.Equal(t, backfill.ActionSkipActive, actions(resumed.Plan)[0], "its slot gets no new run")
}

func TestDismiss(t *testing.T) {
	t.Parallel()
	f := newDispatchFixture(t)
	record := f.submit(backfill.Options{})
	_, changed, err := f.service.Dismiss(f.ctx, record.ID, "alice")
	require.ErrorIs(t, err, backfill.ErrOpen)
	assert.False(t, changed)
	f.tick()
	f.finish(f.queued[0], ir.Failed)
	f.tick()
	summary, ok := f.summary(record.ID)
	require.True(t, ok)

	_, changed, err = f.service.Dismiss(f.ctx, record.ID, "alice")
	require.NoError(t, err)
	require.True(t, changed)
	want := backfill.Dismissal{At: f.clock.UTC(), By: "alice"}
	assert.Equal(t, want, f.record(record.ID).Dismissal)
	_, ok = f.summary(record.ID)
	assert.False(t, ok)

	require.NoError(t, f.store.SaveSummary(f.ctx, summary))
	f.clock = f.clock.Add(time.Minute)
	_, changed, err = f.service.Dismiss(f.ctx, record.ID, "bob")
	require.NoError(t, err)
	assert.False(t, changed)
	_, ok = f.summary(record.ID)
	assert.False(t, ok)
	assert.Equal(t, want, f.record(record.ID).Dismissal)
	assert.Equal(t, backfill.StatusFailed, f.record(record.ID).Status)
}

func TestDismissOtherOutcomes(t *testing.T) {
	t.Parallel()
	for _, status := range []backfill.Status{backfill.StatusSucceeded, backfill.StatusCancelled} {
		f := newDispatchFixture(t)
		record := f.submit(backfill.Options{})
		require.NoError(t, f.store.End(f.ctx, record.ID, status, f.clock))
		_, changed, err := f.service.Dismiss(f.ctx, record.ID, "alice")
		require.NoError(t, err)
		assert.False(t, changed)
		assert.False(t, f.record(record.ID).Dismissed())
	}
}
