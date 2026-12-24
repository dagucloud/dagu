// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ReportValueReferenceNotices reports passive notices for value references in dag.
func ReportValueReferenceNotices(dag *ir.DAG, sink cmnvalue.ValueReferenceNoticeSink) {
	if dag == nil || sink == nil {
		return
	}
	sink = undeclaredParamSink{sink: sink, accepted: dag.AcceptedParams}

	staticScope := cmnvalue.StaticScope{Consts: cmnvalue.Values(dag.Consts), Params: dag.ParamDeclarations(), Dates: dag.DateNames()}
	runtimeScope := cmnvalue.RuntimeScope{
		Consts:         cmnvalue.Values(dag.Consts),
		Params:         dag.ParamValues(),
		ParamsJSON:     dag.ParamsJSON,
		Steps:          map[string]cmnvalue.StepInfo{},
		BuiltinContext: noticeBuiltinContext(dag.Name, "", ""),
	}
	stepOutputNotices := newStepOutputNoticeContext(dag)
	rootEnvScope := reportEnvValueReferenceNotices(
		dag.Env,
		"env",
		dag.Name,
		"",
		"",
		cmnvalue.DAGEnvField,
		cmnvalue.EnvSourceDAGEnv,
		staticScope,
		runtimeScope,
		cmnvalue.NewEnvScope(nil, false),
		stepOutputNotices,
		sink,
	)
	runtimeScope.Env = rootEnvScope
	if dag.Container != nil {
		reportEnvValueReferenceNotices(
			dag.Container.Env,
			"container.env",
			dag.Name,
			"",
			"",
			cmnvalue.ContainerEnvField,
			cmnvalue.EnvSourceDAGEnv,
			staticScope,
			runtimeScope,
			rootEnvScope,
			stepOutputNotices,
			sink,
		)
	}
	stepEnvScopes := reportStepEnvValueReferenceNotices(dag, staticScope, runtimeScope, rootEnvScope, stepOutputNotices, sink)

	for _, field := range ReferenceFields(dag) {
		if isEnvReferenceFieldPath(field.Path) {
			continue
		}
		if !strings.Contains(field.Value, "$") {
			continue
		}
		foreachItemScopeField := isForeachItemScopeFieldPath(field.noticeFieldPath())
		fieldRuntimeScope := runtimeScope
		fieldRuntimeScope.BuiltinContext = noticeBuiltinContext(dag.Name, field.OwnerStepName, field.OwnerStepID)
		// A step's working directory is resolved before its env is added.
		if field.Path != field.OwnerStepPath+".working_dir" {
			if scope, ok := stepEnvScopes[field.OwnerStepPath]; ok && scope != nil {
				fieldRuntimeScope.Env = scope
			}
		}
		if !foreachItemScopeField {
			stepOutputNotices.report(field.noticeFieldPath(), field.Value, field.Field, field.OwnerStepName, field.OwnerStepID, sink)
			stepOutputNotices.reportUnknownStepProperties(field, fieldRuntimeScope.Env, sink)
		}
		resolver := cmnvalue.NewResolver(
			staticScope,
			fieldRuntimeScope,
			cmnvalue.WithValueReferenceNotices(valueReferenceNoticeFieldSink{
				sink:                         sink,
				fieldPath:                    field.noticeFieldPath(),
				suppressStepOutputReferences: true,
				suppressForeachReferences:    foreachItemScopeField,
			}),
			cmnvalue.WithoutCommandSubstitution(),
		)
		_, _ = resolver.String(context.Background(), field.Value, field.Field)
	}
	reportStepPropertyReferences(dag, stepOutputNotices, stepEnvScopes, sink)
}

// isForeachItemScopeFieldPath reports whether a field resolves with item scope:
// the owning foreach step's key and collect expressions and every body field.
func isForeachItemScopeFieldPath(path string) bool {
	return isForeachItemFieldPath(path) || strings.Contains(path, ".foreach.steps[")
}

// isForeachItemFieldPath reports whether a field belongs to the foreach step
// itself but is evaluated per item.
func isForeachItemFieldPath(path string) bool {
	return strings.Contains(path, ".foreach.key") || strings.Contains(path, ".foreach.collect.")
}

