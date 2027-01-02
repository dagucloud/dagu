// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package value

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// Windows PowerShell writes redirected output in the console code page unless
// it is told otherwise, and no legacy code page holds all of these characters.
func TestPowerShellSubstitutionOutputIsUTF8(t *testing.T) {
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed", shell)
			}
			// PowerShell leaves the console it shares on UTF-8, so an earlier run
			// would hide a missing encoding. Without a console there is none to set.
			if cp, err := windows.GetConsoleOutputCP(); err == nil {
				require.NoError(t, windows.SetConsoleOutputCP(437))
				t.Cleanup(func() { _ = windows.SetConsoleOutputCP(cp) })
			}
			ctx := WithCommandSubstitutionShell(context.Background(), []string{path})
			got, err := substituteCommandsWithContext(ctx, "`Write-Output '“y” é 한글 日本'`")
			require.NoError(t, err)
			assert.Equal(t, "“y” é 한글 日本", got)
		})
	}
}

// A value joins the value, the string, or the plain text next to it, as
// $first$last does, unless PowerShell reads that text as syntax.
func TestPowerShellSubstitutionJoinsValues(t *testing.T) {
	t.Parallel()

	resolver := NewResolver(StaticScope{}, RuntimeScope{
		Params: Values{"first": "a'b", "last": "cd", "year": "2027"},
	})
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "values", input: "`Write-Output ${params.first}${params.last}`", want: "a'bcd"},
		{name: "after a string", input: "`Write-Output x'ab'${params.last}`", want: "xabcd"},
		{name: "after a number", input: "`Write-Output ${params.year}${params.last}.csv`", want: "2027cd.csv"},
		{name: "before plain text", input: "`Write-Output ${params.first}cd`", want: "a'bcd"},
		{name: "in a path", input: "`Write-Output ${params.first}\\${params.last}.log`", want: "a'b\\cd.log"},
		{name: "in a later command", input: "`Write-Output x | Out-Null; Write-Output ${params.last}-${params.first}`", want: "cd-a'b"},
		{name: "before a redirection", input: "`Write-Output ${params.last}2>&1`", want: "cd"},
		{name: "before a block comment", input: "`Write-Output ${params.last}<#; Write-Output no #>`", want: "cd"},
		{name: "before a line comment", input: "`Write-Output ${params.last}#1`", want: "cd"},
		{name: "before member access", input: "`Write-Output ${params.last}.Length`", want: "2"},
		{name: "as a hashtable key", input: "`@{${params.last}=1}.cd`", want: "1"},
		{name: "before a comparison", input: "`if (${params.last}-eq \"cd\") { 'yes' }`", want: "yes"},
		{name: "before an addition", input: "`(${params.last}+1)`", want: "cd1"},
		{name: "before an addition after a keyword", input: "`return ${params.last}+1`", want: "cd1"},
	}
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed", shell)
			}
			ctx := WithCommandSubstitutionShell(context.Background(), []string{path})
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()
					got, err := resolver.String(ctx, tt.input, DynamicParamEvalField("params[0].eval"))
					require.NoError(t, err)
					assert.Equal(t, tt.want, got)
				})
			}
		})
	}
}
