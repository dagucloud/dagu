// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
)

// Steps after a target that the router does not pick are not routed, except
// where they join the picked route (Spec 040). A skip for another reason
// skips the steps after it as Spec 023 says.
func TestRouteScope(t *testing.T) {
	t.Parallel()

	steps := loadSteps(t, `
type: graph
steps:
  - id: load
    action: noop
  - id: pick
    action: router.route
    with:
      value: ok
      routes:
        ok: [handle_ok, gated]
        error: [handle_error, inner, tolerant]
  - id: handle_ok
    action: noop
  # Its route is checked first, so its unmet precondition is not.
  - id: handle_error
    preconditions:
      - condition: a
        expected: b
    action: noop
  - id: retry
    depends: [handle_error]
    action: noop
  - id: notify
    depends: [retry, load]
    action: noop
  - id: report
    depends: [handle_ok, handle_error]
    action: noop
  - id: audit
    depends: [pick, handle_error]
    action: noop
  - id: inner
    action: router.route
    with:
      value: x
      routes:
        x: [inner_target]
  - id: inner_target
    depends: [handle_ok]
    action: noop
  - id: tolerant
    continue_on:
      skipped: true
    action: noop
  - id: after_tolerant
    depends: [tolerant]
    action: noop
  - id: gated
    preconditions:
      - condition: a
        expected: b
    action: noop
  - id: after_gated
    depends: [gated, handle_error]
    action: noop
`)
	result := setupRunner(t).newPlan(t, steps...).assertRun(t, ir.Succeeded)

	tests := []struct {
		step        string
		status      ir.NodeStatus
		notRoutedBy []string
	}{
		{step: "handle_ok", status: ir.NodeSucceeded},
		{step: "handle_error", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		// A chain after a target that is not picked.
		{step: "retry", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		// load ran, but it does not run after pick.
		{step: "notify", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		// Both join a route that pick picked.
		{step: "report", status: ir.NodeSucceeded},
		{step: "audit", status: ir.NodeSucceeded},
		// A router that is not routed picks no target.
		{step: "inner", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		{step: "inner_target", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		{step: "tolerant", status: ir.NodeSkipped, notRoutedBy: []string{"pick"}},
		{step: "after_tolerant", status: ir.NodeSucceeded},
		// A picked target skipped by its precondition skips the steps after it.
		{step: "gated", status: ir.NodeSkipped},
		{step: "after_gated", status: ir.NodeSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.step, func(t *testing.T) {
			state := result.nodeByName(t, tt.step).State()
			assert.Equal(t, tt.status, state.Status)
			assert.Equal(t, tt.notRoutedBy, state.NotRoutedBy)
		})
	}
}
