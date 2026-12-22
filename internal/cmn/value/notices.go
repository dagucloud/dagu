// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"errors"
	"fmt"
	"strings"
)

// ValueReferenceNotice describes a supported value reference left unresolved.
type ValueReferenceNotice struct {
	Message   string
	FieldPath string
	Token     string
	Reason    ValueReferenceNoticeReason
	Class     ValueReferenceNoticeClass
}

// ValueReferenceNoticeReason explains why a supported reference was preserved.
type ValueReferenceNoticeReason string

const (
	ValueReferenceReasonUnknownStepID        ValueReferenceNoticeReason = "unknown_step_id"
	ValueReferenceReasonUnknownOutputName    ValueReferenceNoticeReason = "unknown_output_name"
	ValueReferenceReasonSelfReference        ValueReferenceNoticeReason = "self_reference"
	ValueReferenceReasonNamespaceUnavailable ValueReferenceNoticeReason = "namespace_unavailable"
	ValueReferenceReasonUnknownContextField  ValueReferenceNoticeReason = "unknown_context_field"
	ValueReferenceReasonUnknownEnvBinding    ValueReferenceNoticeReason = "unknown_env_binding"
	ValueReferenceReasonUnknownConstName     ValueReferenceNoticeReason = "unknown_const_name"
	ValueReferenceReasonUnknownDateName      ValueReferenceNoticeReason = "unknown_date_name"
	ValueReferenceReasonUnknownStepProperty  ValueReferenceNoticeReason = "unknown_step_property"
	ValueReferenceReasonUnknownParamName     ValueReferenceNoticeReason = "unknown_param_name"
	ValueReferenceReasonMissingDependency    ValueReferenceNoticeReason = "missing_dependency"
)

// ValueReferenceNoticeClass separates references that no run can resolve from
// references whose value simply does not exist yet.
type ValueReferenceNoticeClass string

const (
	// NoticeClassDefect marks a reference the spec cannot resolve in its
	// declared scope, so no run can resolve it.
	NoticeClassDefect ValueReferenceNoticeClass = "defect"
	// NoticeClassRuntimeOnly marks a well-formed reference whose availability
	// depends on runtime values or lifecycle scope.
	NoticeClassRuntimeOnly ValueReferenceNoticeClass = "runtime_only"
)

// Class reports whether the reason describes a defect or a runtime-only value.
//
// Reasons that name a missing step, output, context field, param, or
// dependency are defects.
// Reasons that only report an absent value are runtime-only, because a scope
// built for inspection carries far less than a scope built for a run.
func (r ValueReferenceNoticeReason) Class() ValueReferenceNoticeClass {
	switch r {
	case ValueReferenceReasonUnknownStepID,
		ValueReferenceReasonUnknownOutputName,
		ValueReferenceReasonSelfReference,
		ValueReferenceReasonUnknownContextField,
		ValueReferenceReasonUnknownConstName,
		ValueReferenceReasonUnknownDateName,
		ValueReferenceReasonUnknownParamName,
		ValueReferenceReasonMissingDependency:
		return NoticeClassDefect
	case ValueReferenceReasonNamespaceUnavailable,
		ValueReferenceReasonUnknownEnvBinding,
		ValueReferenceReasonUnknownStepProperty:
		return NoticeClassRuntimeOnly
	}
	// An unclassified reason says nothing about the spec being wrong, so treat
	// it the same as a value that only a run can supply.
	return NoticeClassRuntimeOnly
}

type noticeReasonError struct {
	reason ValueReferenceNoticeReason
	msg    string
}

func (e noticeReasonError) Error() string {
	return e.msg
}

func newNoticeReasonError(reason ValueReferenceNoticeReason, msg string) error {
	return noticeReasonError{reason: reason, msg: msg}
}

// ValueReferenceNoticeSink receives passive value-reference notices.
type ValueReferenceNoticeSink interface {
	Report(ValueReferenceNotice)
}

