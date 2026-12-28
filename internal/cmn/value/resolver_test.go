// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value_test

import (
	"context"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolverConstLoadResolvesConstsAndPreservesRuntimeBindings(t *testing.T) {
	ctx := context.Background()
	resolver := value.NewResolver(
		value.StaticScope{Consts: value.Values{"service": "api"}},
		value.RuntimeScope{Consts: value.Values{"service": "api"}},
	)

	got, err := resolver.String(ctx, "${consts.service}", value.ConstLoadField("consts.image"))
	require.NoError(t, err)
	assert.Equal(t, "api", got)

	got, err = resolver.String(ctx, "${params.environment}", value.ConstLoadField("consts.bad"))
	require.NoError(t, err)
	assert.Equal(t, "${params.environment}", got)
}

func TestResolveRefSinglePass(t *testing.T) {
	t.Parallel()

	templateText := "  Hello, {{ .name }}! ${env.NESTED} `command`\n"
	resolver := value.NewResolver(
		value.StaticScope{},
		value.RuntimeScope{
			Env: testEnvScope(map[string]string{
				"TEMPLATE": templateText,
				"NESTED":   "must-not-expand",
			}),
		},
	)

	got, err := resolver.ResolveRef(
		context.Background(),
		"${env.TEMPLATE}",
		value.TemplateConfigField("with.template_ref"),
	)
	require.NoError(t, err)
	assert.Equal(t, templateText, got)
}

func TestResolverKeepsInsertedText(t *testing.T) {
	t.Parallel()

	fields := []struct {
		name  string
		field value.Field
	}{
		{name: "executor", field: value.ExecutorConfigField("steps[0].with.password")},
		{name: "root env", field: value.DAGEnvField("env.COPY")},
		{name: "runtime env", field: value.RuntimeDAGEnvField("env.COPY")},
		{name: "step env", field: value.StepEnvField("steps[0].env.COPY")},
		{name: "directory", field: value.StepDirField("steps[0].working_dir")},
	}
	texts := []struct {
		name string
		text string
	}{
		{name: "escaped dollar", text: `p\$INSERTED`},
		{name: "environment variable", text: `$INSERTED/data`},
		{name: "braced variable", text: `${INSERTED}/data`},
		{name: "scoped reference", text: `${env.INSERTED}`},
		{name: "parameter reference", text: `${params.other}`},
		{name: "JSON reference", text: `${DATA.part}`},
		{name: "quoted JSON reference", text: `"${DATA.part}"`},
		{name: "empty", text: ""},
	}
	for _, field := range fields {
		for _, text := range texts {
			t.Run(field.name+"/"+text.name, func(t *testing.T) {
				t.Parallel()

				resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
					Params: value.Values{"text": text.text, "other": "expanded"},
					Env: testEnvScope(map[string]string{
						"INSERTED": "expanded",
						"DATA":     `{"part":"expanded"}`,
					}),
				})
				got, err := resolver.String(context.Background(), "before ${params.text} after", field.field)
				require.NoError(t, err)
				assert.Equal(t, "before "+text.text+" after", got)
			})
		}
	}
}

// A secret is inserted as it is, however a field reads it. Other values keep
// the references that a later phase resolves.
func TestResolverKeepsSecretText(t *testing.T) {
	t.Parallel()

	scope := testEnvScope(map[string]string{
		"INSERTED":    "expanded",
		"ALIAS":       "${SECRET}",
		"HOLDER":      "x-pa$INSERTED-$INSERTED",
		"JSON":        `{"password":"pa\"$INSERTED","host":"$INSERTED"}`,
		"HTML_JSON":   `{"password":"pa\u0026$INSERTED"}`,
		"SHORT_ALIAS": "${DOLLAR}",
		"HOME_BIN":    "$HOME_DIR/bin",
		"HOME_DIR":    "/opt",
	}).
		WithEntry("DOLLAR", "$", value.EnvSourceSecret).
		WithEntry("PREFIX", "$HOME", value.EnvSourceSecret).
		WithEntry("AMPERSAND", "pa&$INSERTED", value.EnvSourceSecret).
		WithEntry("SECRET", "pa$INSERTED", value.EnvSourceSecret).
		WithEntry("BRACED", "pa${INSERTED}", value.EnvSourceSecret).
		WithEntry("FALLBACK", "${NOPE:-$INSERTED}", value.EnvSourceSecret).
		WithEntry("NESTED", "ab${cd$INSERTED}ef", value.EnvSourceSecret).
		WithEntry("QUOTE", `pa"$INSERTED`, value.EnvSourceSecret).
		WithEntry("DATA", `{"password":"pa$INSERTED"}`, value.EnvSourceSecret)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	fields := []struct {
		name  string
		field value.Field
	}{
		{name: "executor", field: value.ExecutorConfigField("steps[0].with.password")},
		{name: "host config", field: value.HostConfigObjectField("smtp")},
		{name: "workflow", field: value.WorkflowField("steps[0].llm.system")},
		{name: "condition", field: value.ConditionRuntimeValueField("preconditions[0].condition")},
		{name: "step env", field: value.StepEnvField("steps[0].env.COPY")},
		{name: "container", field: value.ContainerField("container.user")},
		{name: "direct command", field: value.DirectCommandField("steps[0].run", value.CommandContext{})},
		{name: "directory", field: value.StepDirField("steps[0].working_dir")},
	}
	texts := []struct {
		name, raw, want string
	}{
		{name: "braced", raw: "${SECRET}", want: "pa$INSERTED"},
		{name: "unbraced", raw: "$SECRET", want: "pa$INSERTED"},
		{name: "quoted", raw: `{"password":"${SECRET}"}`, want: `{"password":"pa$INSERTED"}`},
		{name: "braced reference in secret", raw: "${BRACED}", want: "pa${INSERTED}"},
		{name: "reference in a fallback in secret", raw: "${FALLBACK}", want: "${NOPE:-$INSERTED}"},
		{name: "reference in braces in secret", raw: "${NESTED}", want: "ab${cd$INSERTED}ef"},
		{name: "JSON path", raw: "${DATA.password}", want: "pa$INSERTED"},
		{name: "alias", raw: "${ALIAS}", want: "pa$INSERTED"},
		{name: "value that holds a secret", raw: "${HOLDER}", want: "x-pa$INSERTED-expanded"},
		{name: "JSON that holds a secret", raw: "${JSON}", want: `{"password":"pa\"$INSERTED","host":"expanded"}`},
		{name: "JSON with HTML escapes", raw: "${HTML_JSON}", want: `{"password":"pa\u0026$INSERTED"}`},
		{name: "JSON path to a held secret", raw: "${JSON.password}", want: `pa"$INSERTED`},
		{name: "JSON path beside a held secret", raw: "${JSON.host}", want: "expanded"},
		{name: "alias of a short secret", raw: "${SHORT_ALIAS}", want: "$"},
		{name: "reference longer than a secret", raw: "${HOME_BIN}", want: "/opt/bin"},
		{name: "beside a reference", raw: "${SECRET}:$INSERTED", want: "pa$INSERTED:expanded"},
	}
	for _, field := range fields {
		for _, text := range texts {
			t.Run(field.name+"/"+text.name, func(t *testing.T) {
				t.Parallel()

				got, err := resolver.Object(context.Background(), []any{text.raw}, field.field)
				require.NoError(t, err)
				assert.Equal(t, []any{text.want}, got)
			})
		}
	}
}

