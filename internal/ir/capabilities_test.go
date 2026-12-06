// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

func TestRequiredCapabilities(t *testing.T) {
	t.Parallel()

	plain := &ir.DAG{Steps: []ir.Step{{Name: "a", AgentRun: &ir.AgentRun{Provider: "claude"}}}}
	assert.Empty(t, plain.RequiredCapabilities())
	_, needs := plain.DescribeMissingAIRelay()
	assert.False(t, needs)

	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "a"},
		{Name: "code_1", AgentRun: &ir.AgentRun{Provider: "claude", Connection: "cle1"}},
	}}
	assert.Equal(t, []string{ir.CapabilityAIRelay}, dag.RequiredCapabilities())
	text, needs := dag.DescribeMissingAIRelay()
	assert.True(t, needs)
	assert.Equal(t, `no worker supports the AI relay: the step "code_1" names the endpoint "cle1" (worker_too_old)`, text)

	onFailure := &ir.DAG{HandlerOn: ir.HandlerOn{Failure: &ir.Step{Name: "h", AgentRun: &ir.AgentRun{Provider: "claude", Connection: "cle1"}}}}
	assert.Equal(t, []string{ir.CapabilityAIRelay}, onFailure.RequiredCapabilities())
}

// A step in the body of a foreach step that names an endpoint needs the
// capability too.
func TestRequiredCapabilitiesOfAForeachBody(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{{
		Name: "each",
		Foreach: &ir.ForeachConfig{Steps: []ir.Step{
			{Name: "judge", AgentRun: &ir.AgentRun{Provider: "claude", Connection: "cle1"}},
		}},
	}}}
	assert.Equal(t, []string{ir.CapabilityAIRelay}, dag.RequiredCapabilities())
}

func TestWorkerHasCapabilities(t *testing.T) {
	t.Parallel()

	assert.True(t, ir.WorkerHasCapabilities(nil, nil))
	assert.True(t, ir.WorkerHasCapabilities([]string{"a", ir.CapabilityAIRelay}, []string{ir.CapabilityAIRelay}))
	assert.False(t, ir.WorkerHasCapabilities(nil, []string{ir.CapabilityAIRelay}))
	assert.False(t, ir.WorkerHasCapabilities([]string{"a"}, []string{ir.CapabilityAIRelay}))
}
