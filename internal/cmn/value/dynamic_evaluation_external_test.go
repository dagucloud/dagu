// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value_test

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDynamicParamEvalSyntax(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(context.Background(), "prefix `printf one` suffix", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "prefix one suffix", got)

	got, err = resolver.String(context.Background(), "prefix $(printf two) suffix", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "prefix two suffix", got)
}

func TestDynamicParamEvalPreservesUnclosedCommandText(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(context.Background(), "`printf one", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "`printf one", got)

	got, err = resolver.String(context.Background(), "$(printf two", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "$(printf two", got)
}

func TestDynamicParamEvalShellSyntaxUsesNextUnescapedClosingParen(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(context.Background(), "$(printf a)b)", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "ab)", got)

	got, err = resolver.String(context.Background(), "$(printf a\\)b)", value.DynamicParamEvalField("params[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "a)b", got)
}

func TestDynamicParamEvalRejectsNestedShellSubstitution(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	_, err := resolver.String(context.Background(), "$(printf $(printf nested))", value.DynamicParamEvalField("params[0].eval"))
	require.Error(t, err)
}

func TestWorkflowFieldsPreserveCommandSubstitutionText(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})

	got, err := resolver.String(context.Background(), "`printf one` and $(printf two)", value.WorkflowField("steps[0].run"))
	require.NoError(t, err)
	assert.Equal(t, "`printf one` and $(printf two)", got)
}

func TestNonDynamicFieldsPreserveCommandSubstitutionText(t *testing.T) {
	t.Parallel()

	fields := []struct {
		name  string
		field value.Field
	}{
		{name: "workflow", field: value.WorkflowField("steps[0].run")},
		{name: "dag env", field: value.DAGEnvField("env.OUTSIDE")},
		{name: "runtime dag env", field: value.RuntimeDAGEnvField("env.OUTSIDE")},
		{name: "dag env completion", field: value.DAGEnvCompletionField("env.OUTSIDE")},
		{name: "step env", field: value.StepEnvField("steps[0].env.OUTSIDE")},
		{name: "container env", field: value.ContainerEnvField("steps[0].container.env.OUTSIDE")},
		{name: "executor config", field: value.ExecutorConfigField("steps[0].with.value")},
		{name: "condition value", field: value.ConditionValueField("steps[0].preconditions[0].condition")},
		{name: "condition runtime value", field: value.ConditionRuntimeValueField("steps[0].preconditions[0].condition")},
		{name: "retry integer", field: value.RetryIntegerField("steps[0].retryPolicy.limit")},
		{name: "repeat integer", field: value.RepeatIntegerField("steps[0].repeatPolicy.repeat")},
		{name: "server base path", field: value.ServerBasePathField("config.serverBasePath")},
		{name: "coordinator artifact base dir", field: value.CoordinatorArtifactBaseDirField("config.coordinator.artifactBaseDir")},
	}

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})
	for _, tc := range fields {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := resolver.String(context.Background(), "`printf one` and $(printf two)", tc.field)
			require.NoError(t, err)
			assert.Equal(t, "`printf one` and $(printf two)", got)
		})
	}
}

func TestConditionRuntimeValueFieldPreservesCommandSubstitution(t *testing.T) {
	t.Parallel()

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})
	got, err := resolver.String(context.Background(), "`printf one` and $(printf two)", value.ConditionRuntimeValueField("steps[0].preconditions[0].condition"))
	require.NoError(t, err)
	assert.Equal(t, "`printf one` and $(printf two)", got)
}

func TestConditionEvalFieldRunsCommandSubstitution(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{})
	got, err := resolver.String(context.Background(), "`printf one` and $(printf two)", value.ConditionEvalField("steps[0].preconditions[0].eval"))
	require.NoError(t, err)
	assert.Equal(t, "one and two", got)
}