func TestResolverExpandsAuthoredText(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
		Params: value.Values{"text": `p\$INSERTED`, "path": "/data"},
		Env:    testEnvScope(map[string]string{"INSERTED": "expanded"}),
	})
	got, err := resolver.Object(context.Background(), map[string]any{
		"nested": []any{"${params.text}:$INSERTED", `\$INSERTED`, "$INSERTED${params.path}", "$INSERTED${env.MISSING}", `$INSERTED\$INSERTED`},
	}, value.ExecutorConfigField("steps[0].with"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"nested": []any{`p\$INSERTED:expanded`, "$INSERTED", "expanded/data", "expanded${env.MISSING}", "expanded$INSERTED"},
	}, got)
}

// Completion runs over a value that loading already resolved, so escapes stay as
// loading left them while names in the given scope still expand.
func TestResolverDAGEnvCompletion(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
		Env: testEnvScope(map[string]string{"RUN": "run-1"}),
	})
	got, err := resolver.String(context.Background(), `p\$RUN:$RUN`, value.DAGEnvCompletionField("env.COPY"))
	require.NoError(t, err)
	assert.Equal(t, `p\$RUN:run-1`, got)
}

func TestResolverInsertionInDynamicFields(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX commands")
	}

	fields := []struct {
		name  string
		field value.Field
	}{
		{name: "parameter", field: value.DynamicParamEvalField("params[0].eval")},
		{name: "condition", field: value.ConditionEvalField("preconditions[0].eval")},
	}
	tests := []struct {
		name string
		raw  string
		text string
		want string
	}{
		{name: "backtick data", raw: "${params.text}", text: "`printf executed`", want: "`printf executed`"},
		{name: "dollar data", raw: "${params.text}", text: "$(printf executed)", want: "$(printf executed)"},
		{name: "backtick command", raw: "`printf '%s' '${params.text}' | tr a-z A-Z`", text: "hello", want: "HELLO"},
		{name: "dollar command", raw: "$(printf '%s' '${params.text}' | tr a-z A-Z)", text: "hello", want: "HELLO"},
		{name: "unresolved backtick", raw: "`printf '%s' ${env.MISSING}`", want: "${env.MISSING}"},
		{name: "unresolved dollar", raw: "$(printf '%s' ${env.MISSING})", want: "${env.MISSING}"},
	}
	for _, field := range fields {
		for _, test := range tests {
			t.Run(field.name+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
					Params: value.Values{"text": test.text},
				})
				got, err := resolver.String(context.Background(), test.raw, field.field)
				require.NoError(t, err)
				assert.Equal(t, test.want, got)
			})
		}
	}
}

