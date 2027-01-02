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

// PowerShell ends an argument that starts with a quoted string at its closing
// quote, and then reads # as a comment and @ as a splat. A value that starts
// an argument takes the plain text after it into its literal, so the text
// stays part of the argument as written. A number, member access, and an
// argument that goes on with syntax are left as they are.
func TestPowerShellValueBeforePlainText(t *testing.T) {
	t.Parallel()

	const placeholder = "\uE000DAGU_EXPANDED_VAR_1__"
	tests := []struct {
		name    string
		value   string
		command string
		want    string
	}{
		{
			name:    "word suffix",
			value:   "ab",
			command: "Write-Output " + placeholder + "cd",
			want:    "Write-Output 'abcd'",
		},
		{
			name:    "path suffix",
			value:   `C:\dir`,
			command: "Write-Output " + placeholder + `\app.log`,
			want:    `Write-Output 'C:\dir\app.log'`,
		},
		{
			name:    "word suffix with quote in value",
			value:   "a'b",
			command: "Write-Output " + placeholder + "cd",
			want:    "Write-Output 'a''bcd'",
		},
		{
			name:    "comment sign in suffix",
			value:   "ab",
			command: "Write-Output " + placeholder + "#1",
			want:    "Write-Output 'ab#1'",
		},
		{
			name:    "at sign in suffix",
			value:   "ab",
			command: "Write-Output " + placeholder + "@example.com",
			want:    "Write-Output 'ab@example.com'",
		},
		{
			name:    "number stays bare",
			value:   "1",
			command: "if (" + placeholder + "0 -gt 3) { 'yes' }",
			want:    "if (10 -gt 3) { 'yes' }",
		},
		{
			name:    "member access",
			value:   "ab",
			command: "Write-Output " + placeholder + ".Length",
			want:    "Write-Output 'ab'.Length",
		},
		{
			name:    "indexing",
			value:   "ab",
			command: "Write-Output " + placeholder + "[0]",
			want:    "Write-Output 'ab'[0]",
		},
		{
			name:    "static member",
			value:   "ab",
			command: "Write-Output " + placeholder + "::Now",
			want:    "Write-Output 'ab'::Now",
		},
		{
			name:    "suffix before a variable",
			value:   "ab",
			command: "Write-Output " + placeholder + "cd$x",
			want:    "Write-Output 'ab'cd$x",
		},
		{
			name:    "suffix before a quote",
			value:   "ab",
			command: "Write-Output " + placeholder + "cd'x'",
			want:    "Write-Output 'ab'cd'x'",
		},
		{
			name:    "suffix before another value",
			value:   "ab",
			command: "Write-Output " + placeholder + "cd" + placeholder,
			want:    "Write-Output 'ab'cd'ab'",
		},
		{
			name:    "word suffix stops at whitespace",
			value:   "ab",
			command: "Write-Output " + placeholder + " next",
			want:    "Write-Output 'ab' next",
		},
		{
			name:    "word suffix stops at operator",
			value:   "ab",
			command: "Write-Output " + placeholder + "; Write-Output next",
			want:    "Write-Output 'ab'; Write-Output next",
		},
		{
			name:    "word suffix stops at variable",
			value:   "ab",
			command: "Write-Output " + placeholder + "$x",
			want:    "Write-Output 'ab'$x",
		},
		{
			name:    "value in bare word is unchanged",
			value:   "ab",
			command: "Write-Output x" + placeholder + "cd",
			want:    "Write-Output x'ab'cd",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := restoreValueInCommand(tt.command, "powershell.exe", placeholder, tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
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