func TestDynamicEvalDoesNotExecuteExpandedVariableCommands(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	tmpDir := t.TempDir()
	backtickMarker := filepath.Join(tmpDir, "backtick.marker")
	subshellMarker := filepath.Join(tmpDir, "subshell.marker")
	backtickPayload := fmt.Sprintf("`touch %q`", backtickMarker)
	subshellPayload := fmt.Sprintf("$(touch %q)", subshellMarker)
	dataJSON := fmt.Sprintf(`{"cmd":%q}`, backtickPayload)
	stepOut := subshellPayload

	trickyPayload := `a'b"c\d$GREETING`

	scope := value.NewEnvScope(nil, false).
		WithEntry("WEBHOOK_PAYLOAD", backtickPayload, value.EnvSourceDAGEnv).
		WithEntry("SUBSHELL_PAYLOAD", subshellPayload, value.EnvSourceDAGEnv).
		WithEntry("DATA", dataJSON, value.EnvSourceDAGEnv).
		WithEntry("TRICKY", trickyPayload, value.EnvSourceDAGEnv).
		WithEntry("GREETING", "hello", value.EnvSourceDAGEnv)

	resolver := value.NewResolver(
		value.StaticScope{
			Params: value.Values{"greeting": "hi", "payload": subshellPayload},
		},
		value.RuntimeScope{
			Params: value.Values{"greeting": "hi", "payload": subshellPayload},
			Env:    scope,
			Steps: map[string]value.StepInfo{
				"step1": {Stdout: stepOut},
			},
		},
	)

	cases := []struct {
		name  string
		raw   string
		field value.Field
		want  string
	}{
		{
			name:  "condition eval unbraced backtick payload",
			raw:   "$WEBHOOK_PAYLOAD",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "condition eval braced subshell payload",
			raw:   "${SUBSHELL_PAYLOAD}",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "dynamic param eval unbraced and braced payloads",
			raw:   "$WEBHOOK_PAYLOAD:${WEBHOOK_PAYLOAD}",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  backtickPayload + ":" + backtickPayload,
		},
		{
			name:  "quoted reference payload in eval",
			raw:   `{"body":"${WEBHOOK_PAYLOAD}"}`,
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  fmt.Sprintf(`{"body":%q}`, backtickPayload),
		},
		{
			name:  "json path reference in eval",
			raw:   "${DATA.cmd} $DATA.cmd",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  backtickPayload + " " + backtickPayload,
		},
		{
			name:  "step stdout reference in eval",
			raw:   "${step1.stdout}",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "authored command runs while expanded payload stays data",
			raw:   "`printf ok` $WEBHOOK_PAYLOAD ${params.greeting}",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  "ok " + backtickPayload + " hi",
		},
		{
			name:  "authored command still receives safe variable value",
			raw:   "`printf '%s' $GREETING`",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  "hello",
		},
		{
			name:  "backtick command with double-quoted backtick payload stays data",
			raw:   "`printf '%s' \"$WEBHOOK_PAYLOAD\"`",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "backtick command with double-quoted subshell payload prevents second-order eval",
			raw:   "`printf '%s' \"$SUBSHELL_PAYLOAD\"`",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "subshell command with double-quoted subshell payload stays data",
			raw:   `$(printf '%s' "$SUBSHELL_PAYLOAD")`,
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "subshell command with double-quoted backtick payload stays data",
			raw:   `$(printf '%s' "$WEBHOOK_PAYLOAD")`,
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "backtick command with braced quoted variable stays data",
			raw:   "`printf '%s' \"${WEBHOOK_PAYLOAD}\"`",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "subshell command with braced quoted variable stays data",
			raw:   `$(printf '%s' "${SUBSHELL_PAYLOAD}")`,
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "authored command with unquoted variable payload stays data",
			raw:   "`printf '%s' $WEBHOOK_PAYLOAD`",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "authored command with json path payload stays data",
			raw:   "$(printf '%s' ${DATA.cmd})",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  backtickPayload,
		},
		{
			name:  "authored command with step stdout payload stays data",
			raw:   "`printf '%s' ${step1.stdout}`",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  subshellPayload,
		},
		{
			name:  "authored command with strict param payload stays data",
			raw:   "`printf '%s' \"${params.payload}\"`|$(printf '%s' ${params.payload})",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  subshellPayload + "|" + subshellPayload,
		},
		{
			name:  "authored command keeps single-quoted json body valid",
			raw:   "`printf '%s' '{\"body\":\"${WEBHOOK_PAYLOAD}\"}'`",
			field: value.ConditionEvalField("steps[0].preconditions[0].eval"),
			want:  fmt.Sprintf(`{"body":%q}`, backtickPayload),
		},
		{
			name:  "authored command preserves tricky quotes and literal dollar bytes",
			raw:   "`printf '%s' \"$TRICKY\"`|$(printf '%s' $TRICKY)",
			field: value.DynamicParamEvalField("params[0].eval"),
			want:  trickyPayload + "|" + trickyPayload,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver.String(context.Background(), tc.raw, tc.field)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	assert.NoFileExists(t, backtickMarker)
	assert.NoFileExists(t, subshellMarker)
}

// A value inserted into a here-document body or a comment must not end it
// early, since the lines after it would then run as commands. A quoted
// reference in the body keeps its JSON quoting and stays data.
func TestDynamicEvalHereDocAndCommentValue(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	marker := filepath.Join(t.TempDir(), "heredoc.marker")
	touch := fmt.Sprintf("touch %q", marker)
	multiLine := "{\n  \"body\": \"`printf hi` $(printf hi)\"\n}"
	quoted := fmt.Sprintf(`he said "hi" $(%s) `+"`%s`", touch, touch)
	scope := value.NewEnvScope(nil, false).
		WithEntry("ENDS_BODY", "x\nEOF\n"+touch+"\ncat <<EOF", value.EnvSourceDAGEnv).
		WithEntry("ENDS_TAB_BODY", "x\n\tEOF\n"+touch+"\ncat <<-EOF", value.EnvSourceDAGEnv).
		WithEntry("HEAD", "x\nEO", value.EnvSourceDAGEnv).
		WithEntry("TAIL", "F\n"+touch+"\ncat <<EOF", value.EnvSourceDAGEnv).
		WithEntry("MULTI_LINE", multiLine, value.EnvSourceDAGEnv).
		WithEntry("QUOTED", quoted, value.EnvSourceDAGEnv).
		WithEntry("ENDS_COMMENT", "x\n"+touch+" #", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	cases := []struct {
		name string
		raw  string
		want string // empty when evaluation must fail
	}{
		{name: "unquoted delimiter", raw: "`cat <<EOF\n$ENDS_BODY\nEOF\n`"},
		{name: "quoted delimiter", raw: "`cat <<'EOF'\n$ENDS_BODY\nEOF\n`"},
		{name: "tab-stripped delimiter", raw: "`cat <<-EOF\n$ENDS_TAB_BODY\nEOF\n`"},
		{name: "adjacent values", raw: "`cat <<EOF\n$HEAD$TAIL\nEOF\n`"},
		{name: "multi-line data", raw: "`cat <<EOF\n$MULTI_LINE\nEOF\n`", want: multiLine},
		{name: "quoted multi-line data", raw: "`cat <<'EOF'\n$MULTI_LINE\nEOF\n`", want: multiLine},
		{name: "quoted reference", raw: "`cat <<EOF\n{\"body\": \"${QUOTED}\"}\nEOF\n`", want: fmt.Sprintf(`{"body": %q}`, quoted)},
		{name: "comment", raw: "`echo ok # $ENDS_COMMENT`"},
		{name: "data in a comment", raw: "`echo ok # $QUOTED`", want: "ok"},
		{name: "after a substitution and a hash", raw: "`echo $(echo ok)#\"$QUOTED\"`", want: "ok#" + quoted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver.String(context.Background(), tc.raw, value.ConditionEvalField("preconditions[0].eval"))
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
			assert.NoFileExists(t, marker)
		})
	}
}

// Shells run $(...) inside arithmetic even when it is quoted, so a value that
// bash reads as arithmetic must be a plain number.
func TestDynamicEvalArithmeticValue(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}

	cases := []struct {
		name string
		raw  string
		want string // empty when evaluation must fail
	}{
		{name: "number", raw: "`echo $(( $COUNT + 1 ))`", want: "4"},
		{name: "payload in expansion", raw: "`echo $(( $PAYLOAD + 1 ))`"},
		{name: "payload in command", raw: "`(( $PAYLOAD > 2 )) && echo big`"},
		{name: "number in test", raw: "`[[ $COUNT -gt 2 ]] && echo big || echo small`", want: "big"},
		{name: "padded number in test", raw: "`[[ $PADDED -gt 2 ]] && echo big || echo small`", want: "big"},
		{name: "empty in test", raw: "`[[ $EMPTY -gt 2 ]] && echo big || echo small`", want: "small"},
		{name: "payload in test", raw: "`[[ $PAYLOAD -gt 2 ]] && echo big || echo small`"},
		{name: "quoted payload in test", raw: "`[[ 2 -lt \"$PAYLOAD\" ]] && echo big || echo small`"},
		{name: "payload in text test", raw: "`[[ $PAYLOAD == x || $COUNT -gt 2 ]] && echo yes || echo no`", want: "yes"},
		{name: "payload in bracket expansion", raw: "`echo $[ $PAYLOAD + 1 ]`"},
		{name: "payload in let", raw: "`let \"n = $PAYLOAD + 1\"`"},
		{name: "padded number in let", raw: "`let n=$PADDED+1; echo $n`", want: "4"},
		{name: "payload in loop header", raw: "`for((i = $PAYLOAD; i < 0; i++)); do :; done`"},
		{name: "payload in subscript", raw: "`a=(1 2); echo ${a[${source.stdout}]}`"},
		{name: "payload in assigned subscript", raw: "`a[$PAYLOAD]=1`"},
		{name: "payload in array element subscript", raw: "`a=([$PAYLOAD]=1)`"},
		{name: "payload in substring offset", raw: "`s=abc; echo ${s:${source.stdout}}`"},
		{name: "payload in set test", raw: "`[[ -v $PAYLOAD ]] && echo set || echo unset`"},
		{name: "payload in integer declaration", raw: "`declare -i n=$PAYLOAD`"},
		{name: "empty in integer declaration", raw: "`typeset -i n=$EMPTY; echo $n`", want: "0"},
		{name: "payload next to subscript", raw: "`a=(x y); [[ ${a[1]} == $PAYLOAD ]] && echo same || echo different`", want: "different"},
		{name: "payload in declaration", raw: "`declare n=$PAYLOAD; [[ $n == a* ]] && echo kept`", want: "kept"},
		{name: "text after a bracket in arithmetic", raw: "`v='12[1]'; n=$(( ${v%%[*} + 1 )); echo $n $WORD`", want: "13 web"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "arithmetic.marker")
			payload := fmt.Sprintf("a[$(touch %q)1]", marker)
			scope := value.NewEnvScope(nil, false).
				WithEntry("SHELL", bash, value.EnvSourceOS).
				WithEntry("COUNT", "3", value.EnvSourceDAGEnv).
				WithEntry("PADDED", " 3 ", value.EnvSourceDAGEnv).
				WithEntry("EMPTY", "", value.EnvSourceDAGEnv).
				WithEntry("WORD", "web", value.EnvSourceDAGEnv).
				WithEntry("PAYLOAD", payload, value.EnvSourceDAGEnv)
			// The shell expands a variable inside ${...} itself, so a value
			// gets there from a step output.
			resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{
				Env:   scope,
				Steps: map[string]value.StepInfo{"source": {Stdout: payload}},
			})

			got, err := resolver.String(context.Background(), tc.raw, value.DynamicParamEvalField("params[0].eval"))
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
			assert.NoFileExists(t, marker)
		})
	}
}