func TestResolveRefValidation(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(
		value.StaticScope{Consts: value.Values{"object": map[string]any{"template": "value"}}},
		value.RuntimeScope{
			Consts: value.Values{"object": map[string]any{"template": "value"}},
			Env:    testEnvScope(map[string]string{"EMPTY": " \n"}),
		},
	)

	tests := []struct {
		name  string
		token string
		err   string
	}{
		{name: "invalid token", token: "env.TEMPLATE", err: "must be one complete scoped value reference"},
		{name: "missing value", token: "${env.MISSING}", err: "unknown env.MISSING binding"},
		{name: "non-string value", token: "${consts.object}", err: "must resolve to a string"},
		{name: "empty value", token: "${env.EMPTY}", err: "resolved to an empty string"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := resolver.ResolveRef(
				context.Background(),
				tt.token,
				value.TemplateConfigField("with.template_ref"),
			)
			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestResolverUnresolvedStrictReferencesPreserve(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(
		value.StaticScope{
			Consts: value.Values{"service": "api"},
			Params: value.Values{"environment": nil},
		},
		value.RuntimeScope{
			Consts: value.Values{"service": "api"},
		},
	)

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "unknown const", raw: "${consts.missing}", want: "${consts.missing}"},
		{name: "missing param value", raw: "${params.environment}", want: "${params.environment}"},
		{name: "missing env value", raw: "${env.RUNTIME_ONLY}", want: "${env.RUNTIME_ONLY}"},
		{name: "missing step output", raw: "${steps.build.outputs.image}", want: "${steps.build.outputs.image}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.String(context.Background(), tt.raw, value.WorkflowField("run"))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolverReportsDedupedValueReferenceNotices(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "unknown const", raw: "${consts.missing} ${consts.missing}", want: "${consts.missing}"},
		{name: "missing param value", raw: "${params.environment}", want: "${params.environment}"},
		{name: "missing env value", raw: "${env.RUNTIME_ONLY}", want: "${env.RUNTIME_ONLY}"},
		{name: "missing step output", raw: "${steps.build.outputs.image}", want: "${steps.build.outputs.image}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var collector value.ValueReferenceNoticeCollector
			resolver := value.NewResolver(
				value.StaticScope{
					Consts: value.Values{"service": "api"},
					Params: value.Values{"environment": nil},
				},
				value.RuntimeScope{
					Consts: value.Values{"service": "api"},
					Env:    value.NewEnvScope(nil, false),
					Steps:  map[string]value.StepInfo{},
				},
				value.WithValueReferenceNotices(&collector),
			)
			ctx := context.Background()
			got, err := resolver.String(ctx, tt.raw, value.WorkflowField("steps[0].run"))

			require.NoError(t, err)
			assert.Contains(t, got, tt.want)
			notices := collector.Notices()
			require.Len(t, notices, 1)
			assert.Equal(t, "steps[0].run", notices[0].FieldPath)
			assert.Equal(t, tt.want, notices[0].Token)
		})
	}
}

// ReportNotices reports what String reports, with the scope String uses for
// the field: a command of a sandbox does not see the tools of the DAG.
func TestResolverReportNotices(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntries(map[string]string{"TOOL_HOME": "/worker/tool"}, value.EnvSourceTools)
	host := value.DirectCommandField("steps[0].run", value.CommandContext{})
	sandbox := value.DirectCommandField("steps[0].run", value.CommandContext{Target: value.CommandTargetSandbox})

	tests := []struct {
		name  string
		raw   string
		field value.Field
		want  []string
	}{
		{name: "unknown const", raw: "${consts.missing} ${consts.missing}", field: host, want: []string{"${consts.missing}"}},
		{name: "tool on host", raw: "${env.TOOL_HOME}", field: host},
		{name: "tool in sandbox", raw: "${env.TOOL_HOME}", field: sandbox, want: []string{"${env.TOOL_HOME}"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resolved, reported value.ValueReferenceNoticeCollector
			_, err := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope},
				value.WithValueReferenceNotices(&resolved)).String(ctx, tt.raw, tt.field)
			require.NoError(t, err)
			value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope},
				value.WithValueReferenceNotices(&reported)).ReportNotices(ctx, tt.raw, tt.field)

			assert.Equal(t, resolved.Notices(), reported.Notices())
			var tokens []string
			for _, notice := range reported.Notices() {
				tokens = append(tokens, notice.Token)
			}
			assert.Equal(t, tt.want, tokens)
		})
	}
}

func TestResolverPreservesUnsupportedSyntaxAsOrdinaryContent(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	tests := []string{
		"${params...}",
		"$params.name",
		"${steps.build.output.image}",
	}

	for _, raw := range tests {
		got, err := resolver.String(context.Background(), raw, value.WorkflowField("steps[0].run"))

		require.NoError(t, err)
		assert.Equal(t, raw, got)
	}
}

func TestResolverStaticValidationResolvesParamsAndLeavesOtherNamespacesUnresolved(t *testing.T) {
	ctx := context.Background()
	output := `{"image":"repo/app:1"}`
	resolver := value.NewResolver(
		value.StaticScope{
			Consts: value.Values{"service": "api"},
			Params: value.Values{"name": nil},
		},
		value.RuntimeScope{
			Consts: value.Values{"service": "api"},
			Params: value.Values{"name": "prod"},
			Steps: map[string]value.StepInfo{
				"build": {DeclaredOutputs: &output},
			},
		},
	)

	tests := []struct {
		raw  string
		want string
	}{
		{raw: "${params.name}", want: "prod"},
		{raw: "${env.NAME}", want: "${env.NAME}"},
		{raw: "${steps.build.outputs.image}", want: "repo/app:1"},
		{raw: "$params.name", want: "$params.name"},
		{raw: "$env.NAME", want: "$env.NAME"},
		{raw: "$steps.build", want: "$steps.build"},
		{raw: "$consts.service", want: "$consts.service"},
	}

	for _, tt := range tests {
		got, err := resolver.String(ctx, tt.raw, value.StaticValidationField("field"))
		require.NoError(t, err)
		assert.Equal(t, tt.want, got)
	}
}

func TestResolverParamDeclarationsAreNotRuntimeValues(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(
		value.StaticScope{Params: value.Values{"name": nil}},
		value.RuntimeScope{},
	)

	got, err := resolver.String(context.Background(), "${params.name}", value.StepDirField("working_dir"))

	require.NoError(t, err)
	assert.Equal(t, "${params.name}", got)
}

