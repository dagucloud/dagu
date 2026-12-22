// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func recordedCommand(t *testing.T, dir, name string, depends ...string) *Node {
	t.Helper()
	path := filepath.Join(dir, name+".log")
	require.NoError(t, os.WriteFile(path, []byte(name), 0600))
	log := execution.Log{Path: path, End: int64(len(name))}
	id := uuid.NewString()
	require.NoError(t, execution.History{}.Save(dir, execution.Record{ID: id, Step: name, Stdout: log, Stderr: log}))
	step := ir.Step{Name: name, Depends: depends}
	step.RetryPolicy.Limit = 2
	return NewNode(step, NodeState{Status: ir.NodeSucceeded, ExecutionID: id, ExecutionAttemptID: "source", ExecutionRetryLimit: step.RetryPolicy.Limit, Stdout: path, Stderr: path, RetryCount: 2})
}

func TestClearScope(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	b := recordedCommand(t, dir, "b", "a")
	side := recordedCommand(t, dir, "side")
	c := NewNode(ir.Step{Name: "c", Depends: []string{"side"}}, NodeState{Status: ir.NodeAborted, Error: ErrUpstreamFailed})
	p, err := NewClearPlan([]*Node{a, b, c, side})
	require.NoError(t, err)
	require.NoError(t, p.AddInferredDependency("b", "c"))
	g := newClearGraph(p.nodes, dir)
	in := ClearInput{AttemptID: "source", SourceStatus: ir.Running, StepName: "a", ExecutionID: a.State().ExecutionID}
	require.Contains(t, g.scope(p, in).Error, "Include downstream")
	in.IncludeDownstream = true
	preview := g.scope(p, in)
	require.Empty(t, preview.Error)
	require.Equal(t, []string{"a", "b"}, preview.Clear)
	require.Equal(t, []string{"c"}, preview.Recheck)
	in.Confirmation = preview.Confirmation
	delete(g.finished, b)
	require.NotEmpty(t, g.scope(p, in).Error, "terminal status before done")
	g.finished[b] = true
	g.active[b] = true
	require.NotEmpty(t, g.scope(p, in).Error)
	delete(g.active, b)
	for _, status := range []ir.NodeStatus{ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting} {
		b.SetStatus(status)
		require.NotEmpty(t, g.scope(p, in).Error)
	}
	b.SetStatus(ir.NodeSucceeded)
	dirs := map[string]string{"source": dir}
	in.SourceStatus = ir.Succeeded
	require.NotEmpty(t, p.PrepareClear(in, dirs, execution.History{}).Error, "mode changed")
	in.SourceStatus = ir.Running
	require.NoError(t, os.Remove(b.State().Stdout))
	require.NotEmpty(t, p.PrepareClear(in, dirs, execution.History{}).Error)
	require.Equal(t, in.ExecutionID, a.State().ExecutionID)
	require.Equal(t, ir.NodeSucceeded, b.Status())
	require.NoError(t, os.WriteFile(b.State().Stdout, []byte("b"), 0600))
	require.Empty(t, p.PrepareClear(in, dirs, execution.History{}).Error)
	require.Equal(t, ir.NodeNotStarted, c.Status())
	require.NoError(t, c.Error())
	require.Equal(t, 2, a.GetRetryCount())
	require.Equal(t, 2, a.Step().RetryPolicy.Limit)
	require.Equal(t, ir.NodeSucceeded, side.Status())
	require.NotEmpty(t, side.State().ExecutionID)
	require.NotEmpty(t, p.PrepareClear(in, dirs, execution.History{}).Error, "no replay")
}

func TestClearHistoryFailure(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "executions"), nil, 0600))
	n := NewNode(ir.Step{Name: "write"}, NodeState{Status: ir.NodeRunning})
	n.historyDir = dir
	finish := n.beginExecution("source")
	id := n.State().ExecutionID
	require.NotEmpty(t, id)
	finish(t.Context(), nil)
	n.SetStatus(ir.NodeSucceeded)
	require.Empty(t, n.State().ExecutionID)
	p, err := NewPlanFromNodes(n)
	require.NoError(t, err)
	g := newClearGraph(p.nodes, dir)
	require.NotEmpty(t, g.scope(p, ClearInput{StepName: "write", ExecutionID: id}).Error)
	require.Equal(t, ir.NodeSucceeded, n.Status())
}