func reportStepEnvValueReferenceNotices(
	dag *ir.DAG,
	staticScope cmnvalue.StaticScope,
	runtimeScope cmnvalue.RuntimeScope,
	rootEnvScope *cmnvalue.EnvScope,
	stepOutputNotices *stepOutputNoticeContext,
	sink cmnvalue.ValueReferenceNoticeSink,
) map[string]*cmnvalue.EnvScope {
	scopes := make(map[string]*cmnvalue.EnvScope)
	var reportStep func(string, ir.Step)
	reportStep = func(path string, step ir.Step) {
		stepOutputNotices.addContainerEnv(path, dag, step)
		scopes[path] = reportSingleStepEnvValueReferenceNotices(
			path,
			step,
			dag.Name,
			staticScope,
			runtimeScope,
			rootEnvScope,
			stepOutputNotices,
			sink,
		)
		if step.Foreach == nil {
			return
		}
		for i := range step.Foreach.Steps {
			reportStep(fmt.Sprintf("%s.foreach.steps[%d]", path, i), step.Foreach.Steps[i])
		}
	}
	for i := range dag.Steps {
		reportStep(fmt.Sprintf("steps[%d]", i), dag.Steps[i])
	}
	handlers := []struct {
		path string
		step *ir.Step
	}{
		{"handler_on.init", dag.HandlerOn.Init},
		{"handler_on.success", dag.HandlerOn.Success},
		{"handler_on.failure", dag.HandlerOn.Failure},
		{"handler_on.abort", dag.HandlerOn.Abort},
		{"handler_on.exit", dag.HandlerOn.Exit},
		{"handler_on.wait", dag.HandlerOn.Wait},
	}
	for _, handler := range handlers {
		if handler.step == nil {
			continue
		}
		reportStep(handler.path, *handler.step)
	}
	return scopes
}

func reportSingleStepEnvValueReferenceNotices(
	path string,
	step ir.Step,
	dagName string,
	staticScope cmnvalue.StaticScope,
	runtimeScope cmnvalue.RuntimeScope,
	rootEnvScope *cmnvalue.EnvScope,
	stepOutputNotices *stepOutputNoticeContext,
	sink cmnvalue.ValueReferenceNoticeSink,
) *cmnvalue.EnvScope {
	stepEnvScope := reportEnvValueReferenceNotices(
		step.Env,
		path+".env",
		dagName,
		step.Name,
		step.ID,
		cmnvalue.StepEnvField,
		cmnvalue.EnvSourceStepEnv,
		staticScope,
		runtimeScope,
		rootEnvScope,
		stepOutputNotices,
		sink,
	)
	if step.Container != nil {
		runtimeScope.Env = stepEnvScope
		reportEnvValueReferenceNotices(
			step.Container.Env,
			path+".container.env",
			dagName,
			step.Name,
			step.ID,
			cmnvalue.ContainerEnvField,
			cmnvalue.EnvSourceStepEnv,
			staticScope,
			runtimeScope,
			stepEnvScope,
			stepOutputNotices,
			sink,
		)
	}
	return stepEnvScope
}

// maxNoticeJSONValue bounds the JSON value kept in the notice scope. The
// notice pass only needs an entry's resolved text for JSON path lookups in
// the entries that follow; plain values stay raw so a chain of env references
// cannot expand exponentially.
const maxNoticeJSONValue = 1 << 20

// singleEnvReference reports whether value is one env reference with nothing
// around it, such as ${env.CONFIG} or $CONFIG. Its resolved text is the
// referenced value itself, so a JSON alias keeps it for path lookups even
// when the value is large.
func singleEnvReference(value string) bool {
	s := strings.TrimSpace(value)
	if len(s) < 2 || !strings.HasPrefix(s, "$") {
		return false
	}
	if strings.HasPrefix(s, "${") {
		if len(s) < 4 || !strings.HasSuffix(s, "}") {
			return false
		}
		inner := s[2 : len(s)-1]
		return inner != "" && !strings.ContainsAny(inner, "${}")
	}
	name := s[1:]
	return name != "" && !strings.ContainsAny(name, "${} \t\r\n")
}