func TestResolverWorkflowFieldUsesNonOSEnvAndStepRefsOnly(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("SCOPED", "from-scope", value.EnvSourceDAGEnv).
		WithEntry("OS_SCOPED", "from-os-scope", value.EnvSourceOS)
	output := `{"image":"repo/app:1"}`
	resolver := value.NewResolver(
		value.StaticScope{},
		value.RuntimeScope{
			Env: scope,
			Steps: map[string]value.StepInfo{
				"build": {Stdout: "stdout.txt", Outputs: &output, DeclaredOutputs: &output},
			},
		},
	)

	got, err := resolver.String(ctx, "$SCOPED:$OS_SCOPED:${build.stdout}:${build.outputs.image}:${steps.build.outputs.image}", value.WorkflowField("steps[0].command"))
	require.NoError(t, err)
	assert.Equal(t, "from-scope:$OS_SCOPED:stdout.txt:repo/app:1:repo/app:1", got)
}

// A reference reads a part of an output, also of one that holds the text of a
// JSON object or list, as an output in the output file can. The short form
// reads other text as text, so an index picks a character. Once the step has
// published its outputs, a missing output or part fails the field. Until then,
// the reference stays as text.
func TestResolverStepOutputPart(t *testing.T) {
	t.Parallel()

	outputs := `{"meta":"{\"image\":{\"tag\":\"v1\"},\"tags\":[\"a\",\"b\"]}","note":"plain","code":"123","count":3}`
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
		Steps: map[string]value.StepInfo{
			"build":   {Outputs: &outputs, DeclaredOutputs: &outputs, Published: true},
			"pending": {},
		},
	})

	tests := []struct {
		raw     string
		want    string
		wantErr string
	}{
		{raw: "${steps.build.outputs.meta.image.tag}", want: "v1"},
		{raw: "${steps.build.outputs.meta.tags[1]}", want: "b"},
		{raw: "${build.outputs.meta.tags[0]}", want: "a"},
		{raw: "${build.outputs.code[0]}", want: "1"},
		{raw: "${steps.pending.outputs.meta.tag}", want: "${steps.pending.outputs.meta.tag}"},
		{raw: `\${steps.build.outputs.digest}`, want: "${steps.build.outputs.digest}"},
		{raw: "${steps.build.outputs.digest}", wantErr: `step "build" published no output "digest"; it published: code, count, meta, note`},
		{raw: "${steps.build.outputs.meta.tags[2]}", wantErr: `output "meta" of step "build" has no part ".tags[2]"`},
		{raw: "${steps.build.outputs.note.text}", wantErr: `output "note" of step "build" is not JSON, so it has no part ".text"`},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			t.Parallel()

			got, err := resolver.String(context.Background(), tt.raw, value.WorkflowField("run"))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolverDirectCommandFieldUsesDirectOSFallback(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_DIRECT_OS", "from-os")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(ctx, "$VALUE_RESOLUTION_DIRECT_OS", value.DirectCommandField("steps[0].command", value.CommandContext{}))
	require.NoError(t, err)
	assert.Equal(t, "from-os", got)
}

func TestResolverDockerDirectCommandFieldPreservesTargetEnv(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_DOCKER_TARGET", "from-host")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(
		ctx,
		"$VALUE_RESOLUTION_DOCKER_TARGET",
		value.DirectCommandField("container.command[0]", value.CommandContext{Target: value.CommandTargetDocker}),
	)
	require.NoError(t, err)
	assert.Equal(t, "$VALUE_RESOLUTION_DOCKER_TARGET", got)
}

// A variable of the host is not one of a sandboxed command, which gets it from
// the variables of its sandbox, if they have it.
func TestResolverSandboxCommandFieldsPreserveSandboxEnv(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_SANDBOX", "from-host")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	for _, tt := range []struct {
		name  string
		shell []string
		field func(string, value.CommandContext) value.Field
	}{
		{name: "direct command", field: value.DirectCommandField},
		{name: "direct shell", shell: []string{"direct"}, field: value.DirectCommandField},
		{name: "shell command", shell: []string{"/bin/sh"}, field: value.ShellCommandField},
		{name: "command script", shell: []string{"/bin/sh"}, field: value.CommandScriptField},
	} {
		t.Run(tt.name, func(t *testing.T) {
			command := value.CommandContext{Target: value.CommandTargetSandbox, Shell: tt.shell, ShellConfigured: len(tt.shell) > 0}
			got, err := resolver.String(ctx, "$VALUE_RESOLUTION_SANDBOX", tt.field("steps[0].run", command))
			require.NoError(t, err)
			assert.Equal(t, "$VALUE_RESOLUTION_SANDBOX", got)
		})
	}
}

// A command of a sandbox resolves a variable that the tools of the DAG set to
// the value of the DAG, since the tools belong to this host.
func TestResolverSandboxCommandFieldsSkipTools(t *testing.T) {
	scope := value.NewEnvScope(nil, false).
		WithEntries(map[string]string{"PATH": "/dag/bin"}, value.EnvSourceDAGEnv).
		WithEntries(map[string]string{"PATH": "/worker/bin"}, value.EnvSourceTools)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	sandbox := value.CommandContext{Target: value.CommandTargetSandbox}
	got, err := resolver.String(context.Background(), "$PATH", value.DirectCommandField("steps[0].run", sandbox))
	require.NoError(t, err)
	assert.Equal(t, "/dag/bin", got)

	got, err = resolver.String(context.Background(), "$PATH", value.DirectCommandField("steps[0].run", value.CommandContext{}))
	require.NoError(t, err)
	assert.Equal(t, "/worker/bin", got)
}