// PowerShell reads typographic quotes as quotes and has block comments and
// here-strings, but no $'...', here-documents, or quotes nested in ${...}.
// A value stays data in each of them, and one that would end a here-string
// or comment fails the substitution.
func TestDynamicEvalPowerShellValue(t *testing.T) {
	t.Parallel()
	// A value that must fail stops the substitution before PowerShell starts.
	// Only Windows gives PowerShell enough time to start for the other rows.
	shell, canRun := "pwsh", false
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh", "powershell"} {
			if path, err := exec.LookPath(name); err == nil {
				shell, canRun = path, true
				break
			}
		}
	}

	const data = "it's \"$(1+1)\"\n`t"
	// PowerShell needs the process environment to start.
	scope := value.NewEnvScope(nil, true).
		WithEntry("SHELL", shell, value.EnvSourceOS).
		WithEntry("DATA", data, value.EnvSourceDAGEnv).
		WithEntry("AT_NAME", "@web", value.EnvSourceDAGEnv).
		WithEntry("EMPTY", "", value.EnvSourceDAGEnv).
		WithEntry("ENDS_HERE_STRING", "x\r'@; Write-Output no; @'", value.EnvSourceDAGEnv).
		WithEntry("ENDS_BLOCK_COMMENT", "#> Write-Output no <#", value.EnvSourceDAGEnv).
		WithEntry("ENDS_LINE_COMMENT", "x\rWrite-Output no #", value.EnvSourceDAGEnv)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})

	cases := []struct {
		name string
		raw  string
		want string // empty when evaluation must fail
	}{
		{name: "after a block comment", raw: "`<# it's #> Write-Output $DATA`", want: data},
		{name: "after a block comment in braces", raw: "`if ($true) {<# it's #> Write-Output $DATA}`", want: data},
		{name: "in typographic quotes", raw: "`Write-Output \u2018$DATA\u2019 \u201C$DATA\u201D`", want: data + "\n" + data},
		{name: "in a here-string", raw: "`Write-Output @\"\n$DATA\n\"@`", want: data},
		{name: "after a quote in a here-string", raw: "`Write-Output @\"\n\"$AT_NAME\",1\n\"@`", want: "\"@web\",1"},
		{name: "quoted reference in a here-string", raw: "`Write-Output @\"\n{\"body\": \"${AT_NAME}\"}\n\"@`", want: `{"body": "@web"}`},
		{name: "after a word and an at sign", raw: "`Write-Output user@\"\nit's\" $DATA`", want: "user@\nit's\n" + data},
		{name: "after a path and an at sign", raw: "`Write-Output path/@\"\nit's\" $DATA`", want: "path/@\nit's\n" + data},
		{name: "after a quoted part and an at sign", raw: "`Write-Output a'b'@\"\nit's\" $DATA`", want: "ab@\nit's\n" + data},
		{name: "after an option and an at sign", raw: "`Write-Output --body=@\"\nit's\" $DATA`", want: "--body=@\nit's\n" + data},
		{name: "in a here-string after an assignment", raw: "`$x=@\"\n\"a $DATA\n\"@; Write-Output $x`", want: "\"a " + data},
		{name: "in a literal here-string", raw: "`Write-Output @'\n${env.DATA}\n'@`", want: data},
		{name: "after a dollar and a quote", raw: "`Write-Output $'a\\' | Out-Null; Write-Output $DATA`", want: data},
		{name: "after two less-than signs", raw: "`Write-Output a<<EOF | Out-Null\nWrite-Output \"$DATA\"`", want: data},
		{name: "after a braced variable", raw: "`${it's} = 1; Write-Output $DATA`", want: data},
		{name: "after a braced variable and a hash", raw: "`Write-Output ${none}#'${env.DATA}'`", want: "#" + data},
		{name: "after a substitution and a hash", raw: "`Write-Output x$('y')#\"$DATA\"`", want: "xy#" + data},
		{name: "in a block comment", raw: "`<# $DATA #> Write-Output ok`", want: "ok"},
		{name: "ending a here-string", raw: "`Write-Output @'\n${env.ENDS_HERE_STRING}\n'@`"},
		{name: "empty value ending a here-string", raw: "`Write-Output @\"\n$EMPTY\"@\n\"@`"},
		{name: "ending a block comment", raw: "`<# $ENDS_BLOCK_COMMENT #> Write-Output ok`"},
		{name: "ending a line comment", raw: "`Write-Output ok # $ENDS_LINE_COMMENT`"},
		{name: "ending a comment after a string", raw: "`Write-Output 'ok'# $ENDS_LINE_COMMENT`"},
		{name: "ending a comment after a value", raw: "`Write-Output $AT_NAME#$ENDS_LINE_COMMENT`"},
		{name: "ending a comment after a string and a value", raw: "`Write-Output 'ok'$AT_NAME#$ENDS_LINE_COMMENT`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.want != "" && !canRun {
				t.Skip("runs PowerShell, which needs Windows")
			}
			got, err := resolver.String(context.Background(), tc.raw, value.DynamicParamEvalField("params[0].eval"))
			if tc.want == "" {
				require.ErrorContains(t, err, "would end")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, strings.ReplaceAll(got, "\r\n", "\n"))
		})
	}
}