// SuppressStepOutputReferenceNotices drops generic notices for exact Spec 007 tokens.
func SuppressStepOutputReferenceNotices(sink ValueReferenceNoticeSink) ValueReferenceNoticeSink {
	if sink == nil {
		return nil
	}
	return stepOutputReferenceSuppressingSink{sink: sink}
}

type stepOutputReferenceSuppressingSink struct {
	sink ValueReferenceNoticeSink
}

func (s stepOutputReferenceSuppressingSink) Report(notice ValueReferenceNotice) {
	if IsStepOutputReferenceToken(notice.Token) {
		return
	}
	s.sink.Report(notice)
}

// ValueReferenceNoticeCollector stores unique notices in insertion order.
type ValueReferenceNoticeCollector struct {
	notices []ValueReferenceNotice
	seen    map[valueReferenceNoticeKey]struct{}
}

type valueReferenceNoticeKey struct {
	fieldPath string
	token     string
}

// Report records notice unless the same field has already reported the same token.
func (c *ValueReferenceNoticeCollector) Report(notice ValueReferenceNotice) {
	if c.seen == nil {
		c.seen = make(map[valueReferenceNoticeKey]struct{})
	}
	key := valueReferenceNoticeKey{fieldPath: notice.FieldPath, token: notice.Token}
	if _, ok := c.seen[key]; ok {
		return
	}
	c.seen[key] = struct{}{}
	c.notices = append(c.notices, notice)
}

// Notices returns recorded notices in insertion order.
func (c *ValueReferenceNoticeCollector) Notices() []ValueReferenceNotice {
	out := make([]ValueReferenceNotice, len(c.notices))
	copy(out, c.notices)
	return out
}

func addUnresolvedReferenceNotice(sink ValueReferenceNoticeSink, field, token string, err error) {
	if sink == nil {
		return
	}
	refName := token
	if strings.HasPrefix(token, "${") && strings.HasSuffix(token, "}") {
		refName = token[2 : len(token)-1]
	}
	message := fmt.Sprintf("%s was left unchanged because %s had no value when %s was evaluated.", token, refName, field)
	if field == "" {
		message = fmt.Sprintf("%s was left unchanged because %s had no value when the field was evaluated.", token, refName)
	}
	if err != nil {
		message += " " + err.Error() + "."
	}
	var reason ValueReferenceNoticeReason
	if reasonErr, ok := errors.AsType[noticeReasonError](err); ok {
		reason = reasonErr.reason
	}
	sink.Report(ValueReferenceNotice{
		Message:   message,
		FieldPath: field,
		Token:     token,
		Reason:    reason,
		Class:     reason.Class(),
	})
}

// ReportStepOutputReferenceNotice reports a passive Spec 007 step-output notice.
func ReportStepOutputReferenceNotice(sink ValueReferenceNoticeSink, field, token string, reason ValueReferenceNoticeReason) {
	if sink == nil {
		return
	}
	evaluatedField := field
	if evaluatedField == "" {
		evaluatedField = "the field"
	}
	message := fmt.Sprintf("%s was left unchanged because step output references are unavailable when %s was evaluated.", token, field)
	if field == "" {
		message = fmt.Sprintf("%s was left unchanged because step output references are unavailable when the field was evaluated.", token)
	}
	switch reason {
	case ValueReferenceReasonUnknownStepID:
		message = fmt.Sprintf("%s was left unchanged because the referenced step id does not exist when %s was evaluated.", token, evaluatedField)
	case ValueReferenceReasonUnknownOutputName:
		message = fmt.Sprintf("%s was left unchanged because the referenced output name is not declared when %s was evaluated.", token, evaluatedField)
	case ValueReferenceReasonSelfReference:
		message = fmt.Sprintf("%s was left unchanged because a step cannot reference its own output when %s was evaluated.", token, evaluatedField)
	case ValueReferenceReasonNamespaceUnavailable:
		message = fmt.Sprintf("%s was left unchanged because %s has no step-output lookup scope.", token, evaluatedField)
	case ValueReferenceReasonUnknownContextField:
		message = fmt.Sprintf("%s was left unchanged because the context field is not defined when %s was evaluated.", token, evaluatedField)
	case ValueReferenceReasonUnknownEnvBinding, ValueReferenceReasonUnknownConstName, ValueReferenceReasonUnknownDateName,
		ValueReferenceReasonUnknownStepProperty, ValueReferenceReasonUnknownParamName, ValueReferenceReasonMissingDependency:
		// Not reachable from a step-output reference; keep the generic message.
	}
	class := reason.Class()
	if reason == ValueReferenceReasonNamespaceUnavailable {
		// A field without step-output lookup scope cannot resolve the reference
		// during a run.
		class = NoticeClassDefect
	}
	sink.Report(ValueReferenceNotice{
		Message:   message,
		FieldPath: field,
		Token:     token,
		Reason:    reason,
		Class:     class,
	})
}

