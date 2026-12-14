// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// EvalBool evaluates the given value with the variables within the execution context
// and parses it as a boolean.
func EvalBool(ctx context.Context, value any) (bool, error) {
	return GetEnv(ctx).EvalBool(ctx, value)
}

// EvalObject recursively evaluates the string fields of the given object
// with the variables within the execution context.
func EvalObject[T any](ctx context.Context, obj T) (T, error) {
	env := GetEnv(ctx)
	resolver := resolverFromEnv(ctx, env)
	got, err := resolver.Object(ctx, obj, cmnvalue.WorkflowObjectField("object"))
	if err != nil {
		return obj, err
	}
	val, ok := got.(T)
	if !ok {
		return obj, fmt.Errorf("type assertion failed: expected %T, got %T", obj, got)
	}
	return val, nil
}

// EvalResolved evaluates value, the text of the executor field at path,
// and fails when a reference in it, as written, has no value. A value that a
// reference brings in may itself hold text such as ${NAME}. The error names
// the reference and never a value.
func EvalResolved(ctx context.Context, path, value string) (string, error) {
	env := GetEnv(ctx)
	var notices cmnvalue.ValueReferenceNoticeCollector
	field := cmnvalue.ExecutorConfigField(path)
	resolver := newResolver(env, cmnvalue.WithValueReferenceNotices(&notices), cmnvalue.RejectUnqualifiedItemFields())
	resolved, err := resolver.String(ctx, value, field)
	if err != nil {
		// The resolver's error can quote the text.
		return "", fmt.Errorf("%s could not be resolved", path)
	}
	if env.Scope != nil {
		cmnvalue.ReportUnresolvedEnvExpansionNotices(value, field, env.Scope, &notices)
	}
	if unresolved := notices.Notices(); len(unresolved) > 0 {
		return "", fmt.Errorf("%s: the reference %s has no value", path, unresolved[0].Token)
	}
	return resolved, nil
}

// resolverFromEnv builds a resolver that reports preserved strict step-output
// references and rejects foreach item fields written without the foreach
// namespace. Use resolverWithoutNotices for phases where an unresolved
// reference is expected.
func resolverFromEnv(ctx context.Context, env Env) cmnvalue.Resolver {
	return newResolver(env,
		cmnvalue.WithValueReferenceNotices(stepOutputNoticeLogger{ctx: ctx, reported: env.reportedRefs}),
		cmnvalue.RejectUnqualifiedItemFields(),
	)
}

// resolverWithoutNotices builds a resolver for phases that accept an unresolved
// reference, so deferring one does not warn about a value that resolves later.
func resolverWithoutNotices(env Env) cmnvalue.Resolver {
	return newResolver(env)
}

// newResolver builds a resolver over the scopes reachable from env.
func newResolver(env Env, opts ...cmnvalue.ResolverOption) cmnvalue.Resolver {
	dagScope := newDAGValueResolutionScope(env.DAG)
	scope := cmnvalue.RuntimeScope{
		Consts:         dagScope.consts,
		Params:         dagScope.params,
		ParamsJSON:     dagScope.paramsJSON,
		Env:            env.Scope,
		Steps:          env.StepMap,
		Foreach:        env.Foreach,
		Inputs:         env.Inputs,
		Outputs:        env.Outputs,
		BuiltinContext: builtinContextFromEnv(env),
		Dates:          env.Dates,
		Node:           env.Node,
	}
	return cmnvalue.NewResolver(dagScope.staticScope(), scope, opts...)
}

// stepOutputNoticeLogger warns when a strict step-output reference survives value
// resolution. Without it a run only shows the shell error caused by the
// reference text reaching the command unchanged.
type stepOutputNoticeLogger struct {
	ctx      context.Context
	reported map[string]struct{}
}

func (l stepOutputNoticeLogger) Report(notice cmnvalue.ValueReferenceNotice) {
	if notice.Message == "" || !cmnvalue.IsStepOutputReferenceToken(notice.Token) {
		return
	}
	if l.reported != nil {
		key := notice.FieldPath + "\x00" + notice.Token
		if _, seen := l.reported[key]; seen {
			return
		}
		l.reported[key] = struct{}{}
	}
	var fields []slog.Attr
	if notice.Reason != "" {
		fields = append(fields, tag.Reason(string(notice.Reason)))
	}
	logger.Warn(l.ctx, notice.Message, fields...)
}

func builtinContextFromEnv(env Env) cmnvalue.BuiltinContext {
	return builtinContextFromDAGContext(env.Context, env.Scope, env.Step)
}