func TestClearRetainedInputs(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	b := recordedCommand(t, dir, "b", "a")
	c := recordedCommand(t, dir, "c", "b")
	hold := NewNode(ir.Step{Name: "hold"}, NodeState{Status: ir.NodeRunning})
	p, err := NewPlanFromNodes(a, b, c, hold)
	require.NoError(t, err)
	g := newClearGraph(p.nodes, dir)
	r := New(&Config{AttemptDir: dir, CheckClearStop: func(context.Context) (bool, error) { return false, nil }})
	last := ClearInput{SourceStatus: ir.Running, AttemptID: "source", StepName: "c", ExecutionID: c.State().ExecutionID}
	last.Confirmation = g.scope(p, last).Confirmation
	require.NotEmpty(t, last.Confirmation)
	first := ClearInput{SourceStatus: ir.Running, AttemptID: "source", StepName: "a", ExecutionID: a.State().ExecutionID}
	first.Confirmation = g.scope(p, first).Confirmation
	require.Empty(t, g.handle(t.Context(), r, p, clearRequest{ctx: t.Context(), input: first}).Error)
	a.SetStatus(ir.NodeRunning)
	for _, status := range []ir.NodeStatus{ir.NodeRunning, ir.NodeSucceeded} {
		a.SetStatus(status)
		if status == ir.NodeSucceeded {
			a.inner.State.ExecutionID = uuid.NewString()
			g.finished[a] = true
		}
		require.Contains(t, g.scope(p, last).Error, "Include downstream")
		require.Contains(t, g.handle(t.Context(), r, p, clearRequest{ctx: t.Context(), input: last}).Error, `"b"`)
	}
	middle := ClearInput{SourceStatus: ir.Running, AttemptID: "source", StepName: "b", ExecutionID: b.State().ExecutionID, IncludeDownstream: true}
	middle.Confirmation = g.scope(p, middle).Confirmation
	require.NotEmpty(t, middle.Confirmation)
	a.inner.State.ExecutionID = uuid.NewString()
	require.NotEmpty(t, g.handle(t.Context(), r, p, clearRequest{ctx: t.Context(), input: middle}).Error)
	require.Equal(t, last.ExecutionID, c.State().ExecutionID)
}

func TestClearReblockedAfterRetry(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	side := NewNode(ir.Step{Name: "side"}, NodeState{Status: ir.NodeFailed})
	b := NewNode(ir.Step{Name: "b", Depends: []string{"a", "side"}}, NodeState{Status: ir.NodeAborted, UpstreamBlock: ErrUpstreamFailed.Error()})
	x := NewNode(ir.Step{Name: "x"}, NodeState{Status: ir.NodeFailed})
	dag := &ir.DAG{Name: "demo", WorkingDir: dir, Steps: []ir.Step{a.Step(), side.Step(), b.Step(), x.Step()}}
	// Run a native command without requiring Unix utilities on PATH.
	self, err := os.Executable()
	require.NoError(t, err)
	for _, i := range []int{0, 3} {
		dag.Steps[i].Commands = []ir.CommandEntry{{Command: self, Args: []string{"-test.run=^$"}}}
	}
	p, err := CreateStepRetryPlan(dag, []*Node{a, side, b, x}, "x")
	require.NoError(t, err)
	require.NoError(t, upstreamBlock(p), "historical block")
	g := newClearGraph(p.nodes, dir)
	r := New(&Config{DAGRunID: "run", LogDir: dir, AttemptDir: dir, CheckClearStop: func(context.Context) (bool, error) { return false, nil }})
	in := ClearInput{SourceStatus: ir.Running, AttemptID: "retry", StepName: "a", ExecutionID: a.State().ExecutionID}
	r.historyDirectory = func(context.Context, string) string { return dir }
	in.Confirmation = g.scope(p, in).Confirmation
	require.NotEmpty(t, in.Confirmation)
	require.Empty(t, g.handle(t.Context(), r, p, clearRequest{ctx: t.Context(), input: in}).Error)
	ctx := NewContext(t.Context(), dag, "run", filepath.Join(dir, "run.log"), WithAttemptID("retry"))
	require.ErrorIs(t, r.Run(ctx, p, nil), ErrUpstreamFailed)
	require.Equal(t, ir.NodeSucceeded, a.Status())
	require.Equal(t, ir.NodeSucceeded, x.Status())
	require.Equal(t, ir.NodeAborted, b.Status())
	require.Equal(t, ir.Failed, r.Status(ctx, p))
}