// ReportUnknownStepPropertyNotice reports a passive notice for ref, whose name
// is a step ID and whose field is not a property of that step. With
// capturedOutput, the message names the reference that reads the same path
// from the step's captured output, unless the path has a shell-style modifier
// such as :0:3 or :-word, which a JSON path does not support.
func ReportUnknownStepPropertyNotice(sink ValueReferenceNoticeSink, field string, ref JSONPathReference, capturedOutput bool) {
	cause := fmt.Sprintf("step %s has no property %s.", ref.Name, ref.Field)
	if capturedOutput && !strings.Contains(ref.Path, ":") {
		cause += fmt.Sprintf(" Use ${%s.output%s} to read its captured output.", ref.Name, ref.Path)
	}
	ReportPreservedReferenceNotice(sink, field, ref.Expression, ValueReferenceReasonUnknownStepProperty, cause)
}

// ReportPreservedReferenceNotice reports a passive notice for the reference
// token of field. The message ends with cause, one or more sentences that say
// why no value replaces the token.
func ReportPreservedReferenceNotice(sink ValueReferenceNoticeSink, field, token string, reason ValueReferenceNoticeReason, cause string) {
	sink.Report(ValueReferenceNotice{
		Message:   fmt.Sprintf("%s in %s was left unchanged because %s", token, field, cause),
		FieldPath: field,
		Token:     token,
		Reason:    reason,
		Class:     reason.Class(),
	})
}

// ReportUnresolvedEnvExpansionNotices reports missing simple shell-style env
// references in input, read as a value of field.
func ReportUnresolvedEnvExpansionNotices(input string, field Field, scope *EnvScope, sink ValueReferenceNoticeSink) {
	if sink == nil {
		return
	}
	matches := reVarSubstitution.FindAllStringSubmatchIndex(input, -1)
	for _, loc := range matches {
		match := input[loc[0]:loc[1]]
		if isSingleQuotedVar(input, loc[0], loc[1]) || (field.escapesDollar() && isEscapedDollar(input, loc[0])) {
			continue
		}

		key, ok := simpleEnvExpansionKey(input, loc)
		if !ok {
			continue
		}
		if _, found := scope.Get(key); found {
			continue
		}
		addUnresolvedReferenceNotice(sink, field.path, match, newNoticeReasonError(
			ValueReferenceReasonUnknownEnvBinding,
			fmt.Sprintf("unknown env.%s binding", key),
		))
	}
}

func simpleEnvExpansionKey(input string, loc []int) (string, bool) {
	var key string
	switch {
	case loc[2] >= 0:
		key = input[loc[2]:loc[3]]
		if !ValidEnvName(key) {
			return "", false
		}
	case loc[4] >= 0:
		key = input[loc[4]:loc[5]]
		if !ValidEnvName(key) {
			return "", false
		}
	case loc[6] >= 0:
		return "", false
	default:
		return "", false
	}
	return key, true
}
