// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/stretchr/testify/assert"
)

func TestAgentCurrentAutoRetryCount(t *testing.T) {
	t.Parallel()

	t.Run("InitialAttemptStartsAtZero", func(t *testing.T) {
		t.Parallel()
		a := &Agent{}
		assert.Equal(t, 0, a.currentAutoRetryCount())
	})

	t.Run("RetryTargetPreservesPersistedCount", func(t *testing.T) {
		t.Parallel()
		a := &Agent{
			retryTarget: &ir.DAGRunStatus{AutoRetryCount: 1},
		}
		assert.Equal(t, 1, a.currentAutoRetryCount())
	})
}

// Only a retry that a person asked for counts as one: not the retry of a retry
// policy, nor a run that goes on after a person answered one of its steps.
func TestAgentPersonRetries(t *testing.T) {
	t.Parallel()

	queued := func(edit func(*ir.DAGRunStatus)) *ir.DAGRunStatus {
		status := &ir.DAGRunStatus{Status: ir.Failed, AutoRetryCount: 1}
		queue.QueueCheckpoint(status, false)
		edit(status)
		return status
	}
	parent := ir.NewDAGRunRef("parent", "run")
	for _, tc := range []struct {
		name  string
		agent *Agent
		want  bool
	}{
		{"first run", &Agent{}, false},
		{"retry", &Agent{retryTarget: &ir.DAGRunStatus{Status: ir.Failed, AutoRetryCount: 1}}, true},
		{"queued retry", &Agent{retryTarget: queued(func(*ir.DAGRunStatus) {})}, true},
		{"automatic retry", &Agent{retryTarget: queued(func(st *ir.DAGRunStatus) { st.AutoRetryCount++ })}, false},
		{"resume", &Agent{retryTarget: queued(func(st *ir.DAGRunStatus) { st.Resume = true })}, false},
		{"answer in a child run", &Agent{
			retryTarget: &ir.DAGRunStatus{Status: ir.Waiting},
			retryPath:   dagrun.RetryPath{Leaf: dagrun.RetryLeafResume},
		}, false},
		{"child run", &Agent{parentDAGRun: parent, retryTarget: &ir.DAGRunStatus{Status: ir.Failed}, callerPersonRetries: true}, true},
		{"child run of an automatic retry", &Agent{parentDAGRun: parent, retryTarget: &ir.DAGRunStatus{Status: ir.Failed}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.agent.personRetries())
		})
	}
}
