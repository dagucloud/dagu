// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportValueReferenceNoticesForBuiltInRunContext(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "daily",
		Steps: []ir.Step{{
			ID:     "build-id",
			Name:   "build",
			Script: "printf '%s\\n' '${context.dag.name}' '${context.step.id}' '${context.step.name}' '${context.run.status}' '${context.paths.context}'",
		}},
	}

	var collector cmnvalue.ValueReferenceNoticeCollector
	spec.ReportValueReferenceNotices(dag, &collector)

	notices := collector.Notices()
	require.Len(t, notices, 2)
	assert.Equal(t, "steps[0].run", notices[0].FieldPath)
	assert.Equal(t, "${context.run.status}", notices[0].Token)
	assert.Equal(t, cmnvalue.ValueReferenceReasonNamespaceUnavailable, notices[0].Reason)
	assert.Equal(t, "steps[0].run", notices[1].FieldPath)
	assert.Equal(t, "${context.paths.context}", notices[1].Token)
	assert.Equal(t, cmnvalue.ValueReferenceReasonUnknownContextField, notices[1].Reason)
}

func TestReportValueReferenceNoticesDoesNotRunPreconditionEval(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	marker := filepath.Join(t.TempDir(), "notice-ran.txt")
	dag := &ir.DAG{
		Steps: []ir.Step{{
			Name: "check",
			Preconditions: []*ir.Condition{{
				Eval:     "$(printf bad > '" + marker + "'; printf ok)",
				Expected: "ok",
			}},
		}},
	}

	var collector cmnvalue.ValueReferenceNoticeCollector
	spec.ReportValueReferenceNotices(dag, &collector)

	_, err := os.Stat(marker)
	require.True(t, os.IsNotExist(err), "expected marker to be absent")
}

// Each env entry builds on the ones before it, so the last entry expands to
// gigabytes. Its notices do not depend on that expansion.
func TestEnvChainNotices(t *testing.T) {
	t.Parallel()

	const entries = 32
	tests := []struct {
		name  string
		value func(i int) string
	}{
		// E2=x${E0}${E1}
		{name: "concatenation", value: func(i int) string {
			var b strings.Builder
			b.WriteString("x")
			for j := range i {
				fmt.Fprintf(&b, "${E%d}", j)
			}
			return b.String()
		}},
		// E2=${E1//x/xx}
		{name: "substitution", value: func(i int) string {
			if i == 0 {
				return "x"
			}
			return fmt.Sprintf("${E%d//x/xx}", i-1)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := make([]string, 0, entries+1)
			for i := range entries {
				env = append(env, fmt.Sprintf("E%d=%s", i, tt.value(i)))
			}
			env = append(env, fmt.Sprintf("LAST=${E%d} ${env.MISSING}", entries-1))

			var collector cmnvalue.ValueReferenceNoticeCollector
			spec.ReportValueReferenceNotices(&ir.DAG{Name: "env-chain", Env: env}, &collector)

			notices := collector.Notices()
			require.Len(t, notices, 1)
			assert.Equal(t, "${env.MISSING}", notices[0].Token)
			assert.Equal(t, fmt.Sprintf("env[%d]", entries), notices[0].FieldPath)
		})
	}
}

func TestJQArgNotices(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Steps: []ir.Step{{
			Name:     "filter",
			Commands: []ir.CommandEntry{{CmdWithArgs: `"${consts.literal}"`}},
			ExecutorConfig: ir.ExecutorConfig{
				Type: "jq",
				Config: map[string]any{
					"args": map[string]any{"name": "${consts.argument}"},
				},
			},
		}},
	}

	var collector cmnvalue.ValueReferenceNoticeCollector
	spec.ReportValueReferenceNotices(dag, &collector)

	notices := collector.Notices()
	require.Len(t, notices, 1)
	assert.Equal(t, "${consts.argument}", notices[0].Token)
	assert.Equal(t, "steps[0].with.args.name", notices[0].FieldPath)
}
