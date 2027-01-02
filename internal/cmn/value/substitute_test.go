// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"os"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSubstituteCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping tests on Windows")
	}

	tests := []struct {
		name     string
		input    string
		want     string
		wantErr  bool
		setupEnv map[string]string
	}{
		{
			name:  "NoCommandSubstitutionNeeded",
			input: "hello world",
			want:  "hello world",
		},
		{
			name:  "SimpleEchoCommand",
			input: "prefix `echo hello` suffix",
			want:  "prefix hello suffix",
		},
		{
			name:  "MultipleCommands",
			input: "`echo foo` and `echo bar`",
			want:  "foo and bar",
		},
		{
			name:  "NestedQuotes",
			input: "`echo \"hello world\"`",
			want:  "hello world",
		},
		{
			name:  "CommandWithEnvironmentVariable",
			input: "`echo $TEST_VAR`",
			want:  "test_value",
			setupEnv: map[string]string{
				"TEST_VAR": "test_value",
			},
		},
		{
			name:  "CommandWithSpaces",
			input: "`echo 'hello   world'`",
			want:  "hello   world",
		},
		{
			name:    "InvalidCommand",
			input:   "`nonexistentcommand123`",
			wantErr: true,
		},
		{
			name:  "EmptyBackticks",
			input: "``",
			want:  "``",
		},
		{
			name:    "CommandThatReturnsError",
			input:   "`exit 1`",
			wantErr: true,
		},
		{
			name:  "CommandWithPipeline",
			input: "`echo hello | tr 'a-z' 'A-Z'`",
			want:  "HELLO",
		},
		{
			name:  "MultipleLinesInOutput",
			input: "`printf 'line1\\nline2'`",
			want:  "line1\nline2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.setupEnv {
				t.Setenv(k, v)
			}

			got, err := substituteCommandsWithContext(context.Background(), tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSubstituteCommandsEdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "EmptyInput",
			input: "",
			want:  "",
		},
		{
			name:  "OnlySpaces",
			input: "     ",
			want:  "     ",
		},
		{
			name:  "UnmatchedBackticks",
			input: "hello `world",
			want:  "hello `world",
		},
		{
			name:  "EscapedBackticks",
			input: "hello \\`world\\`",
			want:  "hello \\`world\\`",
		},
		{
			name:  "MultipleBackticksWithoutCommand",
			input: "``````",
			want:  "``````",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := substituteCommandsWithContext(context.Background(), tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSubstituteCommands_Extended(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping tests on Windows")
	}

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "SimpleCommandSubstitution",
			input: "`echo hello`",
			want:  "hello",
		},
		{
			name:  "CommandInMiddleOfString",
			input: "prefix `echo test` suffix",
			want:  "prefix test suffix",
		},
		{
			name:  "MultipleCommands",
			input: "`echo one` and `echo two`",
			want:  "one and two",
		},
		{
			name:  "NestedBackticksNotSupported",
			input: "`echo `echo nested``",
			want:  "echo nested``",
		},
		{
			name:  "CommandWithArgs",
			input: "`echo hello world`",
			want:  "hello world",
		},
		{
			name:  "EmptyCommand",
			input: "``",
			want:  "``",
		},
		{
			name:    "CommandFailure",
			input:   "`false`",
			wantErr: true,
		},
		{
			name:    "InvalidCommand",
			input:   "`command_that_does_not_exist`",
			wantErr: true,
		},
		{
			name:  "NoCommandSubstitution",
			input: "plain text without backticks",
			want:  "plain text without backticks",
		},
		{
			name:  "EscapedBackticks",
			input: "text with \\`escaped\\` backticks",
			want:  "text with \\`escaped\\` backticks",
		},
		{
			name:  "CommandWithNewlineOutput",
			input: "`printf 'line1\nline2'`",
			want:  "line1\nline2",
		},
		{
			name:  "CommandWithTrailingNewlineRemoved",
			input: "`echo -n hello`",
			want:  "hello",
		},
		{
			name:  "EscapedBacktickInsideCmd",
			input: "`echo \\`hi\\``",
			want:  "`hi`",
		},
		{
			name:  "BackslashBeforeClose",
			input: "`printf '%s' \\\\`",
			want:  "\\",
		},
		{
			name:  "EvenBackslashBeforeOpen",
			input: "\\\\`echo hi`",
			want:  "\\\\hi",
		},
		{
			name:  "TripleBackslashBeforeOpen",
			input: "\\\\\\`echo hi\\`",
			want:  "\\\\\\`echo hi\\`",
		},
		{
			name:  "UnclosedEscaped",
			input: "`echo hi\\`",
			want:  "`echo hi\\`",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := substituteCommandsWithContext(context.Background(), tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestBuildShellCommand_Variants(t *testing.T) {
	tests := []struct {
		name        string
		shell       string
		cmdStr      string
		wantArgFlag string
	}{
		{
			name:        "PowerShell",
			shell:       "powershell",
			cmdStr:      "Get-Date",
			wantArgFlag: "-Command",
		},
		{
			name:        "CmdExe",
			shell:       "cmd.exe",
			cmdStr:      "dir",
			wantArgFlag: "/c",
		},
		{
			name:        "EmptyShellFallback",
			shell:       "",
			cmdStr:      "echo hi",
			wantArgFlag: "-c",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := buildShellCommand(tt.shell, tt.cmdStr)
			assert.Contains(t, cmd.Args, tt.wantArgFlag)
		})
	}
}

func TestRunCommandWithContext_WithScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping tests on Windows")
	}

	scope := NewEnvScope(nil, false)
	scope = scope.WithEntry("CMD_TEST_VAR", "from_scope", EnvSourceDAGEnv)
	scope = scope.WithEntry("PATH", os.Getenv("PATH"), EnvSourceOS)
	ctx := WithEnvScope(context.Background(), scope)

	result, err := runCommandWithContext(ctx, "echo hello")
	require.NoError(t, err)
	assert.Equal(t, "hello", result)
}

// A command substituted with no scope runs with the process environment
// without Dagu's own credentials.
func TestRunCommandWithContext_WithoutScopeHidesDaguCredentials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping tests on Windows")
	}
	t.Setenv("DAGU_AUTH_BASIC_PASSWORD", "server-password")
	t.Setenv("CMD_TEST_VISIBLE", "visible")

	result, err := runCommandWithContext(context.Background(), `echo "${DAGU_AUTH_BASIC_PASSWORD:-hidden} ${CMD_TEST_VISIBLE}"`)
	require.NoError(t, err)
	assert.Equal(t, "hidden visible", result)
}

