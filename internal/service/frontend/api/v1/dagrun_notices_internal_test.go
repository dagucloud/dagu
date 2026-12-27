// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var noticesStart = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func everyone(string, ir.Labels) bool { return true }

// noticedRuns returns each change as "id status".
func noticedRuns(notices openapiv1.DAGRunNotices) []string {
	runs := make([]string, 0, len(notices.Changes))
	for _, change := range notices.Changes {
		runs = append(runs, fmt.Sprintf("%s %d", change.Run.DagRunId, change.Run.Status))
	}
	return runs
}

// The changes show the newest first, each with a later time than the one
// before it, also within one millisecond. Only an unsuccessful end tells of
// its failed step, and a change that is not a start, a wait or an end is
// left out.
func TestRunNoticesKeepChangesNewestFirst(t *testing.T) {
	t.Parallel()
	notices := &runNotices{now: func() time.Time { return noticesStart }}
	failed := runEvent("etl", "etl-1", ir.Failed, noticesStart)
	failed.Nodes = []eventstore.DAGRunNodeSnapshot{{StepName: "load", Status: ir.NodeFailed, Error: "exit status 1"}}

	notices.record([]*eventstore.DAGRunStatusSnapshot{
		runEvent("etl", "etl-1", ir.Running, noticesStart),
		failed,
		runEvent("report", "report-1", ir.NotStarted, noticesStart),
		runEvent("report", "report-1", ir.Succeeded, noticesStart),
	})

	read := notices.read(everyone)
	assert.Equal(t, []string{"report-1 4", "etl-1 2", "etl-1 1"}, noticedRuns(read))
	require.Len(t, read.Changes, 3)
	assert.Equal(t, "load", valueOf(read.Changes[1].Run.FailedStep))
	assert.Nil(t, read.Changes[0].Run.FailedStep)
	assert.Greater(t, read.Changes[0].ChangedAt, read.Changes[1].ChangedAt)
	assert.Greater(t, read.Changes[1].ChangedAt, read.Changes[2].ChangedAt)
}

// A change to waiting names the step that waits for a person, or the one on hold
// when none does; the later end of the run names none.
func TestRunNoticesNameTheWaitingStep(t *testing.T) {
	t.Parallel()
	notices := &runNotices{}
	waiting := runEvent("deploy", "deploy-1", ir.Waiting, noticesStart)
	waiting.Nodes = []eventstore.DAGRunNodeSnapshot{
		{StepName: "build", Status: ir.NodeOnHold},
		{StepName: "approve-prod", Status: ir.NodeWaiting},
	}
	held := runEvent("release", "release-1", ir.Waiting, noticesStart)
	held.Nodes = []eventstore.DAGRunNodeSnapshot{{StepName: "ship", Status: ir.NodeOnHold}}

	notices.record([]*eventstore.DAGRunStatusSnapshot{
		held,
		waiting,
		runEvent("deploy", "deploy-1", ir.Succeeded, noticesStart),
	})

	read := notices.read(everyone)
	require.Len(t, read.Changes, 3)
	assert.Nil(t, read.Changes[0].Run.WaitingStep)
	assert.Equal(t, "approve-prod", valueOf(read.Changes[1].Run.WaitingStep))
	assert.Nil(t, read.Changes[1].Run.OnHold)
	assert.Equal(t, "ship", valueOf(read.Changes[2].Run.WaitingStep))
	assert.True(t, valueOf(read.Changes[2].Run.OnHold))
}

// A change names the namespace that the request addresses, by its name and
// by the display name that text shows, so a client can tell the runs of a
// namespace apart; a request that names none addresses the default namespace.
func TestRunNoticesNameTheNamespace(t *testing.T) {
	t.Parallel()
	a := &API{dagRepository: persis.NewDAGRepository(noServiceDAGs{}, persis.DAGRepositoryOptions{})}
	a.runNotices.record([]*eventstore.DAGRunStatusSnapshot{runEvent("etl", "etl-1", ir.Failed, noticesStart)})

	weather := namespaceaccess.Access{Namespace: namespace.Namespace{Name: "weather", DisplayName: "Weather Team"}, Role: auth.RoleViewer}
	read := a.dagRunNotices(withNamespaceScope(t.Context(), weather))
	require.Len(t, read.Changes, 1)
	assert.Equal(t, "weather", read.Changes[0].Namespace)
	assert.Equal(t, "Weather Team", read.Changes[0].NamespaceDisplayName)

	read = a.dagRunNotices(t.Context())
	require.Len(t, read.Changes, 1)
	assert.Equal(t, namespace.DefaultName, read.Changes[0].Namespace)
	assert.Equal(t, namespace.DefaultName, read.Changes[0].NamespaceDisplayName)
}

// noServiceDAGs is a DAG store that holds no service DAG.
type noServiceDAGs struct {
	persis.DAGDefinitionStore
}

func (noServiceDAGs) ServiceDAGNames(context.Context) ([]string, error) {
	return nil, nil
}

// The notices keep the latest changes only, and a caller sees only the runs
// it may see.
func TestRunNoticesKeepTheLatestVisibleChanges(t *testing.T) {
	t.Parallel()
	notices := &runNotices{}
	for i := range runNoticeLimit + 1 {
		notices.record([]*eventstore.DAGRunStatusSnapshot{
			runEvent("etl", fmt.Sprintf("etl-%d", i), ir.Succeeded, noticesStart),
		})
	}
	notices.record([]*eventstore.DAGRunStatusSnapshot{runEvent("service", "service-1", ir.Failed, noticesStart)})

	read := notices.read(func(name string, _ ir.Labels) bool { return name != "service" })
	require.Len(t, read.Changes, runNoticeLimit-1)
	assert.Equal(t, fmt.Sprintf("etl-%d", runNoticeLimit), read.Changes[0].Run.DagRunId)
	assert.Equal(t, "etl-2", read.Changes[len(read.Changes)-1].Run.DagRunId)
}
