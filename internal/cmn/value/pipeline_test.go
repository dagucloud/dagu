// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func commandSubstitutionTestContext() context.Context {
	ctx := context.Background()
	if runtime.GOOS == "windows" {
		scope := NewEnvScope(nil, true).WithEntry("SHELL", "cmd", EnvSourceOS)
		ctx = WithEnvScope(ctx, scope)
	}
	return ctx
}

func TestExpandQuotedRefs_SimpleVariable(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()
	withVariables(map[string]string{"VAR": "hello"})(opts)

	result, err := expandQuotedRefs(ctx, `{"key": "${VAR}"}`, opts)
	require.NoError(t, err)
	assert.Equal(t, `{"key": "hello"}`, result)
}

func TestExpandQuotedRefs_JSONPathRef(t *testing.T) {
	ctx := context.Background()
	vars := map[string]string{"DATA": `{"name":"alice"}`}
	opts := newOptions()
	withVariables(vars)(opts)

	result, err := expandQuotedRefs(ctx, `{"val": "${DATA.name}"}`, opts)
	require.NoError(t, err)
	assert.Equal(t, `{"val": "alice"}`, result)
}

func TestExpandQuotedRefs_NotFound(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()

	result, err := expandQuotedRefs(ctx, `{"val": "${MISSING}"}`, opts)
	require.NoError(t, err)
	assert.Equal(t, `{"val": "${MISSING}"}`, result)
}

func TestExpandQuotedRefs_JSONPathNotFound(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()

	result, err := expandQuotedRefs(ctx, `{"val": "${MISSING.path}"}`, opts)
	require.NoError(t, err)
	assert.Equal(t, `{"val": "${MISSING.path}"}`, result)
}

func TestExpandQuotedRefs_NoMatch(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()

	result, err := expandQuotedRefs(ctx, `no refs here`, opts)
	require.NoError(t, err)
	assert.Equal(t, `no refs here`, result)
}

func TestExpandQuotedRefs_WithStepRef(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()
	withStepMap(map[string]StepInfo{
		"step1": {Stdout: "output_val", ExitCode: "0"},
	})(opts)

	result, err := expandQuotedRefs(ctx, `{"out": "${step1.stdout}"}`, opts)
	require.NoError(t, err)
	assert.Equal(t, `{"out": "output_val"}`, result)
}

