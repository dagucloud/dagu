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

// A run needs a sandbox when its only agent.run step with sandbox: true is in
// a step, a handler, a foreach body or a local DAG. An agent.run step without
// the sandbox, and a step that is no agent.run step, need none.
func TestNeedsSandbox(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		run  *ir.AgentRun
		want bool
	}{
		{"sandboxed agent", &ir.AgentRun{Provider: "claude", Sandbox: true}, true},
		{"agent without sandbox", &ir.AgentRun{Provider: "claude"}, false},
		{"no agent", nil, false},
	} {
		step := ir.Step{Name: "verify", AgentRun: tc.run}
		build := ir.Step{Name: "build"}
		for name, dag := range map[string]*ir.DAG{
			"step":         {Steps: []ir.Step{build, step}},
			"handler":      {Steps: []ir.Step{build}, HandlerOn: ir.HandlerOn{Exit: &step}},
			"foreach body": {Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{step}}}}},
			"local DAG":    {Steps: []ir.Step{build}, LocalDAGs: map[string]*ir.DAG{"child": {Steps: []ir.Step{step}}}},
		} {
			assert.Equal(t, tc.want, dag.NeedsSandbox(), "%s, %s", name, tc.name)
		}
	}
	assert.False(t, (*ir.DAG)(nil).NeedsSandbox())
}
