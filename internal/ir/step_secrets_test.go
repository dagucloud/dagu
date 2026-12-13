// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
)

// A DAG has an agent.run step when a step, a handler or a step in the body of
// a foreach step is one.
func TestHasAgentRunStep(t *testing.T) {
	t.Parallel()

	agent := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude"}}
	check := ir.Step{Name: "check"}
	for name, tc := range map[string]struct {
		dag  *ir.DAG
		want bool
	}{
		"nil":          {nil, false},
		"no agent":     {&ir.DAG{Steps: []ir.Step{check}}, false},
		"step":         {&ir.DAG{Steps: []ir.Step{check, agent}}, true},
		"handler":      {&ir.DAG{Steps: []ir.Step{check}, HandlerOn: ir.HandlerOn{Exit: &agent}}, true},
		"foreach body": {&ir.DAG{Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{agent}}}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.dag.HasAgentRunStep())
		})
	}
}

// A run needs a sandbox when its only agent.run step is in a step, a handler,
// a foreach body or a local DAG, and not without one.
func TestNeedsSandbox(t *testing.T) {
	t.Parallel()

	for _, agent := range []bool{true, false} {
		step := ir.Step{Name: "verify"}
		if agent {
			step.AgentRun = &ir.AgentRun{Provider: "claude"}
		}
		build := ir.Step{Name: "build"}
		for name, dag := range map[string]*ir.DAG{
			"step":         {Steps: []ir.Step{build, step}},
			"handler":      {Steps: []ir.Step{build}, HandlerOn: ir.HandlerOn{Exit: &step}},
			"foreach body": {Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{step}}}}},
			"local DAG":    {Steps: []ir.Step{build}, LocalDAGs: map[string]*ir.DAG{"child": {Steps: []ir.Step{step}}}},
		} {
			assert.Equal(t, agent, dag.NeedsSandbox(), "%s, agent.run %v", name, agent)
		}
	}
	assert.False(t, (*ir.DAG)(nil).NeedsSandbox())
}