func TestExpandQuotedRefs_QuotedValueStyles(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		style quotedRefStyle
		want  string
	}{
		{name: "POSIX", style: quotedRefPOSIX, want: `echo "[{\"CHILD_RESULT\":\"result-1\"}]"`},
		{name: "PowerShell", style: quotedRefPowerShell, want: `echo "[{""CHILD_RESULT"":""result-1""}]"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := newOptions()
			withStepMap(map[string]StepInfo{
				"fan_out": {Outputs: new(`[{"CHILD_RESULT":"result-1"}]`)},
			})(opts)
			withQuotedRefStyle(tt.style)(opts)

			result, err := expandQuotedRefs(ctx, `echo "${fan_out.outputs}"`, opts)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result)
		})
	}
}

func TestShellCommandField_QuotedRefStyleFollowsShell(t *testing.T) {
	ctx := context.Background()
	resolver := NewResolver(StaticScope{}, RuntimeScope{
		Steps: map[string]StepInfo{
			"fan_out": {Outputs: new(`[{"CHILD_RESULT":"result-1"}]`)},
		},
	})

	tests := []struct {
		shell string
		want  string
	}{
		{"pwsh", `echo "[{""CHILD_RESULT"":""result-1""}]"`},
		{"powershell", `echo "[{""CHILD_RESULT"":""result-1""}]"`},
		{"sh", `echo "[{\"CHILD_RESULT\":\"result-1\"}]"`},
		// cmd.exe reads neither the backslash escapes strconv.Quote emits nor
		// the doubled quote PowerShell reads, so it keeps the POSIX rendering
		// until it gets a convention of its own.
		{"cmd", `echo "[{\"CHILD_RESULT\":\"result-1\"}]"`},
	}
	for _, tt := range tests {
		t.Run(tt.shell, func(t *testing.T) {
			field := ShellCommandField("run", CommandContext{
				Target:          CommandTargetLocal,
				Shell:           []string{tt.shell},
				ShellConfigured: true,
			})
			got, err := resolver.String(ctx, `echo "${fan_out.outputs}"`, field)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A POSIX shell owns unqualified ${NAME} in run text even inside double
// quotes, so Dagu must not splice DAG env or secret values into the command;
// the shell reads them from the process environment instead.
func TestShellCommandField_DefersQuotedShellVars(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntries(map[string]string{"FOO": "bar", "DATA_DIR": "~/data"}, EnvSourceDAGEnv).
		WithEntries(map[string]string{"TOKEN": "s3cret"}, EnvSourceSecret)
	ctx := WithEnvScope(context.Background(), scope)
	resolver := NewResolver(StaticScope{}, RuntimeScope{})

	for _, shell := range []string{"sh", "bash"} {
		t.Run(shell, func(t *testing.T) {
			field := ShellCommandField("run", CommandContext{
				Target:          CommandTargetLocal,
				Shell:           []string{shell},
				ShellConfigured: true,
			})
			// The shell does not expand a leading ~ inside double quotes, so
			// even a home-relative value stays with the shell.
			const command = `FOO=local; printf '%s %s %s\n' "${FOO}" "${TOKEN}" "${DATA_DIR}"`
			got, err := resolver.String(ctx, command, field)
			require.NoError(t, err)
			assert.Equal(t, command, got)
		})
	}
}

// Inside a shell single-quoted span the shell never expands "${NAME}", so
// Dagu resolves it and re-quotes the value, which keeps a JSON body valid. An
// apostrophe in the value is rendered as '\” so it cannot end the span.
func TestShellCommandField_ResolvesQuotedRefsInSingleQuotes(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntries(map[string]string{"NAME": `a"b`, "NOTE": "it's; rm -rf ~", "FOO": "bar"}, EnvSourceDAGEnv).
		WithEntries(map[string]string{"TOKEN": "s3cret"}, EnvSourceSecret)
	ctx := WithEnvScope(context.Background(), scope)
	resolver := NewResolver(StaticScope{}, RuntimeScope{})
	field := ShellCommandField("run", CommandContext{
		Target:          CommandTargetLocal,
		Shell:           []string{"sh"},
		ShellConfigured: true,
	})

	tests := []struct {
		name    string
		command string
		want    string
	}{
		{
			name:    "JSON body",
			command: `curl -d '{"name":"${NAME}"}' "${NAME}"`,
			want:    `curl -d '{"name":"a\"b"}' "${NAME}"`,
		},
		{
			name:    "apostrophe in the value",
			command: `curl -d '{"note":"${NOTE}"}'`,
			want:    `curl -d '{"note":"it'\''s; rm -rf ~"}'`,
		},
		{
			name:    "span right after an expansion",
			command: `curl -d ${PREFIX}'{"name":"${NAME}"}'`,
			want:    `curl -d ${PREFIX}'{"name":"a\"b"}'`,
		},
		{
			// The apostrophes sit inside double quotes, so they open no
			// single-quoted span and the secret stays with the shell.
			name:    "apostrophes inside double quotes",
			command: `echo "it's " "${TOKEN}" "don't"`,
			want:    `echo "it's " "${TOKEN}" "don't"`,
		},
		{
			// Quotes inside a command substitution start a new context and
			// leave the outer double-quoted span open.
			name:    "quotes inside a command substitution",
			command: `echo "$(printf '"')" "${TOKEN}"`,
			want:    `echo "$(printf '"')" "${TOKEN}"`,
		},
		{
			name:    "quotes inside backquotes",
			command: "echo \"`printf '\"'`\" \"${TOKEN}\"",
			want:    "echo \"`printf '\"'`\" \"${TOKEN}\"",
		},
		{
			// Quotes inside a parameter expansion's word belong to it, not to
			// the outer double-quoted span.
			name:    "quotes inside a parameter expansion",
			command: `echo "${X:-"it's"}" "${TOKEN}" "${FOO}"`,
			want:    `echo "${X:-"it's"}" "${TOKEN}" "${FOO}"`,
		},
		{
			// A ) inside ${...} does not end the command substitution.
			name:    "parenthesis inside a parameter expansion",
			command: `echo "$(echo "${X:-)}")" "${FOO}"`,
			want:    `echo "$(echo "${X:-)}")" "${FOO}"`,
		},
		{
			name:    "apostrophe in a comment",
			command: "# don't\necho \"${FOO}\"",
			want:    "# don't\necho \"${FOO}\"",
		},
		{
			name:    "hash inside a word is not a comment",
			command: `echo a#'{"name":"${NAME}"}'`,
			want:    `echo a#'{"name":"a\"b"}'`,
		},
		{
			// A here-document body is a template: its quotes are literal, and
			// a quoted reference in it is filled in JSON-safe. The shell drops
			// one backslash of each pair.
			name:    "here-document body",
			command: "cat <<EOF\n{\"name\":\"${NAME}\", \"note\": \"it's\"}\nEOF\necho \"${FOO}\"",
			want:    "cat <<EOF\n{\"name\":\"a\\\\\"b\", \"note\": \"it's\"}\nEOF\necho \"${FOO}\"",
		},
		{
			name:    "quoted here-document delimiter",
			command: "cat <<-'END'\n\t{\"name\":\"${NAME}\"}\n\tEND\necho \"${FOO}\"",
			want:    "cat <<-'END'\n\t{\"name\":\"a\\\"b\"}\n\tEND\necho \"${FOO}\"",
		},
		{
			// A secret is never written into the command text, even where
			// the shell would not expand it.
			name:    "secret in a single-quoted body",
			command: `curl -d '{"token":"${TOKEN}"}'`,
			want:    `curl -d '{"token":"${TOKEN}"}'`,
		},
		{
			// An even run of backslashes leaves the apostrophe unescaped, so
			// it opens a single-quoted span.
			name:    "apostrophe after escaped backslashes",
			command: `echo \\'{"name":"${NAME}"}'`,
			want:    `echo \\'{"name":"a\"b"}'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.String(ctx, tt.command, field)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A value that Dagu writes into a template slot, such as a JSON body in single
// quotes or a here-document, is data: neither the shell nor a later phase
// expands anything in it, and the body stays valid JSON.
func TestShellCommandField_TemplateSlotValueIsData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs POSIX shell commands")
	}
	field := ShellCommandField("run", CommandContext{
		Target:          CommandTargetLocal,
		Shell:           []string{"sh"},
		ShellConfigured: true,
	})

	tests := []struct {
		name    string
		command string
	}{
		{"here-document", "cat <<EOF\n{\"note\":\"${NOTE}\"}\nEOF"},
		{"tab-stripped here-document", "cat <<-EOF\n\t{\"note\":\"${NOTE}\"}\n\tEOF"},
		{"literal here-document", "cat <<'EOF'\n{\"note\":\"${NOTE}\"}\nEOF"},
		{"JSON field in a here-document", "cat <<EOF\n{\"note\":\"${DATA.text}\"}\nEOF"},
		{"single quotes", `printf '%s' '{"note":"${NOTE}"}'`},
		{"single quotes after an expansion", `printf '%s' ${EMPTY}'{"note":"${NOTE}"}'`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			touch := "touch " + marker
			value := "it's a\"b\\c $(" + touch + ") `" + touch + "` $1 ${FOO} $FOO"
			data, err := json.Marshal(map[string]string{"text": value})
			require.NoError(t, err)
			scope := NewEnvScope(nil, false).
				WithEntries(map[string]string{
					"NOTE": value,
					"DATA": string(data),
					// The first positional parameter, which $1 in a value names.
					"1": "x'; " + touch + "; echo '$(" + touch + ")",
				}, EnvSourceParam)
			ctx := WithEnvScope(context.Background(), scope)
			resolver := NewResolver(StaticScope{}, RuntimeScope{})

			command, err := resolver.String(ctx, tt.command, field)
			require.NoError(t, err)
			out, err := exec.Command("sh", "-c", command).Output()
			require.NoError(t, err, command)
			assert.NoFileExists(t, marker, command)
			var body map[string]string
			require.NoError(t, json.Unmarshal(out, &body), string(out))
			assert.Equal(t, value, body["note"])
		})
	}
}

// A PowerShell double-quoted span interprets the backtick and $, and ends at
// a raw newline, so a resolved value carrying any of them must be escaped
// rather than spliced in.
func TestExpandQuotedRefs_PowerShellEscapesInterpretedCharacters(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "Quote", value: `a"b`, want: `echo "a""b"`},
		{name: "Backtick", value: "a`b", want: "echo \"a``b\""},
		{name: "Newline", value: "a\nb", want: "echo \"a`nb\""},
		{name: "CarriageReturn", value: "a\rb", want: "echo \"a`rb\""},
		{name: "Tab", value: "a\tb", want: "echo \"a`tb\""},
		{name: "WindowsPath", value: `C:\logs\run`, want: `echo "C:\logs\run"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := newOptions()
			withStepMap(map[string]StepInfo{"step1": {Output: new(tt.value)}})(opts)
			withQuotedRefStyle(quotedRefPowerShell)(opts)

			result, err := expandQuotedRefs(ctx, `echo "${step1.output}"`, opts)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result)
		})
	}
}

// The whole local resolver, not just the quoted-refs phase, has to leave a
// PowerShell command runnable. The variables phase runs after quoting and
// expands $VAR for every shell commandDefersShellVars does not name, so a
// resolved value carrying a dollar must come out of quoting unescaped: a
// backtick placed in front of it would survive the expansion and escape the
// first character of the expanded value.
func TestResolver_PowerShellCommandQuotesResolvedValues(t *testing.T) {
	scope := NewEnvScope(nil, false).WithEntries(
		map[string]string{"HOME": "/defined/home"}, EnvSourceStepEnv)
	ctx := WithEnvScope(context.Background(), scope)

	tests := []struct {
		name     string
		value    string
		wantPwsh string
		wantSh   string
	}{
		{
			name:     "Quote",
			value:    `{"k":"v"}`,
			wantPwsh: `echo "{""k"":""v""}"`,
			wantSh:   `echo "{\"k\":\"v\"}"`,
		},
		{
			name:     "Backtick",
			value:    "a`b",
			wantPwsh: "echo \"a``b\"",
			wantSh:   "echo \"a`b\"",
		},
		{
			name:     "WindowsPath",
			value:    `C:\logs\run`,
			wantPwsh: `echo "C:\logs\run"`,
			wantSh:   `echo "C:\\logs\\run"`,
		},
		{
			name:     "Dollar",
			value:    `a$HOME b`,
			wantPwsh: `echo "a/defined/home b"`,
			wantSh:   `echo "a$HOME b"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := NewResolver(StaticScope{}, RuntimeScope{
				Steps: map[string]StepInfo{"step1": {Output: new(tt.value)}},
			})
			for shell, want := range map[string]string{"pwsh": tt.wantPwsh, "sh": tt.wantSh} {
				field := ShellCommandField("run", CommandContext{
					Target:          CommandTargetLocal,
					Shell:           []string{shell},
					ShellConfigured: true,
				})
				got, err := resolver.String(ctx, `echo "${step1.output}"`, field)
				require.NoError(t, err)
				assert.Equal(t, want, got, "shell %s", shell)
			}
		})
	}
}

func TestShellExpandPhase_FallbackOnError(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()
	opts.ExpandOS = true
	t.Setenv("TESTVAR", "value123")

	result, err := shellExpandPhase(ctx, "$(echo hello) $TESTVAR", opts)
	require.NoError(t, err)
	assert.Contains(t, result, "value123")
}

func TestShellExpandPhase_NonCommandError(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()
	opts.ExpandOS = true

	result, err := shellExpandPhase(ctx, "${UNSET_XYZ_99:?required}", opts)
	require.NoError(t, err)
	assert.Contains(t, result, "UNSET_XYZ_99")
}

func TestShellExpandPhase_ShellDisabledWithExpandOS(t *testing.T) {
	t.Setenv("SHELL_TEST_VAR", "os_val")
	ctx := context.Background()
	opts := newOptions()
	opts.ExpandShell = false
	opts.ExpandOS = true

	result, err := shellExpandPhase(ctx, "$SHELL_TEST_VAR", opts)
	require.NoError(t, err)
	assert.Equal(t, "os_val", result)
}

func TestShellExpandPhase_ErrorFallbackWithoutExpandOS(t *testing.T) {
	ctx := context.Background()
	opts := newOptions()
	opts.Variables = []map[string]string{{"VAR": ""}}

	// :? treats empty as unset, triggering an error that falls back to expandEnvScopeOnly
	result, err := shellExpandPhase(ctx, "${VAR:?required}", opts)
	require.NoError(t, err)
	assert.Equal(t, "${VAR:?required}", result)
}

func TestPipeline_DisabledPhases(t *testing.T) {
	ctx := context.Background()
	t.Setenv("PVAR", "pval")

	result, err := evalString(ctx, "`echo nope` $PVAR",
		withoutSubstitute(),
		withoutExpandEnv(),
		withVariables(map[string]string{"X": "y"}),
	)
	require.NoError(t, err)
	assert.Contains(t, result, "`echo nope`")
	assert.Contains(t, result, "$PVAR")
}

func TestString_ShellExpandFallback(t *testing.T) {
	t.Setenv("FBVAR", "fbval")
	ctx := context.Background()

	result, err := evalString(ctx, "$(echo x) $FBVAR", withOSExpansion())
	require.NoError(t, err)
	assert.Contains(t, result, "fbval")
}

func TestString_WithoutDollarEscapeKeepsEscapedShellVariable(t *testing.T) {
	t.Setenv("HOME", "/home/local")
	ctx := context.Background()

	result, err := evalString(ctx, `echo "\$HOME"`, withoutDollarEscape(), withOSExpansion())
	require.NoError(t, err)
	assert.Equal(t, `echo "\$HOME"`, result)
}

func TestString_PreservesEnvironmentReferencesInsideSingleQuotedSpan(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctx = WithEnvScope(ctx, NewEnvScope(nil, false).WithEntry("HOME", "/home/scoped", EnvSourceDAGEnv))

	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "SimpleVariable",
			input: "'prefix $HOME suffix'",
		},
		{
			name:  "BracedVariable",
			input: "'prefix ${HOME} suffix'",
		},
		{
			name:  "ShellExpression",
			input: "'prefix ${HOME:-fallback} suffix'",
		},
		{
			name:  "AdjacentQuotedSegment",
			input: "prefix'$HOME'suffix",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := evalString(ctx, tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.input, got)
		})
	}
}

func TestString(t *testing.T) {
	t.Setenv("TEST_ENV", "test_value")
	t.Setenv("TEST_JSON", `{"key": "value"}`)

	tests := []struct {
		name    string
		input   string
		opts    []option
		want    string
		wantErr bool
	}{
		{
			name:  "EmptyString",
			input: "",
			want:  "",
		},
		{
			name:  "EnvVarExpansion",
			input: "$TEST_ENV",
			opts:  []option{withOSExpansion()},
			want:  "test_value",
		},
		{
			name:  "CommandSubstitution",
			input: "`echo hello`",
			want:  "hello",
		},
		{
			name:  "CombinedEnvAndCommand",
			input: "$TEST_ENV and `echo world`",
			opts:  []option{withOSExpansion()},
			want:  "test_value and world",
		},
		{
			name:  "withVariables",
			input: "${FOO} and ${BAR}",
			opts:  []option{withVariables(map[string]string{"FOO": "foo", "BAR": "bar"})},
			want:  "foo and bar",
		},
		{
			name:  "WithoutEnvExpansion",
			input: "$TEST_ENV",
			opts:  []option{withoutExpandEnv()},
			want:  "$TEST_ENV",
		},
		{
			name:  "WithoutSubstitution",
			input: "`echo hello`",
			opts:  []option{withoutSubstitute()},
			want:  "`echo hello`",
		},
		{
			name:  "ShellSubstringExpansion",
			input: "prefix ${UID:0:5} suffix",
			opts:  []option{withVariables(map[string]string{"UID": "HBL01_22OCT2025_0536"})},
			want:  "prefix HBL01 suffix",
		},
		{
			name:  "onlyReplaceVars",
			input: "$TEST_ENV and `echo hello` and ${FOO}",
			opts:  []option{onlyReplaceVars(), withVariables(map[string]string{"FOO": "foo"})},
			want:  "$TEST_ENV and `echo hello` and foo",
		},
		{
			name:    "InvalidCommandSubstitution",
			input:   "`invalid_command_that_does_not_exist`",
			wantErr: true,
		},
		{
			name:  "JSONReference",
			input: "${TEST_JSON.key}",
			opts:  []option{withVariables(map[string]string{"TEST_JSON": `{"key": "value"}`})},
			want:  "value",
		},
		{
			name:  "MultipleVariableSets",
			input: "${FOO} ${BAR}",
			opts: []option{
				withVariables(map[string]string{"FOO": "first"}),
				withVariables(map[string]string{"BAR": "second"}),
			},
			want: "first second",
		},
		{
			name:  "QuotedJSONVariableEscaping",
			input: `params: aJson="${ITEM}"`,
			opts:  []option{withVariables(map[string]string{"ITEM": `{"file": "file1.txt", "config": "prod"}`})},
			want:  `params: aJson=` + strconv.Quote(`{"file": "file1.txt", "config": "prod"}`),
		},
		{
			name:  "QuotedFilePathWithSpaces",
			input: `path: "FILE=\"${ITEM}\""`,
			opts:  []option{withVariables(map[string]string{"ITEM": "/path/to/my file.txt"})},
			want:  `path: "FILE=\"/path/to/my file.txt\""`,
		},
		{
			name:  "QuotedStringWithInternalQuotes",
			input: `value: "VAR=\"${ITEM}\""`,
			opts:  []option{withVariables(map[string]string{"ITEM": `say "hello"`})},
			want:  `value: "VAR=\"say "hello"\""`,
		},
		{
			name:  "MixedQuotedAndUnquotedVariables",
			input: `unquoted ${ITEM} and quoted "value=\"${ITEM}\""`,
			opts:  []option{withVariables(map[string]string{"ITEM": `{"test": "value"}`})},
			want:  `unquoted {"test": "value"} and quoted "value=\"{"test": "value"}\""`,
		},
		{
			name:  "QuotedEmptyString",
			input: `empty: "VAL=\"${EMPTY}\""`,
			opts:  []option{withVariables(map[string]string{"EMPTY": ""})},
			want:  `empty: "VAL=\"\""`,
		},
		{
			name:  "QuotedJSONPathReference",
			input: `config: "file=\"${CONFIG.file}\""`,
			opts:  []option{withVariables(map[string]string{"CONFIG": `{"file": "/path/to/config.json", "env": "prod"}`})},
			want:  `config: "file=\"/path/to/config.json\""`,
		},
		{
			name:  "QuotedJSONPathWithSpaces",
			input: `path: "value=\"${DATA.path}\""`,
			opts:  []option{withVariables(map[string]string{"DATA": `{"path": "/my dir/file name.txt"}`})},
			want:  `path: "value=\"/my dir/file name.txt\""`,
		},
		{
			name:  "QuotedNestedJSONPath",
			input: `nested: "result=\"${OBJ.nested.deep}\""`,
			opts:  []option{withVariables(map[string]string{"OBJ": `{"nested": {"deep": "found it"}}`})},
			want:  `nested: "result=\"found it\""`,
		},
		{
			name:  "QuotedJSONPathWithQuotesInValue",
			input: `msg: "text=\"${MSG.content}\""`,
			opts:  []option{withVariables(map[string]string{"MSG": `{"content": "He said \"hello\""}`})},
			want:  `msg: "text=\"He said "hello"\""`,
		},
		{
			name:  "MixedQuotedJSONPathAndSimpleVariable",
			input: `params: "${SIMPLE}" and config="file=\"${CONFIG.file}\""`,
			opts: []option{withVariables(map[string]string{
				"SIMPLE": "value",
				"CONFIG": `{"file": "app.conf"}`,
			})},
			want: `params: "value" and config="file=\"app.conf\""`,
		},
		{
			name:  "QuotedNonExistentJSONPath",
			input: `missing: "val=\"${CONFIG.missing}\""`,
			opts:  []option{withVariables(map[string]string{"CONFIG": `{"file": "app.conf"}`})},
			want:  `missing: "val=\"<nil>\""`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := commandSubstitutionTestContext()
			got, err := evalString(ctx, tt.input, tt.opts...)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestIntString(t *testing.T) {
	t.Setenv("TEST_INT", "42")

	tests := []struct {
		name    string
		input   string
		opts    []option
		want    int
		wantErr bool
	}{
		{
			name:  "SimpleInteger",
			input: "123",
			want:  123,
		},
		{
			name:  "EnvVarInteger",
			input: "$TEST_INT",
			opts:  []option{withOSExpansion()},
			want:  42,
		},
		{
			name:  "CommandSubstitutionInteger",
			input: "`echo 100`",
			want:  100,
		},
		{
			name:  "withVariables",
			input: "${NUM}",
			opts:  []option{withVariables(map[string]string{"NUM": "999"})},
			want:  999,
		},
		{
			name:    "InvalidInteger",
			input:   "not_a_number",
			wantErr: true,
		},
		{
			name:    "InvalidCommand",
			input:   "`invalid_command`",
			wantErr: true,
		},
		{
			name:  "WithoutSubstitute_SkipsCommandSubstitution",
			input: "123",
			opts:  []option{withoutSubstitute()},
			want:  123,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := commandSubstitutionTestContext()
			got, err := intString(ctx, tt.input, tt.opts...)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestString_WithStepMap(t *testing.T) {
	tests := []struct {
		name  string
		input string
		opts  []option
		want  string
	}{
		{
			name:  "StepReferenceWithNoVariables",
			input: "Output: ${step1.stdout}",
			opts: []option{
				withStepMap(map[string]StepInfo{
					"step1": {Stdout: "/tmp/output.txt"},
				}),
			},
			want: "Output: /tmp/output.txt",
		},
		{
			name:  "StepReferenceWithVariables",
			input: "Var: ${VAR}, Step: ${step1.exit_code}",
			opts: []option{
				withVariables(map[string]string{"VAR": "value"}),
				withStepMap(map[string]StepInfo{
					"step1": {ExitCode: "0"},
				}),
			},
			want: "Var: value, Step: 0",
		},
		{
			name:  "StepStdoutSlice",
			input: "Slice: ${step1.stdout:0:3}",
			opts: []option{
				withStepMap(map[string]StepInfo{
					"step1": {Stdout: "HBL01_22OCT2025_0536"},
				}),
			},
			want: "Slice: HBL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			got, err := evalString(ctx, tt.input, tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestIntString_WithStepMap(t *testing.T) {
	tests := []struct {
		name  string
		input string
		opts  []option
		want  int
	}{
		{
			name:  "StepExitCodeAsInteger",
			input: "${step1.exit_code}",
			opts: []option{
				withStepMap(map[string]StepInfo{
					"step1": {ExitCode: "42"},
				}),
			},
			want: 42,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			got, err := intString(ctx, tt.input, tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestStringWithSteps(t *testing.T) {
	ctx := context.Background()

	stepMap := map[string]StepInfo{
		"download": {
			Stdout:   "/var/log/download.stdout",
			Stderr:   "/var/log/download.stderr",
			ExitCode: "0",
		},
		"process": {
			Stdout:   "/var/log/process.stdout",
			Stderr:   "/var/log/process.stderr",
			ExitCode: "1",
		},
	}

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "StdoutReference",
			input: "cat ${download.stdout}",
			want:  "cat /var/log/download.stdout",
		},
		{
			name:  "StderrReference",
			input: "tail -20 ${process.stderr}",
			want:  "tail -20 /var/log/process.stderr",
		},
		{
			name:  "ExitCodeReference",
			input: "if [ ${process.exit_code} -ne 0 ]; then echo failed; fi",
			want:  "if [ 1 -ne 0 ]; then echo failed; fi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := evalString(ctx, tt.input, withStepMap(stepMap))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// --- OS expansion behavior ---

func TestString_OSExpansion(t *testing.T) {
	tests := []struct {
		name  string
		env   map[string]string
		input string
		opts  []option
		want  string
	}{
		{
			name:  "DefaultNoOSExpansion",
			env:   map[string]string{"HOME": "/home/testuser"},
			input: "${HOME}",
			want:  "${HOME}",
		},
		{
			name:  "withOSExpansion",
			env:   map[string]string{"TEST_OS_VAR": "resolved_value"},
			input: "${TEST_OS_VAR}",
			opts:  []option{withOSExpansion()},
			want:  "resolved_value",
		},
		{
			name:  "ExplicitVarsWorkWithoutOS",
			input: "${MY_VAR}",
			opts:  []option{withVariables(map[string]string{"MY_VAR": "hello"})},
			want:  "hello",
		},
		{
			name:  "OSEnvUsedWithOSExpansion",
			env:   map[string]string{"REAL_OS_VAR": "real_os_value"},
			input: "${REAL_OS_VAR}",
			opts:  []option{withOSExpansion()},
			want:  "real_os_value",
		},
		{
			name:  "POSIXDefaultPreserved",
			input: "${UNDEFINED:-default}",
			opts:  []option{withOSExpansion()},
			want:  "${UNDEFINED:-default}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			result, err := evalString(context.Background(), tt.input, tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result)
		})
	}
}

func TestString_ScopeNonOSEntriesWorkWithoutOSExpansion(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntry("SCOPE_VAR", "scope_value", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "${SCOPE_VAR}")
	require.NoError(t, err)
	assert.Equal(t, "scope_value", result)
}

func TestString_ScopeOSEntriesSkippedWithoutOSExpansion(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntry("OS_VAR", "os_value", EnvSourceOS)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "${OS_VAR}")
	require.NoError(t, err)
	assert.Equal(t, "${OS_VAR}", result)
}

// --- POSIX syntax preservation (no options, no OS env) ---

func TestString_POSIXSyntaxPreserved(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"Default", "${UNDEFINED:-default}"},
		{"Assign", "${VAR:=value}"},
		{"Alternate", "${VAR:+alt}"},
		{"Substring", "${VAR:0:5}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := evalString(context.Background(), tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.input, result)
		})
	}
}

// --- POSIX expansion with user-defined variables ---

func TestString_POSIXWithUserVariables(t *testing.T) {
	tests := []struct {
		name  string
		input string
		vars  map[string]string
		want  string
	}{
		{
			name:  "SubstringWithUserVar",
			input: "prefix ${UID:0:5} suffix",
			vars:  map[string]string{"UID": "HBL01_22OCT2025_0536"},
			want:  "prefix HBL01 suffix",
		},
		{
			name:  "DefaultWithDefinedVar",
			input: "${VAR:-fallback}",
			vars:  map[string]string{"VAR": "actual"},
			want:  "actual",
		},
		{
			name:  "DefaultWithUndefinedVarPreserved",
			input: "${MISSING:-fallback}",
			want:  "${MISSING:-fallback}",
		},
		{
			name:  "MixedDefinedAndUndefined",
			input: "${UID:0:3} ${MISSING:-kept}",
			vars:  map[string]string{"UID": "ABCDEF"},
			want:  "ABC ${MISSING:-kept}",
		},
		{
			name:  "LengthOperator",
			input: "${#VAR}",
			vars:  map[string]string{"VAR": "HelloWorld"},
			want:  "10",
		},
		{
			name:  "EmptyVarWithDefault",
			input: "${VAR:-fallback}",
			vars:  map[string]string{"VAR": ""},
			want:  "fallback",
		},
		{
			name:  "MixedWithKnownVars",
			input: "${KNOWN} ${UNDEFINED:-default}",
			vars:  map[string]string{"KNOWN": "value"},
			want:  "value ${UNDEFINED:-default}",
		},
		{
			name:  "BracedNumericBeforeIdentifier",
			input: "${1}a",
			vars:  map[string]string{"1": "arg"},
			want:  "arga",
		},
		{
			name:  "UnbracedNumericBeforeIdentifierPreserved",
			input: "$1a",
			vars:  map[string]string{"1": "arg"},
			want:  "$1a",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts []option
			if tt.vars != nil {
				opts = append(opts, withVariables(tt.vars))
			}
			result, err := evalString(context.Background(), tt.input, opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, result)
		})
	}
}

func TestString_POSIXWithScope(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntry("SCOPE_VAR", "HelloWorld", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "${SCOPE_VAR:0:5}")
	require.NoError(t, err)
	assert.Equal(t, "Hello", result)
}

func TestStringFields_DefaultNoOSExpansion(t *testing.T) {
	t.Setenv("SF_VAR", "should_not_appear")

	type S struct {
		Field string
	}
	ctx := context.Background()
	result, err := stringFields(ctx, S{Field: "${SF_VAR}"})
	require.NoError(t, err)
	assert.Equal(t, "${SF_VAR}", result.Field)
}

func TestObject_NoOSExpansion(t *testing.T) {
	t.Setenv("OBJ_VAR", "obj_value")

	type S struct {
		Field string
	}
	ctx := context.Background()
	result, err := object(ctx, S{Field: "$OBJ_VAR"}, map[string]string{})
	require.NoError(t, err)
	assert.Equal(t, "$OBJ_VAR", result.Field, "OS vars should be preserved, not expanded")
}

func TestObject_ExplicitVarsStillWork(t *testing.T) {
	type S struct {
		Field string
	}
	ctx := context.Background()
	result, err := object(ctx, S{Field: "$MY_VAR"}, map[string]string{"MY_VAR": "hello"})
	require.NoError(t, err)
	assert.Equal(t, "hello", result.Field, "Explicit vars map should still expand")
}

func TestObject_ScopeVarsStillWork(t *testing.T) {
	type S struct {
		Field string
	}
	scope := NewEnvScope(nil, false).
		WithEntry("SCOPE_VAR", "scope_value", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := object(ctx, S{Field: "${SCOPE_VAR}"}, map[string]string{})
	require.NoError(t, err)
	assert.Equal(t, "scope_value", result.Field, "Non-OS scope entries should still expand")
}

func TestObject_OSScopeEntriesSkipped(t *testing.T) {
	type S struct {
		Field string
	}
	scope := NewEnvScope(nil, false).
		WithEntry("OS_VAR", "os_value", EnvSourceOS)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := object(ctx, S{Field: "${OS_VAR}"}, map[string]string{})
	require.NoError(t, err)
	assert.Equal(t, "${OS_VAR}", result.Field, "OS-sourced scope entries should be skipped")
}

// --- Integration-style tests: executor config evaluation ---

// TestObject_SSHExecutorNoOSExpansion simulates evaluating an SSH executor config.
// OS variables like $HOME must be preserved for the remote shell,
// while DAG-defined variables must be expanded.
func TestObject_SSHExecutorNoOSExpansion(t *testing.T) {
	t.Setenv("HOME", "/home/localuser")

	type SSHConfig struct {
		Host    string
		Command string
	}

	// REMOTE_HOST is provided as a DAG-scoped variable via the vars map.
	// $HOME is an OS variable that should NOT be expanded.
	vars := map[string]string{"REMOTE_HOST": "remotehost.example.com"}
	cfg := SSHConfig{
		Host:    "${REMOTE_HOST}",
		Command: "tar czf $HOME/backup.tar.gz /data",
	}

	result, err := object(context.Background(), cfg, vars)
	require.NoError(t, err)
	assert.Equal(t, "remotehost.example.com", result.Host, "DAG var should be expanded")
	assert.Equal(t, "tar czf $HOME/backup.tar.gz /data", result.Command, "$HOME should be preserved for remote shell")
}

// TestObject_DockerExecutorNoOSExpansion simulates evaluating a Docker executor config.
// OS variables like $HOME in container env should be preserved as literal text,
// while DAG-defined variables like REGISTRY should be expanded.
func TestObject_DockerExecutorNoOSExpansion(t *testing.T) {
	t.Setenv("HOME", "/home/localuser")

	type DockerConfig struct {
		Image string
		Env   []string
	}

	vars := map[string]string{"REGISTRY": "myregistry.com"}
	cfg := DockerConfig{
		Image: "${REGISTRY}/app",
		Env:   []string{"WORKDIR=$HOME/app", "TAG=${REGISTRY}/latest"},
	}

	result, err := object(context.Background(), cfg, vars)
	require.NoError(t, err)
	assert.Equal(t, "myregistry.com/app", result.Image, "DAG var should be expanded in image")
	assert.Equal(t, "WORKDIR=$HOME/app", result.Env[0], "$HOME should be preserved for container env")
	assert.Equal(t, "TAG=myregistry.com/latest", result.Env[1], "DAG var should be expanded in env")
}

// TestObject_ExplicitOSImportStillWorks verifies that when an OS variable like HOME
// is explicitly imported into the DAG env scope, it gets expanded even through object().
func TestObject_ExplicitOSImportStillWorks(t *testing.T) {
	t.Setenv("HOME", "/home/testuser")

	type SSHConfig struct {
		Command string
	}

	// Simulate a DAG that explicitly imports HOME via env: block.
	// At DAG load time, HOME="${HOME}" would have been expanded with withOSExpansion(),
	// resulting in the vars map containing the resolved value.
	vars := map[string]string{"HOME": "/home/testuser"}
	cfg := SSHConfig{
		Command: "echo ${HOME}",
	}

	result, err := object(context.Background(), cfg, vars)
	require.NoError(t, err)
	assert.Equal(t, "echo /home/testuser", result.Command, "Explicitly imported OS var should be expanded")
}

func TestString_CommandLikeStringWithSingleQuoteAfterVar(t *testing.T) {
	t.Parallel()

	scope := NewEnvScope(nil, false).WithEntry("MY_VALUE", "hello", EnvSourceDAGEnv)

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "BracedVar",
			input: `nu -c "print $'got: ${MY_VALUE}'"`,
			want:  `nu -c "print $'got: hello'"`,
		},
		{
			name:  "SimpleVar",
			input: `nu -c "print $'got: $MY_VALUE'"`,
			want:  `nu -c "print $'got: hello'"`,
		},
		{
			name:  "MultipleVars",
			input: `nu -c "print $'bucket: ${BUCKET_PREFIX}${PROJECT_BUCKET}'"`,
			want:  `nu -c "print $'bucket: gs://my-bucket'"`,
		},
		{
			name:  "MissingVarPreserved",
			input: `nu -c "print $'got: ${MISSING}'"`,
			want:  `nu -c "print $'got: ${MISSING}'"`,
		},
	}

	scope = scope.
		WithEntry("BUCKET_PREFIX", "gs://", EnvSourceDAGEnv).
		WithEntry("PROJECT_BUCKET", "my-bucket", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := evalString(ctx, tt.input, withoutExpandEnv(), withoutDollarEscape())
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// --- DeferShellVars integration tests (full pipeline via String) ---

func TestString_OnlyReplaceVars_DefersScopeVars(t *testing.T) {
	// Scope vars (params, env) should be deferred to the shell.
	scope := NewEnvScope(nil, false).
		WithEntry("TOPIC", "my-topic", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "echo $TOPIC", onlyReplaceVars())
	require.NoError(t, err)
	assert.Equal(t, "echo $TOPIC", result, "scope var should be deferred")
}

func TestString_OnlyReplaceVars_ExpandsExplicitVars(t *testing.T) {
	result, err := evalString(context.Background(), "echo ${FOO}",
		onlyReplaceVars(),
		withVariables(map[string]string{"FOO": "bar"}),
	)
	require.NoError(t, err)
	assert.Equal(t, "echo bar", result, "explicit withVariables should be expanded")
}

func TestString_OnlyReplaceVars_BackticksNotExecuted(t *testing.T) {
	result, err := evalString(context.Background(), "`echo injected`",
		onlyReplaceVars(),
	)
	require.NoError(t, err)
	assert.Equal(t, "`echo injected`", result, "backtick substitution should be disabled")
}

func TestString_OnlyReplaceVars_ScopeVarWithBackticksDeferred(t *testing.T) {
	// Value containing backticks in scope: should be deferred, not expanded.
	scope := NewEnvScope(nil, false).
		WithEntry("MSG", "say `hello`", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "echo $MSG", onlyReplaceVars())
	require.NoError(t, err)
	assert.Equal(t, "echo $MSG", result, "scope var with backticks should be deferred")
}

func TestString_OnlyReplaceVars_StepRefsStillExpanded(t *testing.T) {
	result, err := evalString(context.Background(), "cat ${step1.stdout}",
		onlyReplaceVars(),
		withStepMap(map[string]StepInfo{
			"step1": {Stdout: "/tmp/out.txt"},
		}),
	)
	require.NoError(t, err)
	assert.Equal(t, "cat /tmp/out.txt", result, "step references should still be expanded")
}

func TestString_OnlyReplaceVars_JSONPathStillExpanded(t *testing.T) {
	result, err := evalString(context.Background(), "val: ${DATA.key}",
		onlyReplaceVars(),
		withVariables(map[string]string{"DATA": `{"key":"resolved"}`}),
	)
	require.NoError(t, err)
	assert.Equal(t, "val: resolved", result, "JSON path refs should still be expanded")
}

func TestString_OnlyReplaceVars_MixedDeferredAndExpanded(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntry("PARAM", "param_val", EnvSourceDAGEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "${EXPLICIT} and $PARAM and ${step1.stdout}",
		onlyReplaceVars(),
		withVariables(map[string]string{"EXPLICIT": "explicit_val"}),
		withStepMap(map[string]StepInfo{
			"step1": {Stdout: "/tmp/out"},
		}),
	)
	require.NoError(t, err)
	assert.Equal(t, "explicit_val and $PARAM and /tmp/out", result)
}

func TestString_OnlyReplaceVars_OSEnvNotExpanded(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	result, err := evalString(context.Background(), "echo $HOME", onlyReplaceVars())
	require.NoError(t, err)
	assert.Equal(t, "echo $HOME", result, "OS env should not be expanded")
}

func TestString_OnlyReplaceVars_MultipleStepSources(t *testing.T) {
	scope := NewEnvScope(nil, false).
		WithEntry("DEFERRED", "should-defer", EnvSourceStepEnv)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := evalString(ctx, "${step1.exit_code} $DEFERRED ${EXPLICIT}",
		onlyReplaceVars(),
		withVariables(map[string]string{"EXPLICIT": "yes"}),
		withStepMap(map[string]StepInfo{
			"step1": {ExitCode: "0"},
		}),
	)
	require.NoError(t, err)
	assert.Equal(t, "0 $DEFERRED yes", result)
}

func TestString_MultipleVariablesWithStepMapOnLast(t *testing.T) {
	ctx := context.Background()

	stepMap := map[string]StepInfo{
		"deploy": {Stdout: "/logs/deploy.out"},
	}

	tests := []struct {
		name     string
		input    string
		varSets  []map[string]string
		expected string
	}{
		{
			name:  "StepReferencesProcessedWithLastVariableSet",
			input: "${X} and ${Y} with log at ${deploy.stdout}",
			varSets: []map[string]string{
				{"X": "1", "Y": "2"},
				{"Z": "3"},
			},
			expected: "1 and 2 with log at /logs/deploy.out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts []option
			for _, vars := range tt.varSets {
				opts = append(opts, withVariables(vars))
			}
			opts = append(opts, withStepMap(stepMap))

			result, err := evalString(ctx, tt.input, opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}