func builtinContextFromDAGContext(rCtx Context, scope *cmnvalue.EnvScope, step ir.Step) cmnvalue.BuiltinContext {
	values := make(map[string]string)
	addBuiltinContextValue(values, "context.dag.name", dagName(rCtx))
	addBuiltinContextValue(values, "context.run.id", rCtx.DAGRunID)
	addBuiltinContextValue(values, "context.attempt.started_at", rCtx.RunStartedAt)
	addBuiltinContextValue(values, "context.run.scheduled_at", rCtx.ScheduleTime)
	addBuiltinContextValue(values, "context.run.interval_start", rCtx.IntervalStart)
	addBuiltinContextValue(values, "context.run.interval_end", rCtx.ScheduleTime)
	addBuiltinContextValue(values, "context.run.next_scheduled_at", rCtx.NextScheduledAt)
	addBuiltinContextValue(values, "context.run.timezone", rCtx.ScheduleTimezone)
	if rootDAGRunContextAvailable(rCtx) {
		addBuiltinContextValue(values, "context.run.root_name", rCtx.RootDAGRun.Name)
		addBuiltinContextValue(values, "context.run.root_id", rCtx.RootDAGRun.ID)
	}
	addBuiltinContextValue(values, "context.attempt.id", rCtx.AttemptID)
	addBuiltinContextValue(values, "context.step.id", step.ID)
	addBuiltinContextValue(values, "context.step.name", step.Name)
	addBuiltinContextEnvValue(values, "context.step.repeat_index", scope, runenv.EnvKeyDAGRunStepRepeatIndex)
	addBuiltinContextValue(values, "context.trigger.type", rCtx.TriggerType.String())
	addBuiltinContextValue(values, "context.trigger.actor", rCtx.TriggerActor)
	addBuiltinContextEnvValue(values, "context.run.status", scope, runenv.EnvKeyDAGRunStatus)
	addBuiltinContextEnvValue(values, "context.paths.log_file", scope, runenv.EnvKeyDAGRunLogFile)
	addBuiltinContextEnvValue(values, "context.paths.work_dir", scope, runenv.EnvKeyDAGRunWorkDir)
	addBuiltinContextEnvValue(values, "context.paths.artifacts_dir", scope, runenv.EnvKeyDAGRunArtifactsDir)
	addBuiltinContextEnvValue(values, "context.paths.wiki_dir", scope, runenv.EnvKeyDAGWikiDir)
	addBuiltinContextEnvValue(values, "context.paths.docs_dir", scope, runenv.EnvKeyDAGDocsDir)
	addBuiltinContextEnvValue(values, "context.paths.step_stdout_file", scope, runenv.EnvKeyDAGRunStepStdoutFile)
	addBuiltinContextEnvValue(values, "context.paths.step_stderr_file", scope, runenv.EnvKeyDAGRunStepStderrFile)
	addBuiltinContextEnvValue(values, "context.paths.step_output_file", scope, runenv.EnvKeyDAGUOutputFile)
	addBuiltinContextValue(values, "context.profile.name", rCtx.ProfileName)
	addBuiltinContextValue(values, "context.profile.resolved_at", rCtx.ProfileResolvedAt)
	addBuiltinContextEnvValue(values, "context.pushback.iteration", scope, runenv.EnvKeyDAGPushBackIteration)
	addBuiltinContextEnvValue(values, "context.pushback.previous_stdout_file", scope, runenv.EnvKeyDAGPushBackPreviousStdoutFile)
	return cmnvalue.NewBuiltinContext(values)
}

func dagName(rCtx Context) string {
	if rCtx.DAG == nil {
		return ""
	}
	return rCtx.DAG.Name
}

func rootDAGRunContextAvailable(rCtx Context) bool {
	if rCtx.RootDAGRun.Zero() {
		return false
	}
	if rCtx.DAG != nil && rCtx.RootDAGRun.Name == rCtx.DAG.Name && rCtx.RootDAGRun.ID == rCtx.DAGRunID {
		return false
	}
	return true
}

func addBuiltinContextValue(values map[string]string, path string, value string) {
	if value == "" {
		return
	}
	values[path] = value
}

func addBuiltinContextEnvValue(values map[string]string, path string, scope *cmnvalue.EnvScope, key string) {
	if scope == nil {
		return
	}
	value, ok := scope.Get(key)
	if !ok {
		return
	}
	addBuiltinContextValue(values, path, value)
}

func resolveRuntimeString(ctx context.Context, raw string, field cmnvalue.Field) (string, error) {
	return resolverFromEnv(ctx, GetEnv(ctx)).String(ctx, raw, field)
}

