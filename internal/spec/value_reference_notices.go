// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
)

func reportNamespaceUnavailableStepOutputReferences(sink cmnvalue.ValueReferenceNoticeSink, field, raw string) {
	for _, ref := range cmnvalue.StepOutputReferences(raw) {
		cmnvalue.ReportStepOutputReferenceNotice(
			sink,
			field,
			ref.Expression,
			cmnvalue.ValueReferenceReasonNamespaceUnavailable,
		)
	}
}

// buildNoticeSink returns the sink of notices reported while a DAG is built.
// acceptedParams holds the value of ir.DAG.AcceptedParams, or nil where the
// field resolves without the params.
func buildNoticeSink(sink cmnvalue.ValueReferenceNoticeSink, acceptedParams []string) cmnvalue.ValueReferenceNoticeSink {
	if sink == nil {
		return nil
	}
	return cmnvalue.SuppressStepOutputReferenceNotices(undeclaredParamSink{sink: sink, accepted: acceptedParams})
}

// undeclaredParamSink reports a ${params.NAME} that no run can pass as a
// defect and names the declared param that NAME may mean. Any other notice
// passes through.
type undeclaredParamSink struct {
	sink     cmnvalue.ValueReferenceNoticeSink
	accepted []string
}

func (s undeclaredParamSink) Report(notice cmnvalue.ValueReferenceNotice) {
	names := cmnvalue.ParamReferenceNames(notice.Token)
	if len(s.accepted) == 0 || len(names) != 1 || slices.Contains(s.accepted, names[0]) || isInternalRuntimeParam(names[0]) {
		s.sink.Report(notice)
		return
	}
	cause := fmt.Sprintf("the DAG declares no param %s.", names[0])
	if name := stringutil.Closest(names[0], s.accepted); name != "" {
		cause += fmt.Sprintf(" Did you mean ${params.%s}?", name)
	}
	cmnvalue.ReportPreservedReferenceNotice(s.sink, notice.FieldPath, notice.Token, cmnvalue.ValueReferenceReasonUnknownParamName, cause)
}
