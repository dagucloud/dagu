// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"runtime"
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

func TestUnknownStepPropertyInRun(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "collect", ID: "get_pvc", Output: "PVC"},
		{Name: "read", Script: `echo ${get_pvc.summary.succeeded} ${get_pvc.output.summary.succeeded} ${get_pvc.outputs} ${get_pvc.exit_code} ${other.field} ${PVC.summary.succeeded}`},
	}}
	var collector cmnvalue.ValueReferenceNoticeCollector
	spec.ReportValueReferenceNotices(dag, &collector)
	notices := collector.Notices()
	require.Len(t, notices, 1)
	assert.Equal(t, cmnvalue.NoticeClassRuntimeOnly, notices[0].Class)
	assert.Equal(t, "${get_pvc.summary.succeeded}", notices[0].Token)
	assert.Contains(t, notices[0].Message, "${PVC.summary.succeeded}")
}
