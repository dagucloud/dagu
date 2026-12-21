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
