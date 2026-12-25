// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A DAG has a sandboxed step when a step, a handler or a step in the body of
// a foreach step runs in a sandbox, its own or the DAG's.
func TestHasSandboxedStep(t *testing.T) {
	t.Parallel()

	own := ir.Step{Name: "own", Sandbox: &ir.Sandbox{Image: "alpine"}}
	inherits := ir.Step{Name: "inherits", InheritsSandbox: true}
	host := ir.Step{Name: "host"}
	for name, tc := range map[string]struct {
		dag  *ir.DAG
		want bool
	}{
		"host":         {&ir.DAG{Steps: []ir.Step{host}}, false},
		"own":          {&ir.DAG{Steps: []ir.Step{host, own}}, true},
		"inherits":     {&ir.DAG{Steps: []ir.Step{inherits}}, true},
		"handler":      {&ir.DAG{Steps: []ir.Step{host}, HandlerOn: ir.HandlerOn{Exit: &inherits}}, true},
		"foreach body": {&ir.DAG{Steps: []ir.Step{{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{own}}}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.dag.HasSandboxedStep())
		})
	}
}