func TestResolverSSHCommandFieldsPreserveRemoteEnv(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_SSH_REMOTE", "from-host")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})
	command := value.CommandContext{Target: value.CommandTargetSSH}

	for _, tt := range []struct {
		name  string
		field value.Field
	}{
		{name: "direct command", field: value.DirectCommandField("steps[0].command", command)},
		{name: "shell command", field: value.ShellCommandField("steps[0].run", command)},
		{name: "command script", field: value.CommandScriptField("steps[0].run", command)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.String(ctx, "$VALUE_RESOLUTION_SSH_REMOTE", tt.field)
			require.NoError(t, err)
			assert.Equal(t, "$VALUE_RESOLUTION_SSH_REMOTE", got)
		})
	}
}

func TestResolverCommandScriptFieldDefersScopeVarsAndExpandsStepRefs(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).WithEntry("SCRIPT_VALUE", "`echo unsafe`", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(
		value.StaticScope{},
		value.RuntimeScope{
			Env: scope,
			Steps: map[string]value.StepInfo{
				"prep": {Stdout: "ready"},
			},
		},
	)

	got, err := resolver.String(ctx, "echo $SCRIPT_VALUE ${prep.stdout}", value.CommandScriptField("steps[0].run", value.CommandContext{ShellConfigured: true}))
	require.NoError(t, err)
	assert.Equal(t, "echo $SCRIPT_VALUE ready", got)
}

func TestResolverShellCommandFieldDefersScopeVarsAndExpandsStepRefs(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).WithEntry("ROOT_VALUE", "${params.environment}", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(
		value.StaticScope{},
		value.RuntimeScope{
			Env: scope,
			Steps: map[string]value.StepInfo{
				"prep": {Stdout: "ready"},
			},
		},
	)

	got, err := resolver.String(ctx, `printf '%s\n' "$ROOT_VALUE" ${prep.stdout}`, value.ShellCommandField("steps[0].run", value.CommandContext{
		Target:          value.CommandTargetLocal,
		Shell:           []string{"/bin/sh"},
		ShellConfigured: true,
	}))

	require.NoError(t, err)
	assert.Equal(t, `printf '%s\n' "$ROOT_VALUE" ready`, got)
}

func TestResolverShellCommandFieldInlinesSafeHomeRelativeScopeVars(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("TEST_FILE", "~/.dagu-test-file", value.EnvSourceDAGEnv).
		WithEntry("UNSAFE_FILE", "~/$(printf unsafe)", value.EnvSourceDAGEnv).
		WithEntry("KEY_FILE", "~/.ssh/id_deploy", value.EnvSourceSecret)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})
	command := value.CommandContext{
		Target:          value.CommandTargetLocal,
		Shell:           []string{"/bin/sh"},
		ShellConfigured: true,
	}

	// A secret never enters the command text, even in a home-relative shape.
	got, err := resolver.String(ctx, "touch $TEST_FILE $UNSAFE_FILE $KEY_FILE", value.ShellCommandField("steps[0].run", command))

	require.NoError(t, err)
	assert.Equal(t, "touch ~/.dagu-test-file $UNSAFE_FILE $KEY_FILE", got)
}

func TestResolverPowerShellCommandFieldExpandsDaguScopeVars(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("TEXT", "hello", value.EnvSourceDAGEnv).
		WithEntry("DEV_PCENT", "90", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})
	command := value.CommandContext{
		Target:          value.CommandTargetLocal,
		Shell:           []string{"powershell"},
		ShellConfigured: true,
	}

	got, err := resolver.String(
		ctx,
		`echo "action says ${TEXT}"; if ($env:DEV_PCENT) { exit 0 }`,
		value.ShellCommandField("steps[0].run", command),
	)

	require.NoError(t, err)
	assert.Equal(t, `echo "action says hello"; if ($env:DEV_PCENT) { exit 0 }`, got)
}

func TestResolverDotenvPathPreservesMissingParamReference(t *testing.T) {
	ctx := context.Background()
	resolver := value.NewResolver(
		value.StaticScope{
			Params: value.Values{"environment": ""},
		},
		value.RuntimeScope{},
	)

	got, err := resolver.String(ctx, ".env.${params.environment}", value.DotenvPathField("dotenv[0]"))

	require.NoError(t, err)
	assert.Equal(t, ".env.${params.environment}", got)
}