func reportEnvValueReferenceNotices(
	env []string,
	path string,
	dagName string,
	ownerStepName string,
	ownerStepID string,
	fieldForPath func(string) cmnvalue.Field,
	source cmnvalue.EnvSource,
	staticScope cmnvalue.StaticScope,
	runtimeScope cmnvalue.RuntimeScope,
	scope *cmnvalue.EnvScope,
	stepOutputNotices *stepOutputNoticeContext,
	sink cmnvalue.ValueReferenceNoticeSink,
) *cmnvalue.EnvScope {
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, false)
	}
	for i, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		fieldPath := fmt.Sprintf("%s[%d]", path, i)
		field := fieldForPath(fieldPath)
		stepOutputNotices.report(fieldPath, value, field, ownerStepName, ownerStepID, sink)
		fieldSink := valueReferenceNoticeFieldSink{
			sink:                         sink,
			fieldPath:                    fieldPath,
			suppressStepOutputReferences: true,
			suppressForeachReferences:    isForeachItemScopeFieldPath(fieldPath),
		}
		runtimeScope.Env = scope
		runtimeScope.BuiltinContext = noticeBuiltinContext(dagName, ownerStepName, ownerStepID)
		resolver := cmnvalue.NewResolver(
			staticScope,
			runtimeScope,
			cmnvalue.WithValueReferenceNotices(fieldSink),
			cmnvalue.WithoutCommandSubstitution(),
		)
		resolved, err := resolver.String(context.Background(), value, field)
		if err != nil ||
			!json.Valid([]byte(strings.TrimSpace(resolved))) ||
			(len(resolved) > maxNoticeJSONValue && !singleEnvReference(value)) {
			resolved = value
		}
		cmnvalue.ReportUnresolvedEnvExpansionNotices(value, field, scope, fieldSink)
		if cmnvalue.ValidEnvName(key) {
			scope = scope.WithEntry(key, resolved, source)
		}
	}
	return scope
}

func noticeBuiltinContext(dagName, stepName, stepID string) cmnvalue.BuiltinContext {
	values := make(map[string]string)
	if dagName != "" {
		values["context.dag.name"] = dagName
	}
	if stepName != "" {
		values["context.step.name"] = stepName
	}
	if stepID != "" {
		values["context.step.id"] = stepID
	}
	return cmnvalue.NewBuiltinContext(values)
}

func isEnvReferenceFieldPath(path string) bool {
	return strings.HasPrefix(path, "env[") ||
		strings.HasPrefix(path, "container.env[") ||
		strings.Contains(path, ".env[") ||
		strings.Contains(path, ".container.env[")
}

type stepOutputNoticeContext struct {
	stepsByID   map[string]ir.Step
	outputNames map[string]map[string]struct{}
	// boundNames holds the names of params, secrets, and step output variables,
	// whose JSON values a ${name.path} reference reads during a run.
	boundNames map[string]struct{}
	// containerEnvNames holds, by step path, the env names of the container
	// that the step runs in.
	containerEnvNames map[string]map[string]struct{}
}

func newStepOutputNoticeContext(dag *ir.DAG) *stepOutputNoticeContext {
	ctx := &stepOutputNoticeContext{
		stepsByID:         make(map[string]ir.Step),
		outputNames:       make(map[string]map[string]struct{}),
		boundNames:        make(map[string]struct{}),
		containerEnvNames: make(map[string]map[string]struct{}),
	}
	if dag == nil {
		return ctx
	}
	for name := range dag.ParamDeclarations() {
		ctx.boundNames[name] = struct{}{}
	}
	for name := range dag.ParamValues() {
		ctx.boundNames[name] = struct{}{}
	}
	for _, secret := range dag.Secrets {
		ctx.boundNames[secret.Name] = struct{}{}
	}
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Output != "" {
			ctx.boundNames[step.Output] = struct{}{}
		}
	})
	for _, step := range dag.Steps {
		if step.ID == "" {
			continue
		}
		ctx.stepsByID[step.ID] = step
		names := make(map[string]struct{}, len(step.Outputs))
		for _, output := range step.Outputs {
			names[output.Name] = struct{}{}
		}
		ctx.outputNames[step.ID] = names
	}
	return ctx
}

// addContainerEnv records the env names of the container that the step at path
// runs in. A step container replaces the DAG container.
func (c *stepOutputNoticeContext) addContainerEnv(path string, dag *ir.DAG, step ir.Step) {
	container := step.Container
	if container == nil {
		container = dag.Container
	}
	if container == nil {
		return
	}
	names := make(map[string]struct{}, len(container.Env))
	for _, entry := range container.Env {
		name, _, _ := strings.Cut(entry, "=")
		names[name] = struct{}{}
	}
	c.containerEnvNames[path] = names
}

// publishesRuntimeOnlyOutputs reports whether a step's published output names
// come from a definition that inspection cannot read. A sub-DAG's names belong
// to the child document, and an action's names come from a manifest resolved
// during the run. A step that decodes its whole stdout into outputs, or whose
// output schema carries no inline properties, reveals its names the same way.
func publishesRuntimeOnlyOutputs(step ir.Step) bool {
	switch step.ExecutorConfig.Type {
	case ir.ExecutorTypeDAG, ir.ExecutorTypeSubworkflow, ir.ExecutorTypeAction:
		return true
	}
	return capturedOutputs(&step).dynamic
}

