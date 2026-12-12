// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
)

// A DAG has an untrusted step when a step, a handler or a step in the body of
// a foreach step is untrusted.
func TestHasUntrustedStep(t *testing.T) {
	t.Parallel()

	untrusted := ir.Step{Name: "agent", Untrusted: true}
	trusted := ir.Step{Name: "check"}
	for name, tc := range map[string]struct {
		dag  *ir.DAG
		want bool
	}{
		"nil":          {nil, false},
		"trusted":      {&ir.DAG{Steps: []ir.Step{trusted}}, false},
		"step":         {&ir.DAG{Steps: []ir.Step{trusted, untrusted}}, true},
		"handler":      {&ir.DAG{Steps: []ir.Step{trusted}, HandlerOn: ir.HandlerOn{Exit: &untrusted}}, true},
		"foreach body": {&ir.DAG{Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{untrusted}}}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.dag.HasUntrustedStep())
		})
	}
}

// A run needs a sandbox when its only untrusted step is in a step, a handler,
// a foreach body or a local DAG, and not when that step is trusted.
func TestNeedsSandbox(t *testing.T) {
	t.Parallel()

	for _, untrusted := range []bool{true, false} {
		step := ir.Step{Name: "verify", Untrusted: untrusted}
		trusted := ir.Step{Name: "build"}
		for name, dag := range map[string]*ir.DAG{
			"step":         {Steps: []ir.Step{trusted, step}},
			"handler":      {Steps: []ir.Step{trusted}, HandlerOn: ir.HandlerOn{Exit: &step}},
			"foreach body": {Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{step}}}}},
			"local DAG":    {Steps: []ir.Step{trusted}, LocalDAGs: map[string]*ir.DAG{"child": {Steps: []ir.Step{step}}}},
		} {
			assert.Equal(t, untrusted, dag.NeedsSandbox(), "%s, untrusted %v", name, untrusted)
		}
	}
	assert.False(t, (*ir.DAG)(nil).NeedsSandbox())
}