func TestResolverStepArtifactOutputExpandsVarAfterWindowsSeparator(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("LOG_NAME", "prepared-output", value.EnvSourceStepEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	got, err := resolver.String(ctx, `C:\tmp\${LOG_NAME}.log`, value.StepArtifactOutputField("stdout"))

	require.NoError(t, err)
	assert.Equal(t, `C:\tmp\prepared-output.log`, got)
}

// A backslash in a path field is a Windows separator rather than an escape
// marker, so every reference form after it resolves. Ordinary fields keep
// the escape.
func TestResolverPathFieldResolvesReferenceAfterBackslash(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("NAME", "order-1.txt", value.EnvSourceStepEnv)
	resolver := value.NewResolver(
		value.StaticScope{},
		value.RuntimeScope{Params: value.Values{"name": "prod"}, Env: scope},
	)

	tests := []struct {
		name  string
		raw   string
		field value.Field
		want  string
	}{
		{name: "StdoutParam", raw: `C:\out\${params.name}.log`, field: value.StepArtifactOutputField("stdout"), want: `C:\out\prod.log`},
		{name: "StepDirEnvReference", raw: `C:\work\${env.NAME}`, field: value.StepDirField("working_dir"), want: `C:\work\order-1.txt`},
		{name: "DotenvUnqualifiedEnv", raw: `C:\cfg\${NAME}`, field: value.DotenvPathField("dotenv[0]"), want: `C:\cfg\order-1.txt`},
		{name: "EvenRunKeptAsWritten", raw: `C:\out\\${params.name}`, field: value.StructuredOutputPathField("output.x.path"), want: `C:\out\\prod`},
		{name: "OrdinaryFieldEscapes", raw: `C:\done\${NAME}`, field: value.WorkflowField("value"), want: `C:\done${NAME}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.String(ctx, tt.raw, tt.field)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Only the keys an object field names as paths read a backslash as path
// text; the other keys keep the escape, and nested keys are named with dots.
func TestResolverObjectPathKeys(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("NAME", "order-1.txt", value.EnvSourceStepEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})
	field := value.ExecutorConfigField("with").WithPathKeys("destination", "import.input_file", "files.report")

	got, err := resolver.Object(ctx, map[string]any{
		"destination": `C:\done\${NAME}`,
		"content":     `\${NAME}`,
		"overwrite":   true,
		"mode":        nil,
		"import": map[string]any{
			"input_file": `C:\in\${NAME}`,
			"table":      `\${NAME}`,
		},
		"files": map[string]string{
			"report": `C:\r\${NAME}`,
			"note":   `\${NAME}`,
		},
	}, field)

	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"destination": `C:\done\order-1.txt`,
		"content":     "${NAME}",
		"overwrite":   true,
		"mode":        nil,
		"import": map[string]any{
			"input_file": `C:\in\order-1.txt`,
			"table":      "${NAME}",
		},
		"files": map[string]string{
			"report": `C:\r\order-1.txt`,
			"note":   "${NAME}",
		},
	}, got)
}

func TestPathFieldReadsReferenceAfterBackslash(t *testing.T) {
	raw := `C:\out\${steps.build.outputs.image}`
	path := value.StepArtifactOutputField("stdout")
	ordinary := value.WorkflowField("value")

	refs := path.StepOutputReferences(raw)
	require.Len(t, refs, 1)
	assert.Equal(t, "build", refs[0].StepName)
	assert.True(t, path.HasValueReference(raw))
	assert.True(t, path.HasStepRuntimeOutputReference(`C:\out\${build.outputs.image}`, "build"))

	assert.Empty(t, ordinary.StepOutputReferences(raw))
	assert.False(t, ordinary.HasValueReference(raw))
}

func TestResolverPowerShellCommandFieldPreservesEnvMemberAccess(t *testing.T) {
	ctx := context.Background()
	scope := value.NewEnvScope(nil, false).
		WithEntry("DEV_PCENT", "90", value.EnvSourceDAGEnv).
		WithEntry("DEV_ALERT", "80", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})
	command := value.CommandContext{
		Target:          value.CommandTargetLocal,
		Shell:           []string{"powershell"},
		ShellConfigured: true,
	}

	got, err := resolver.String(
		ctx,
		"if ([int]($env:DEV_PCENT) -ge [int]($env:DEV_ALERT)) { exit 0 } else { exit 1 }",
		value.ConditionCommandField("preconditions[0].condition", command),
	)

	require.NoError(t, err)
	assert.Equal(t, "if ([int]($env:DEV_PCENT) -ge [int]($env:DEV_ALERT)) { exit 0 } else { exit 1 }", got)
}

func TestResolverConditionCommandResolvesBuildInput(t *testing.T) {
	ctx := context.Background()
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
		Inputs: value.Values{"source": "/tmp/source.txt"},
	})
	command := value.CommandContext{
		Target:          value.CommandTargetLocal,
		Shell:           []string{"sh"},
		ShellConfigured: true,
	}

	got, err := resolver.String(
		ctx,
		`test -f "${inputs.source}"`,
		value.ConditionCommandField("preconditions[0].condition", command),
	)

	require.NoError(t, err)
	assert.Equal(t, `test -f "/tmp/source.txt"`, got)
}

func TestResolverHostConfigObjectUsesScopedEnvWithoutOSFallback(t *testing.T) {
	type config struct {
		Name     string
		Ref      string
		Password string
		Home     string
	}

	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_HOST_OS", "from-os")
	// A password can hold text that looks like a reference.
	const password = "p$HOST_NAME-${HOST_NAME}"
	scope := value.NewEnvScope(nil, false).
		WithEntry("HOST_NAME", "from-scope", value.EnvSourceDAGEnv).
		WithEntry("PASSWORD", password, value.EnvSourceSecret)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	gotAny, err := resolver.Object(ctx, config{
		Name:     "$HOST_NAME",
		Ref:      "${env.HOST_NAME}",
		Password: "${env.PASSWORD}",
		Home:     "$VALUE_RESOLUTION_HOST_OS",
	}, value.HostConfigObjectField("smtp"))
	require.NoError(t, err)
	got, ok := gotAny.(config)
	require.True(t, ok)
	assert.Equal(t, "from-scope", got.Name)
	assert.Equal(t, "from-scope", got.Ref)
	assert.Equal(t, password, got.Password)
	assert.Equal(t, "$VALUE_RESOLUTION_HOST_OS", got.Home)
}

func TestResolverRetryIntegerUsesOSFallback(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_RETRY_LIMIT", "7")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.Int(ctx, "$VALUE_RESOLUTION_RETRY_LIMIT", value.RetryIntegerField("retryPolicy.limit"))
	require.NoError(t, err)
	assert.Equal(t, 7, got)
}

func TestResolverDynamicParamEvalDoesNotSubstituteOSFallbackValue(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_DYNAMIC_OS", "`printf unsafe`")
	scope := value.NewEnvScope(nil, true)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	got, err := resolver.String(ctx, "$VALUE_RESOLUTION_DYNAMIC_OS", value.DynamicParamEvalField("params"))
	require.NoError(t, err)
	assert.Equal(t, "`printf unsafe`", got)
}

func TestResolverEnvEntryFieldsPreserveCommandSubstitution(t *testing.T) {
	ctx := context.Background()
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	stepValue, err := resolver.String(ctx, "`printf step`", value.StepEnvField("steps[0].env[0]"))
	require.NoError(t, err)
	assert.Equal(t, "`printf step`", stepValue)

	containerValue, err := resolver.String(ctx, "`printf container`", value.ContainerEnvField("container.env.VALUE"))
	require.NoError(t, err)
	assert.Equal(t, "`printf container`", containerValue)
}

func TestResolverDAGEnvAndRuntimeDAGEnvHaveDistinctSubstitutionPolicy(t *testing.T) {
	ctx := context.Background()
	t.Setenv("VALUE_RESOLUTION_DAG_ENV_OS", "from-os")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	dagValue, err := resolver.String(ctx, "`printf dag`", value.DAGEnvField("env.VALUE"))
	require.NoError(t, err)
	assert.Equal(t, "`printf dag`", dagValue)

	dagOSValue, err := resolver.String(ctx, "$VALUE_RESOLUTION_DAG_ENV_OS", value.DAGEnvField("env.VALUE"))
	require.NoError(t, err)
	assert.Equal(t, "from-os", dagOSValue)

	runtimeValue, err := resolver.String(ctx, "`printf runtime`", value.RuntimeDAGEnvField("env.VALUE"))
	require.NoError(t, err)
	assert.Equal(t, "`printf runtime`", runtimeValue)

	runtimeOSValue, err := resolver.String(ctx, "$VALUE_RESOLUTION_DAG_ENV_OS", value.RuntimeDAGEnvField("env.VALUE"))
	require.NoError(t, err)
	assert.Equal(t, "$VALUE_RESOLUTION_DAG_ENV_OS", runtimeOSValue)
}

func TestStepOutputReferencesKeepsNarrowGrammar(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantExpr string
		wantStep string
		wantPath []string
	}{
		{
			name: "legacy braced dotted output path ignored",
			raw:  "${build.output.image.tag}",
		},
		{
			name: "legacy hyphenated step name ignored",
			raw:  "${build-step.output.image}",
		},
		{
			name: "unbraced output reference ignored",
			raw:  "$build.output.image",
		},
		{
			name:     "strict plural outputs reference",
			raw:      "${steps.build.outputs.image}",
			wantExpr: "${steps.build.outputs.image}",
			wantStep: "build",
			wantPath: []string{"image"},
		},
		{
			name:     "strict plural outputs reference with output step id",
			raw:      "${steps.output.outputs.image}",
			wantExpr: "${steps.output.outputs.image}",
			wantStep: "output",
			wantPath: []string{"image"},
		},
		{
			name: "plural outputs reference without steps prefix ignored",
			raw:  "${build.outputs.image}",
		},
		{
			name: "invalid output path segment ignored",
			raw:  "${steps.build.outputs.9bad}",
		},
		{
			name:     "strict reference to a part of an output",
			raw:      "${steps.build.outputs.image.tags[0]}",
			wantExpr: "${steps.build.outputs.image.tags[0]}",
			wantStep: "build",
			wantPath: []string{"image"},
		},
		{
			name: "invalid part ignored",
			raw:  "${steps.build.outputs.image[x]}",
		},
		{
			name: "hyphenated strict step id ignored",
			raw:  "${steps.build-step.outputs.image}",
		},
		{
			name: "escaped strict reference ignored",
			raw:  `\${steps.build.outputs.image}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refs := value.StepOutputReferences(tt.raw)
			if tt.wantExpr == "" {
				require.Empty(t, refs)
				return
			}
			require.Len(t, refs, 1)
			assert.Equal(t, tt.wantExpr, refs[0].Expression)
			assert.Equal(t, tt.wantStep, refs[0].StepName)
			assert.Equal(t, tt.wantPath, refs[0].Path)
		})
	}
}