func TestShellCommandFromContext(t *testing.T) {
	t.Run("PrefersConfigDefaultShell", func(t *testing.T) {
		scope := NewEnvScope(nil, false).WithEntry("SHELL", "/usr/bin/bash", EnvSourceOS)
		ctx := WithEnvScope(context.Background(), scope)
		ctx = config.WithConfig(ctx, &config.Config{
			Core: config.Core{
				DefaultShell: "powershell",
			},
		})

		assert.Equal(t, "powershell", shellCommandFromContext(ctx))
	})

	t.Run("FallsBackToScopeShell", func(t *testing.T) {
		scope := NewEnvScope(nil, false).WithEntry("SHELL", "/usr/bin/bash", EnvSourceOS)
		ctx := WithEnvScope(context.Background(), scope)

		assert.Equal(t, "/usr/bin/bash", shellCommandFromContext(ctx))
	})
}

// PowerShell also reads the typographic quotes ‘ ’ ‚ ‛ and “ ” „ as quotes,
// so an inserted value must escape them to stay inside its string.
func TestPowerShellLiteralQuotes(t *testing.T) {
	t.Parallel()

	const placeholder = "\uE000DAGU_EXPANDED_VAR_1__"
	tests := []struct {
		name    string
		value   string
		command string
		want    string
	}{
		{
			name:    "single-quoted",
			value:   "a’; calc; ‘b",
			command: "Write-Output 'x" + placeholder + "'",
			want:    "Write-Output 'xa’’; calc; ‘‘b'",
		},
		{
			name:    "unquoted",
			value:   "a‚; calc; ‛b",
			command: "Write-Output " + placeholder,
			want:    "Write-Output 'a‚‚; calc; ‛‛b'",
		},
		{
			name:    "double-quoted",
			value:   "a”; calc; “b„",
			command: `Write-Output "x` + placeholder + `"`,
			want:    "Write-Output \"xa`”; calc; `“b`„\"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValueInCommand(tt.command, "pwsh", placeholder, tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// PowerShell escapes with a backtick, reads a backslash as a plain byte, and
// has no arithmetic, so its quotes end where POSIX quotes would not.
func TestPowerShellQuoteContext(t *testing.T) {
	t.Parallel()

	const (
		placeholder = "\uE000DAGU_EXPANDED_VAR_1__"
		value       = "$(calc); calc"
	)
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{
			name:    "after a path ending in a backslash",
			command: `Get-ChildItem "C:\logs\" -Filter ` + placeholder,
			want:    `Get-ChildItem "C:\logs\" -Filter '$(calc); calc'`,
		},
		{
			name:    "after an escaped apostrophe",
			command: "Write-Output `'" + placeholder,
			want:    "Write-Output `''$(calc); calc'",
		},
		{
			name:    "after a hash in a word that holds a substitution",
			command: `Write-Output x$(Get-Date)#"` + placeholder + `"`,
			want:    "Write-Output x$(Get-Date)#\"`$(calc); calc\"",
		},
		{
			name:    "after a hash in a word that holds an escaped space",
			command: "Write-Output a` #\"" + placeholder + `"`,
			want:    "Write-Output a` #\"`$(calc); calc\"",
		},
		{
			name:    "after an at sign in a word that holds a substitution",
			command: "Write-Output x$(Get-Date)@\"\n" + placeholder + `"`,
			want:    "Write-Output x$(Get-Date)@\"\n`$(calc); calc\"",
		},
		{
			name:    "inside grouping parentheses",
			command: `if ((Test-Path "C:\` + placeholder + `")) { 'yes' }`,
			want:    "if ((Test-Path \"C:\\`$(calc); calc\")) { 'yes' }",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValueInCommand(tt.command, "pwsh", placeholder, value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// PowerShell compares and adds a quoted number as a string: '10' -gt 3 is
// false and '5' + 1 is "51". A plain number therefore goes in bare.
func TestPowerShellNumberValue(t *testing.T) {
	t.Parallel()

	const placeholder = "\uE000DAGU_EXPANDED_VAR_1__"
	tests := []struct {
		value string
		want  string
	}{
		{value: "10", want: "if (10 -gt 3) { 'yes' }"},
		{value: "-2.5", want: "if (-2.5 -gt 3) { 'yes' }"},
		{value: "10; calc", want: "if ('10; calc' -gt 3) { 'yes' }"},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValueInCommand("if ("+placeholder+" -gt 3) { 'yes' }", "pwsh", placeholder, tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// cmd.exe has no quoting that keeps every value literal, so only a plain word
// goes into a command and any other value fails the substitution.
func TestCmdValue(t *testing.T) {
	t.Parallel()

	const placeholder = "\uE000DAGU_EXPANDED_VAR_1__"
	tests := []struct {
		value   string
		want    string
		wantErr bool
	}{
		{value: `C:\cfg\app-1.ini`, want: `type C:\cfg\app-1.ini`},
		{value: "a & calc", wantErr: true},
		{value: "1==1 calc", wantErr: true},
		{value: "%SECRET%", wantErr: true},
		{value: "'quoted'", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValueInCommand("type "+placeholder, "cmd.exe", placeholder, tt.value)
			if tt.wantErr {
				require.ErrorIs(t, err, errValueNotCmdWord)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// PowerShell ends an argument that starts with a string at the closing quote, so
// a value that starts an argument takes the rest of it into its string.
func TestPowerShellValueBeforePlainText(t *testing.T) {
	t.Parallel()

	const (
		p1 = "\uE000DAGU_EXPANDED_VAR_1__"
		p2 = "\uE000DAGU_EXPANDED_VAR_2__"
	)
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{name: "word", command: "Write-Output " + p1 + "cd", want: "Write-Output 'a''bcd'"},
		{name: "path", command: "Write-Output " + p1 + `\app.log`, want: `Write-Output 'a''b\app.log'`},
		{name: "at sign", command: "Write-Output " + p1 + "@example.com", want: "Write-Output 'a''b@example.com'"},
		{name: "port and query", command: "curl.exe " + p1 + ":80/x?y=1", want: "curl.exe 'a''b:80/x?y=1'"},
		{name: "path with another value", command: "Write-Output " + p1 + `\` + p2 + ".log", want: `Write-Output 'a''b\ef.log'`},
		{name: "option-like text with another value", command: "git tag " + p1 + "-" + p2, want: "git tag 'a''b-ef'"},
		{name: "after another value", command: "Write-Output " + p1 + p2 + "cd", want: "Write-Output 'a''befcd'"},
		{name: "single-quoted text", command: "Write-Output " + p1 + "cd'x y'z", want: "Write-Output 'a''bcdx yz'"},
		{name: "hash inside the text", command: "Write-Output " + p1 + "cd#1", want: "Write-Output 'a''bcd#1'"},
		{name: "before another argument", command: "Write-Output " + p1 + "cd next", want: "Write-Output 'a''bcd' next"},
		{name: "before an operator", command: "Write-Output " + p1 + "cd; Get-Date", want: "Write-Output 'a''bcd'; Get-Date"},
		{name: "two arguments", command: "Copy-Item " + p1 + `\x ` + p2 + `\y`, want: `Copy-Item 'a''b\x' 'ef\y'`},
		{name: "after an option and strings", command: `foo --m='a;' "b (c)" -p ` + p1 + "cd", want: `foo --m='a;' "b (c)" -p 'a''bcd'`},
		{name: "in a pipeline", command: "Get-Date | Out-File " + p1 + "/x", want: "Get-Date | Out-File 'a''b/x'"},
		{name: "in a later command", command: "Get-Date | Out-Null\nreturn 1; foo " + p1 + "cd", want: "Get-Date | Out-Null\nreturn 1; foo 'a''bcd'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValuesInPowerShell(tt.command, map[string]string{p1: "a'b", p2: "ef"})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A string is written for the value alone when the text after it can be syntax:
// an operator of an expression, a redirection, member access, or a comment.
func TestPowerShellValueBeforeSyntax(t *testing.T) {
	t.Parallel()

	const (
		p1 = "\uE000DAGU_EXPANDED_VAR_1__"
		p2 = "\uE000DAGU_EXPANDED_VAR_2__"
	)
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{name: "redirection", command: "Write-Output " + p1 + ">out.txt", want: "Write-Output 'ab'>out.txt"},
		{name: "stream redirection", command: "Write-Output " + p1 + "2>err.txt", want: "Write-Output 'ab'2>err.txt"},
		{name: "block comment", command: "Write-Output " + p1 + "<#; Remove-Item x #>", want: "Write-Output 'ab'<#; Remove-Item x #>"},
		{name: "line comment", command: "Write-Output " + p1 + "#1", want: "Write-Output 'ab'#1"},
		{name: "member access", command: "Write-Output " + p1 + ".Length", want: "Write-Output 'ab'.Length"},
		{name: "static member", command: "Write-Output " + p1 + "::Now", want: "Write-Output 'ab'::Now"},
		{name: "indexing", command: "Write-Output " + p1 + "[0]", want: "Write-Output 'ab'[0]"},
		{name: "here-string", command: "Write-Output " + p1 + "@'\nx\n'@", want: "Write-Output 'ab'@'\nx\n'@"},
		{name: "text before a variable", command: "Write-Output " + p1 + "cd$x", want: "Write-Output 'ab'cd$x"},
		{name: "text before a double-quoted string", command: "Write-Output " + p1 + `cd"x"`, want: `Write-Output 'ab'cd"x"`},
		{name: "hashtable key", command: "@{" + p1 + "=1}", want: "@{'ab'=1}"},
		{name: "hashtable value", command: "@{ k = " + p1 + "+1 }", want: "@{ k = 'ab'+1 }"},
		{name: "comparison", command: "if (" + p1 + `-eq "prod") { 1 }`, want: `if ('ab'-eq "prod") { 1 }`},
		{name: "comparison after a variable", command: "if ($x -eq " + p1 + "+1) { 1 }", want: "if ($x -eq 'ab'+1) { 1 }"},
		{name: "addition in parentheses", command: "Write-Output (" + p1 + "+1)", want: "Write-Output ('ab'+1)"},
		{name: "addition in an index", command: "Write-Output $x[ " + p1 + "+1 ]", want: "Write-Output $x[ 'ab'+1 ]"},
		{name: "addition in an assignment", command: "$x = " + p1 + "+1", want: "$x = 'ab'+1"},
		{name: "addition after a keyword", command: "foo; Return " + p1 + "+1", want: "foo; Return 'ab'+1"},
		{name: "operator at the start", command: p1 + "-split ','", want: "'ab'-split ','"},
		{name: "operator on a new line", command: "foo a\n" + p1 + "-split ','", want: "foo a\n'ab'-split ','"},
		{name: "operator after a string", command: "'x' -eq " + p1 + "+1", want: "'x' -eq 'ab'+1"},
		{name: "number", command: "if (" + p2 + "0 -gt 3) { 1 }", want: "if (10 -gt 3) { 1 }"},
		{name: "number in an argument", command: "Write-Output " + p2 + "cd", want: "Write-Output 1cd"},
		{name: "inside a word", command: "Write-Output x" + p1 + "cd", want: "Write-Output x'ab'cd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValuesInPowerShell(tt.command, map[string]string{p1: "ab", p2: "1"})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func restoreValuesInPowerShell(command string, values map[string]string) (string, error) {
	var entries []shieldedValue
	for placeholder, value := range values {
		entries = append(entries, shieldedValue{placeholder: placeholder, raw: value, rendered: value})
	}
	return restoreProtectedCommandArguments(command, "powershell.exe", newProtectedReferences(nil, nil, nil, entries))
}

func restoreValueInCommand(command, shell, placeholder, value string) (string, error) {
	protected := newProtectedReferences(nil, nil, nil, []shieldedValue{
		{placeholder: placeholder, raw: value, rendered: value},
	})
	return restoreProtectedCommandArguments(command, shell, protected)
}

func TestPowerShellAdjacentValues(t *testing.T) {
	t.Parallel()

	const (
		p1 = "\uE000DAGU_EXPANDED_VAR_1__"
		p2 = "\uE000DAGU_EXPANDED_VAR_2__"
		p3 = "\uE000DAGU_EXPANDED_VAR_3__"
	)

	tests := []struct {
		name    string
		command string
		entries []shieldedValue
		want    string
	}{
		{
			name:    "two adjacent values",
			command: "Write-Output " + p1 + p2,
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
				{placeholder: p2, raw: "cd", rendered: "cd"},
			},
			want: "Write-Output 'abcd'",
		},
		{
			name:    "three adjacent values with special chars",
			command: "Write-Output " + p1 + p2 + p3,
			entries: []shieldedValue{
				{placeholder: p1, raw: "a'b", rendered: "a'b"},
				{placeholder: p2, raw: "$(calc)", rendered: "$(calc)"},
				{placeholder: p3, raw: "10", rendered: "10"},
			},
			want: "Write-Output 'a''b$(calc)10'",
		},
		{
			name:    "two adjacent numeric values stay bare",
			command: "Write-Output " + p1 + p2,
			entries: []shieldedValue{
				{placeholder: p1, raw: "1", rendered: "1"},
				{placeholder: p2, raw: "2", rendered: "2"},
			},
			want: "Write-Output 12",
		},
		{
			name:    "number before single-quoted command text stays bare",
			command: "Write-Output " + p1 + "'2'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "1", rendered: "1"},
			},
			want: "Write-Output 1'2'",
		},
		{
			// A quoted number would end the argument before .csv.
			name:    "number before a value and plain text stays bare",
			command: "Write-Output " + p1 + p2 + ".csv",
			entries: []shieldedValue{
				{placeholder: p1, raw: "2027", rendered: "2027"},
				{placeholder: p2, raw: "Jan", rendered: "Jan"},
			},
			want: "Write-Output 2027'Jan'.csv",
		},
		{
			name:    "value after single-quoted command text",
			command: "Write-Output x'ab'" + p1,
			entries: []shieldedValue{
				{placeholder: p1, raw: "cd", rendered: "cd"},
			},
			want: `Write-Output x'ab'$('cd')`,
		},
		{
			name:    "value after command text in typographic quotes",
			command: "Write-Output x‘ab’" + p1,
			entries: []shieldedValue{
				{placeholder: p1, raw: "cd", rendered: "cd"},
			},
			want: "Write-Output x‘ab’$('cd')",
		},
		{
			name:    "value before single-quoted command text",
			command: "Write-Output x" + p1 + "'cd'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
			},
			want: `Write-Output x'abcd'`,
		},
		{
			name:    "leading value before single-quoted command text holding a value stays one argument",
			command: "Write-Output " + p1 + "'c" + p2 + "'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
				{placeholder: p2, raw: "ef", rendered: "ef"},
			},
			want: "Write-Output 'abcef'",
		},
		{
			// 'x' is an argument of its own, so the value starts the next one.
			name:    "value between a quoted argument and single-quoted command text",
			command: "Write-Output 'x'" + p1 + "'cd'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
			},
			want: `Write-Output 'x'$('abcd')`,
		},
		{
			// PowerShell keeps the second quote of a doubled pair.
			name:    "value before single-quoted command text with mixed doubled quotes",
			command: "Write-Output " + p1 + "'c\u2019'd'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
			},
			want: "Write-Output 'abc''d'",
		},
		{
			name:    "value between single-quoted and double-quoted command text",
			command: `Write-Output x'ab'` + p1 + `"ef"`,
			entries: []shieldedValue{
				{placeholder: p1, raw: "cd", rendered: "cd"},
			},
			want: `Write-Output x'ab'$('cd')"ef"`,
		},
		{
			name:    "value after single quote keeps dollar and backtick literal",
			command: "Write-Output x'ab'" + p1,
			entries: []shieldedValue{
				{placeholder: p1, raw: "$(calc)`x", rendered: "$(calc)`x"},
			},
			want: "Write-Output x'ab'$('$(calc)`x')",
		},
		{
			name:    "value after single-quoted string ending with literal backtick",
			command: "Write-Output x'a`'" + p1,
			entries: []shieldedValue{
				{placeholder: p1, raw: "cd", rendered: "cd"},
			},
			want: "Write-Output x'a`'$('cd')",
		},
		{
			name:    "leading value touching single-quoted suffix stays one argument",
			command: "Write-Output " + p1 + "'cd'",
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
			},
			want: "Write-Output 'abcd'",
		},
		{
			name:    "leading value touching single-quoted suffix with escaped quote and second value",
			command: "Write-Output " + p1 + "'c''d'" + p2,
			entries: []shieldedValue{
				{placeholder: p1, raw: "ab", rendered: "ab"},
				{placeholder: p2, raw: "ef", rendered: "ef"},
			},
			want: "Write-Output 'abc''def'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			protected := newProtectedReferences(nil, nil, nil, tt.entries)
			got, err := restoreProtectedCommandArguments(tt.command, "powershell.exe", protected)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
