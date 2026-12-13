// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var attentionStart = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// attentionEvent is a change of a run that started at attentionStart.
func attentionEvent(name, id string, status ir.Status) *eventstore.DAGRunStatusSnapshot {
	return runEvent(name, id, status, attentionStart)
}

func runStatus(name, id string, status ir.Status) *ir.DAGRunStatus {
	return attentionEvent(name, id, status).DAGRunStatus()
}

// followedAttention returns runs that need the user, as kept once the run
// events are read, with a clock that the returned time sets.
func followedAttention() (*runAttention, *time.Time) {
	now := attentionStart
	kept := &runAttention{now: func() time.Time { return now }}
	kept.record(nil)
	return kept, &now
}

func loads(runs loadedRuns) func(context.Context, time.Time) (loadedRuns, error) {
	return func(context.Context, time.Time) (loadedRuns, error) { return runs, nil }
}

func everyone(string, ir.Labels) bool { return true }

// readAttention reads the runs that need the user as visible lets a caller
// see them.
func readAttention(kept *runAttention, load func(context.Context, time.Time) (loadedRuns, error), visible func(string, ir.Labels) bool) (openapiv1.DAGRunAttention, error) {
	waiting, failed, err := kept.read(context.Background(), load)
	if err != nil {
		return openapiv1.DAGRunAttention{}, err
	}
	return attentionLists(waiting, failed, visible), nil
}

// The first read loads the waiting runs and the failed latest runs. The run
// events then keep them: an approved run stops waiting, and a new run of a
// DAG clears its failure.
func TestRunAttentionFollowsRunEvents(t *testing.T) {
	t.Parallel()
	kept, _ := followedAttention()
	load := loads(loadedRuns{
		latest: []*ir.DAGRunStatus{
			runStatus("etl", "etl-2", ir.Failed),
			runStatus("deploy", "deploy-1", ir.Waiting),
			runStatus("report", "report-1", ir.Succeeded),
		},
		recent: []*ir.DAGRunStatus{
			runStatus("backup", "backup-1", ir.Waiting),
			// Not the latest run of its DAG, so not its failure.
			runStatus("etl", "etl-1", ir.Failed),
		},
	})

	attention, err := readAttention(kept, load, everyone)
	require.NoError(t, err)
	assert.Equal(t, []string{"backup-1", "deploy-1"}, runIDs(attention.Waiting))
	assert.Equal(t, []string{"etl-2"}, runIDs(attention.Failed))

	kept.record([]*eventstore.DAGRunStatusSnapshot{
		attentionEvent("deploy", "deploy-1", ir.Running),
		attentionEvent("etl", "etl-3", ir.Queued),
		attentionEvent("report", "report-2", ir.Failed),
	})
	attention, err = readAttention(kept, load, everyone)
	require.NoError(t, err)
	assert.Equal(t, []string{"backup-1"}, runIDs(attention.Waiting))
	assert.Equal(t, []string{"report-2"}, runIDs(attention.Failed))
	assert.Equal(t, 1, attention.FailedCount)
}

// A change that arrives while the runs load applies after them, so a run
// approved during the load does not stay waiting.
func TestRunAttentionAppliesChangesAfterLoad(t *testing.T) {
	t.Parallel()
	kept, _ := followedAttention()
	load := func(context.Context, time.Time) (loadedRuns, error) {
		kept.record([]*eventstore.DAGRunStatusSnapshot{attentionEvent("deploy", "deploy-1", ir.Running)})
		return loadedRuns{latest: []*ir.DAGRunStatus{runStatus("deploy", "deploy-1", ir.Waiting)}}, nil
	}

	attention, err := readAttention(kept, load, everyone)
	require.NoError(t, err)
	assert.Empty(t, attention.Waiting)
}

// A failure leaves the lists after the window, and a caller sees only the
// runs that it may see.
func TestRunAttentionDropsOldAndHiddenRuns(t *testing.T) {
	t.Parallel()
	kept, now := followedAttention()
	load := loads(loadedRuns{latest: []*ir.DAGRunStatus{
		runStatus("etl", "etl-1", ir.Failed),
		runStatus("service", "service-1", ir.Failed),
	}})
	visible := func(name string, _ ir.Labels) bool { return name != "service" }

	attention, err := readAttention(kept, load, visible)
	require.NoError(t, err)
	assert.Equal(t, []string{"etl-1"}, runIDs(attention.Failed))
	assert.Equal(t, 1, attention.FailedCount)

	*now = attentionStart.Add(attentionWindow + time.Minute)
	attention, err = readAttention(kept, load, visible)
	require.NoError(t, err)
	assert.Empty(t, attention.Failed)
}

// The runs load once while the run events are read, and again after the
// events restart, which may have missed changes. Before the events are read,
// a read fails rather than show runs that no event keeps.
func TestRunAttentionLoadsOncePerFollow(t *testing.T) {
	t.Parallel()
	kept := &runAttention{}
	loaded := 0
	load := func(context.Context, time.Time) (loadedRuns, error) {
		loaded++
		return loadedRuns{}, nil
	}

	_, err := readAttention(kept, load, everyone)
	require.ErrorIs(t, err, errAttentionNotFollowed)

	kept.record(nil)
	for range 2 {
		_, err = readAttention(kept, load, everyone)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, loaded)

	kept.forget()
	kept.record(nil)
	_, err = readAttention(kept, load, everyone)
	require.NoError(t, err)
	assert.Equal(t, 2, loaded)
}
