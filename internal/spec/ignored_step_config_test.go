// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepeatPolicyWithoutMode(t *testing.T) {
	t.Parallel()

	const warning = "repeat_policy has no repeat, condition, or exit_code"

	for _, tc := range []struct {
		name string
		yaml string
		want []string // the paths of the steps with the warning
	}{
		{"IntervalAndLimit", `steps: [{id: a, run: echo hi, repeat_policy: {interval_sec: 1, limit: 3}}]`, []string{"steps.a"}},
		{"Default", `{defaults: {repeat_policy: {limit: 3}}, steps: [{id: a, run: echo hi}]}`, []string{"steps.a"}},
		{"Handler", `{handler_on: {exit: {run: echo hi, repeat_policy: {limit: 3}}}, steps: [{id: a, run: echo hi}]}`, []string{"handler_on.exit"}},
		{"ForeachBody", `steps: [{id: a, foreach: {items: [x], steps: [{id: b, run: echo hi, repeat_policy: {limit: 3}}]}}]`, []string{"steps.a.foreach.steps.b"}},
		{"RepeatFalse", `steps: [{id: a, run: echo hi, repeat_policy: {repeat: false, limit: 3}}]`, nil},
		{"EmptyClearsDefault", `{defaults: {repeat_policy: {limit: 3}}, steps: [{id: a, run: echo hi, repeat_policy: {}}]}`, nil},
		{"Repeat", `steps: [{id: a, run: echo hi, repeat_policy: {repeat: while, limit: 3}}]`, nil},
		{"Condition", `steps: [{id: a, run: echo hi, repeat_policy: {condition: "true", limit: 3}}]`, nil},
		{"ExitCode", `steps: [{id: a, run: echo hi, repeat_policy: {exit_code: [1], limit: 3}}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(t.Context(), []byte(tc.yaml))
			require.NoError(t, err)
			require.Len(t, dag.BuildWarnings, len(tc.want))
			for i, path := range tc.want {
				assert.Contains(t, dag.BuildWarnings[i], `step "`+path+`": `+warning)
			}
		})
	}
}