func TestClearIndependentFailure(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	b := recordedCommand(t, dir, "b")
	hold := NewNode(ir.Step{Name: "hold"}, NodeState{Status: ir.NodeRunning})
	p, err := NewPlanFromNodes(a, b, hold)
	require.NoError(t, err)
	r := New(&Config{AttemptDir: dir, CheckClearStop: func(context.Context) (bool, error) { return false, nil }})
	g := newClearGraph(p.nodes, dir)
	for _, n := range []*Node{a, b} {
		n.MarkError(context.DeadlineExceeded)
		r.recordStepFailure(n, context.DeadlineExceeded)
		r.finishNode(n, nil)
	}
	in := ClearInput{SourceStatus: ir.Running, AttemptID: "source", StepName: "b", ExecutionID: b.State().ExecutionID}
	in.Confirmation = g.scope(p, in).Confirmation
	require.Empty(t, g.handle(t.Context(), r, p, clearRequest{ctx: t.Context(), input: in}).Error)
	require.Equal(t, ir.NodeNotStarted, b.Status())
	require.Equal(t, ir.NodeFailed, a.Status())
	require.ErrorIs(t, r.lastError, context.DeadlineExceeded)
	require.EqualValues(t, 1, r.metrics.failedNodes)
}

func TestClearLiveAtomic(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	b := recordedCommand(t, dir, "b", "a")
	waiting := NewNode(ir.Step{Name: "waiting", Depends: []string{"a"}}, NodeState{})
	hold := NewNode(ir.Step{Name: "hold"}, NodeState{Status: ir.NodeRunning})
	p, err := NewPlanFromNodes(a, b, waiting, hold)
	require.NoError(t, err)
	g := newClearGraph(p.nodes, dir)
	in := ClearInput{SourceStatus: ir.Running, AttemptID: "source", StepName: "a", ExecutionID: a.State().ExecutionID}
	scope := g.scope(p, in)
	require.Empty(t, scope.Error)
	require.Equal(t, []string{"b"}, scope.Keep)
	require.Equal(t, []string{"waiting"}, scope.Recheck)
	in.IncludeDownstream = true
	in.Confirmation = g.scope(p, in).Confirmation
	require.NotEmpty(t, in.Confirmation)
	stopped := true
	r := New(&Config{AttemptDir: dir, CheckClearStop: func(context.Context) (bool, error) { return stopped, nil }})
	req := clearRequest{ctx: t.Context(), input: in}
	require.NotEmpty(t, g.handle(t.Context(), r, p, req).Error)
	require.Equal(t, in.ExecutionID, a.State().ExecutionID)
	stopped = false
	require.NoError(t, os.Remove(b.State().Stdout))
	require.Contains(t, g.handle(t.Context(), r, p, req).Error, "history unavailable")
	require.Equal(t, in.ExecutionID, a.State().ExecutionID)
	require.Equal(t, ir.NodeSucceeded, b.Status())
	require.Equal(t, ir.NodeRunning, hold.Status())
}

func TestClearStopBeforeDispatch(t *testing.T) {
	dir := t.TempDir()
	a := recordedCommand(t, dir, "a")
	b := recordedCommand(t, dir, "b", "a")
	p, err := NewClearPlan([]*Node{a, b})
	require.NoError(t, err)
	in := ClearInput{AttemptID: "source", SourceStatus: ir.Succeeded, StepName: "a", ExecutionID: a.State().ExecutionID, IncludeDownstream: true}
	dirs := map[string]string{"source": dir}
	in.Confirmation = p.PrepareClear(in, dirs, execution.History{}).Confirmation
	require.NotEmpty(t, in.Confirmation)
	require.Empty(t, p.PrepareClear(in, dirs, execution.History{}).Error)
	r := New(&Config{AttemptDir: dir, CheckClearStop: func(context.Context) (bool, error) { return true, nil }})
	r.runGraphLoop(t.Context(), p, p.nodes, nil)
	for _, n := range p.nodes {
		require.Equal(t, ir.NodeAborted, n.Status())
		require.Empty(t, n.State().ExecutionID)
		records, err := execution.History{}.List(dir, n.Name())
		require.NoError(t, err)
		require.Len(t, records, 1)
	}
}