func resolveRuntimeObject(ctx context.Context, obj any, field cmnvalue.Field) (any, error) {
	return resolverFromEnv(ctx, GetEnv(ctx)).Object(ctx, obj, field)
}

func resolveRuntimeInt(ctx context.Context, raw string, field cmnvalue.Field) (int, error) {
	return resolverFromEnv(ctx, GetEnv(ctx)).Int(ctx, raw, field)
}

func resolveWithEnvScope(ctx context.Context, env Env, scope *cmnvalue.EnvScope, raw string, field cmnvalue.Field) (string, error) {
	copy := env
	copy.Scope = scope
	return resolverFromEnv(ctx, copy).String(ctx, raw, field)
}

// ValueResolver returns a semantic value resolver for the runtime environment in ctx.
func ValueResolver(ctx context.Context) cmnvalue.Resolver {
	return resolverFromEnv(ctx, GetEnv(ctx))
}

// ValueResolverWithScope returns a semantic value resolver using scope as the runtime env scope.
func ValueResolverWithScope(ctx context.Context, scope *cmnvalue.EnvScope) cmnvalue.Resolver {
	env := GetEnv(ctx)
	env.Scope = scope
	return resolverFromEnv(ctx, env)
}

// ResolveString resolves raw with the semantic field in the runtime environment.
func ResolveString(ctx context.Context, raw string, field cmnvalue.Field) (string, error) {
	return ValueResolver(ctx).String(ctx, raw, field)
}

// templateConfigEvalVariables clones the user env map and seeds omitted named DAG
// params with empty strings for template executor config evaluation.
func templateConfigEvalVariables(env Env) map[string]string {
	vars := env.UserEnvsMap()
	if env.DAG == nil || len(env.DAG.ParamDefs) == 0 {
		return vars
	}

	cloned := make(map[string]string, len(vars)+len(env.DAG.ParamDefs))
	maps.Copy(cloned, vars)

	for _, def := range env.DAG.ParamDefs {
		name := strings.TrimSpace(def.Name)
		if name == "" || isPositionalParamName(name) {
			continue
		}
		if _, ok := cloned[name]; ok {
			continue
		}
		cloned[name] = ""
	}

	return cloned
}

// templateConfigEvalEntries returns vars as step env entries. An entry that
// holds an output restored masked keeps its mark, so a read of it counts.
func templateConfigEvalEntries(scope *cmnvalue.EnvScope, vars map[string]string) []cmnvalue.EnvEntry {
	entries := make([]cmnvalue.EnvEntry, 0, len(vars))
	for name, value := range vars {
		entry := cmnvalue.EnvEntry{Key: name, Value: value, Source: cmnvalue.EnvSourceStepEnv}
		if prev, ok := scope.GetEntry(name); ok && prev.Masked && prev.Value == value {
			entry.Masked, entry.Origin = true, prev.Origin
		}
		entries = append(entries, entry)
	}
	return entries
}

// isPositionalParamName reports whether a param name is a positional index rather
// than a named parameter.
func isPositionalParamName(name string) bool {
	_, err := strconv.Atoi(name)
	return err == nil
}

// GenerateSubDAGRunID generates a unique run ID based on the current DAG run ID, step name, and parameters.
func GenerateSubDAGRunID(ctx context.Context, params string, repeated bool) string {
	return GenerateSubDAGRunIDForTarget(ctx, "", params, repeated)
}

// GenerateSubDAGRunIDForTarget generates a unique run ID for a sub-DAG target.
// Including the target keeps deterministic IDs stable for retries while avoiding
// collisions when one parent step dispatches different child DAGs with identical params.
func GenerateSubDAGRunIDForTarget(ctx context.Context, dagName, params string, repeated bool) string {
	identity := params
	if dagName != "" {
		identity = dagName + "\x00" + params
	}

	if repeated {
		// If this is a repeated sub DAG run, we need to generate a unique ID with randomness
		// to avoid collisions with previous runs.
		randomBytes := make([]byte, 8)
		if _, err := rand.Read(randomBytes); err != nil {
			randomBytes = fmt.Appendf(nil, "%d", time.Now().UnixNano())
		}
		return stringutil.Base58EncodeSHA256(
			fmt.Sprintf("%s:%s:%s:%x", GetEnv(ctx).DAGRunID, GetEnv(ctx).Step.Name, identity, randomBytes),
		)
	}
	env := GetEnv(ctx)
	return stringutil.Base58EncodeSHA256(
		fmt.Sprintf("%s:%s:%s", env.DAGRunID, env.Step.Name, identity),
	)
}