func (c *stepOutputNoticeContext) report(
	fieldPath string,
	value string,
	field cmnvalue.Field,
	ownerStepName string,
	ownerStepID string,
	sink cmnvalue.ValueReferenceNoticeSink,
) {
	if c == nil || sink == nil {
		return
	}
	for _, ref := range field.StepOutputReferences(value) {
		reason, ok := c.reason(fieldPath, ownerStepName, ownerStepID, ref)
		if !ok {
			continue
		}
		cmnvalue.ReportStepOutputReferenceNotice(sink, fieldPath, ref.Expression, reason)
	}
}

// reportUnknownStepProperties reports each ${id.field...} in a field that a
// shell or script interpreter parses, where id is a step ID and field is not a
// property of that step. Dagu leaves such text as written, so the interpreter
// receives it unresolved. A name that a param, a secret, an entry of env or of
// the container env, or a step output variable binds is skipped, since a run
// reads the path from its value.
func (c *stepOutputNoticeContext) reportUnknownStepProperties(
	field ReferenceField,
	env *cmnvalue.EnvScope,
	sink cmnvalue.ValueReferenceNoticeSink,
) {
	if !field.Field.ReachesShell() && !field.commandCheck {
		return
	}
	for _, ref := range field.Field.JSONPathReferences(field.Value) {
		producer, ok := c.stepsByID[ref.Name]
		if !ok || c.binds(ref.Name, field.OwnerStepPath, env) {
			continue
		}
		capturedOutput := runsAfterSteps(field) && producer.ID != field.OwnerStepID && capturesOutput(producer)
		cmnvalue.ReportUnknownStepPropertyNotice(sink, field.noticeFieldPath(), ref, capturedOutput)
	}
}

func (c *stepOutputNoticeContext) binds(name, stepPath string, env *cmnvalue.EnvScope) bool {
	if _, ok := c.boundNames[name]; ok {
		return true
	}
	if _, ok := c.containerEnvNames[stepPath][name]; ok {
		return true
	}
	_, ok := env.Get(name)
	return ok
}

// runsAfterSteps reports whether a step may have finished when the field
// resolves. DAG-level fields and the init handler resolve before any step runs.
func runsAfterSteps(field ReferenceField) bool {
	return field.OwnerStepPath != "" && field.OwnerStepPath != "handler_on.init"
}

// capturesOutput reports whether a run of the step stores the captured output
// that ${<id>.output} reads.
func capturesOutput(step ir.Step) bool {
	return step.Output != "" || step.HasStructuredOutput() || step.HasOutputSchema()
}

func (c *stepOutputNoticeContext) reason(
	fieldPath string,
	ownerStepName string,
	ownerStepID string,
	ref cmnvalue.StepOutputReference,
) (cmnvalue.ValueReferenceNoticeReason, bool) {
	if ownerStepName == "" || strings.HasPrefix(fieldPath, "handler_on.") {
		return cmnvalue.ValueReferenceReasonNamespaceUnavailable, true
	}
	producer, ok := c.stepsByID[ref.StepName]
	if !ok {
		return cmnvalue.ValueReferenceReasonUnknownStepID, true
	}
	if ownerStepID != "" && ownerStepID == ref.StepName {
		return cmnvalue.ValueReferenceReasonSelfReference, true
	}
	outputName := ""
	if len(ref.Path) > 0 {
		outputName = ref.Path[0]
	}
	if !publishesRuntimeOnlyOutputs(producer) {
		if _, ok := c.outputNames[producer.ID][outputName]; !ok {
			return cmnvalue.ValueReferenceReasonUnknownOutputName, true
		}
	}
	return "", false
}

type valueReferenceNoticeFieldSink struct {
	sink                         cmnvalue.ValueReferenceNoticeSink
	fieldPath                    string
	suppressStepOutputReferences bool
	suppressForeachReferences    bool
}

func (s valueReferenceNoticeFieldSink) Report(notice cmnvalue.ValueReferenceNotice) {
	if s.suppressStepOutputReferences && cmnvalue.IsStepOutputReferenceToken(notice.Token) {
		return
	}
	if s.suppressForeachReferences && strings.HasPrefix(notice.Token, "${foreach.") {
		return
	}
	if notice.Reason == cmnvalue.ValueReferenceReasonNamespaceUnavailable &&
		strings.HasPrefix(notice.Token, "${foreach.") {
		notice.Class = cmnvalue.NoticeClassDefect
	}
	if s.fieldPath != "" {
		notice.FieldPath = s.fieldPath
	}
	s.sink.Report(notice)
}