// A value that may read the process environment, such as a log path, never
// resolves Dagu's own credentials: not by name, not by a path into one, and
// not when shell parsing gives way to the plain fallback.
func TestResolverProcessEnvironmentHidesDaguCredentials(t *testing.T) {
	t.Setenv("DAGU_LICENSE", `{"sub":"licensee"}`)
	t.Setenv("DAGU_HOME", "/srv/dagu")
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	for raw, want := range map[string]string{
		"${DAGU_HOME}/${DAGU_LICENSE}":    "/srv/dagu/${DAGU_LICENSE}",
		"${DAGU_LICENSE.sub}":             "${DAGU_LICENSE.sub}",
		"${DAGU_HOME}/${DAGU_LICENSE} $(": "/srv/dagu/${DAGU_LICENSE} $(",
	} {
		got, err := resolver.String(context.Background(), raw, value.LogPathField("log_dir"))
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
}

// A run's dates resolve by name. Outside a run, a date the DAG declares is
// only unavailable, while an undeclared one is a defect.
func TestResolverDates(t *testing.T) {
	t.Parallel()

	declared := value.Values{"target_day": "", "window_days": ""}
	ctx := context.Background()
	field := value.WorkflowField("steps[0].run")

	run := value.NewResolver(
		value.StaticScope{Dates: declared},
		value.RuntimeScope{Dates: value.Values{"target_day": "2026-11-09", "window_days": `["2026-11-09"]`}},
	)
	got, err := run.String(ctx, "load ${dates.target_day} ${dates.window_days}", field)
	require.NoError(t, err)
	assert.Equal(t, `load 2026-11-09 ["2026-11-09"]`, got)
	ref, err := run.ResolveRef(ctx, "${dates.target_day}", field)
	require.NoError(t, err)
	assert.Equal(t, "2026-11-09", ref)

	for _, tc := range []struct {
		token string
		class value.ValueReferenceNoticeClass
	}{
		{token: "${dates.target_day}", class: value.NoticeClassRuntimeOnly},
		{token: "${dates.missing}", class: value.NoticeClassDefect},
	} {
		var collector value.ValueReferenceNoticeCollector
		inspect := value.NewResolver(value.StaticScope{Dates: declared}, value.RuntimeScope{},
			value.WithValueReferenceNotices(&collector))
		got, err := inspect.String(ctx, tc.token, field)
		require.NoError(t, err)
		assert.Equal(t, tc.token, got)
		notices := collector.Notices()
		require.Len(t, notices, 1, tc.token)
		assert.Equal(t, tc.class, notices[0].Class, tc.token)
	}
}

// A bound run reads its node's fields and labels. Outside one, a node
// reference is kept with a runtime-only notice.
func TestResolverNode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	field := value.WorkflowField("steps[0].run")
	node := &value.BoundNode{
		Name: "web01", Host: "10.0.1.11", Port: "2222", User: "deploy", Description: "Tokyo web",
		Labels: map[string]string{"role": "web", "gpu.type": "a100", "canary": ""},
	}

	bound := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Node: node})
	for ref, want := range map[string]string{
		"${node.name}":                  "web01",
		"${node.host}":                  "10.0.1.11",
		"${node.port}":                  "2222",
		"${node.user}":                  "deploy",
		"${node.description}":           "Tokyo web",
		"${node.labels}":                "canary,gpu.type=a100,role=web",
		"${node.labels.role}":           "web",
		"${node.labels.canary}":         "",
		`${node.labels."gpu.type"}`:     "a100",
		"ssh ${node.user}@${node.host}": "ssh deploy@10.0.1.11",
	} {
		got, err := bound.String(ctx, ref, field)
		require.NoError(t, err, ref)
		assert.Equal(t, want, got, ref)
	}
	assert.EqualError(t, field.CheckNodeReferences("restart ${node.labels.role} ${node.labels.zone}", node), `node "web01" has no label "zone"`)
	assert.NoError(t, field.CheckNodeReferences(`${node.labels."gpu.type"} \${node.labels.zone}`, node))
	// In a bound run every braced node path is the node's, so one the
	// namespace does not define fails instead of reaching the node as text.
	// Shell variables named node, as $node or ${node}, are not node paths.
	assert.EqualError(t, field.CheckNodeReferences("restart ${node.nmae}", node), `${node.nmae} names no node field: name, host, port, user, description, or labels; escape it as \${node.nmae} to keep the text`)
	assert.EqualError(t, field.CheckNodeReferences("${node.labels.gpu.type}", node), `${node.labels.gpu.type} names no node label; quote a key with a dot, as ${node.labels."gpu.type"}`)
	assert.NoError(t, field.CheckNodeReferences("for node in a b; do echo ${node} $node.log; done", node))
	// A backslash in a path field separates the path, so the reference is read.
	assert.EqualError(t, value.StepArtifactOutputField("steps[0].stdout").CheckNodeReferences(`C:\logs\${node.labels.zone}.log`, node), `node "web01" has no label "zone"`)

	var collector value.ValueReferenceNoticeCollector
	unbound := value.NewResolver(value.StaticScope{}, value.RuntimeScope{}, value.WithValueReferenceNotices(&collector))
	got, err := unbound.String(ctx, "drain ${node.name}", field)
	require.NoError(t, err)
	assert.Equal(t, "drain ${node.name}", got)
	notices := collector.Notices()
	require.Len(t, notices, 1)
	assert.Equal(t, value.NoticeClassRuntimeOnly, notices[0].Class)
}

// Outside a bound run, a variable named node keeps the reading it had before
// the node namespace, a JSON path into its value. Inside one, the node wins.
func TestResolverNodeVariable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	field := value.WorkflowField("steps[1].run")
	env := value.NewEnvScope(nil, false).WithEntry("node", `{"name":"n1"}`, value.EnvSourceOutput)

	unbound := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: env})
	got, err := unbound.String(ctx, "${node.name}", field)
	require.NoError(t, err)
	assert.Equal(t, "n1", got)

	bound := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: env, Node: &value.BoundNode{Name: "web01"}})
	got, err = bound.String(ctx, "${node.name}", field)
	require.NoError(t, err)
	assert.Equal(t, "web01", got)
}
