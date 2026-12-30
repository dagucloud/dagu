// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each command marks the queried byte with @.
func TestShellContextAt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    shellContext
	}{
		{"unquoted", `echo @`, shellUnquoted},
		{"single", `echo 'a @'`, shellSingleQuoted},
		{"double", `echo "a @"`, shellDoubleQuoted},
		{"apostrophe in double quotes", `echo "it's" @`, shellUnquoted},
		{"escaped apostrophe", `echo \' @`, shellUnquoted},
		{"even backslashes", `echo \\'@'`, shellSingleQuoted},
		{"ANSI-C quotes", `echo $'it\'s @'`, shellSingleQuoted},
		{"substitution in double quotes", `echo "$(printf '"') @"`, shellDoubleQuoted},
		{"backquotes in double quotes", "echo \"`printf '\"'` @\"", shellDoubleQuoted},
		{"parameter expansion word", `echo "${X:-"it's"}" @`, shellUnquoted},
		{"parenthesis in a parameter expansion", `echo "$(echo "${X:-)}") @"`, shellDoubleQuoted},
		{"comment", "# don't\necho @", shellUnquoted},
		{"hash inside a word", `echo a#'@'`, shellSingleQuoted},
		{"here-document body", "cat <<EOF\nit's @\nEOF", shellHereDoc},
		{"after a here-document", "cat <<EOF\nit's\nEOF\necho @", shellUnquoted},
		{"tab-stripped delimiter", "cat <<-'END'\n\tx\n\tEND\necho '@'", shellSingleQuoted},
		{"here-string is not a here-document", "cat <<< 'x'\necho @", shellUnquoted},
		{"arithmetic shift", "echo $((1 << 2))\necho @", shellUnquoted},
		{"arithmetic command", "(( x << 2 ))\necho @", shellUnquoted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idx := strings.IndexByte(tt.command, '@')
			assert.Equal(t, tt.want, shellContextAt(tt.command, idx))
		})
	}
}

// Each command marks the queried byte with @.
func TestInNumericTest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    bool
	}{
		{"left operand", `[[ @ -gt 3 ]]`, true},
		{"right operand", `[[ 3 -lt @ ]]`, true},
		{"part of an operand", `[[ 1@ -eq 10 ]]`, true},
		{"double quotes", `[[ "@" -gt 3 ]]`, true},
		{"quoted spaces", `[[ "a @ b" -gt 3 ]]`, true},
		{"single quotes", `[[ '@' -gt 3 ]]`, true},
		{"after a backslash", `[[ \@ -gt 3 ]]`, true},
		{"second expression", `[[ a == b && @ -gt 3 ]]`, true},
		{"group", `[[ ( @ -gt 3 ) || a == b ]]`, true},
		{"group in a substitution", `echo $( [[ ( @ -gt 3 ) ]] )`, true},
		{"in an if", "if true; then\n  [[ @ -gt 3 ]]\nfi", true},
		{"after a here-document", "cat <<EOF\nx\nEOF\n[[ @ -gt 3 ]]", true},
		{"after a nested test", `[[ $([[ a == b ]]; echo 1) -lt @ ]]`, true},
		{"text comparison", `[[ @ == x ]]`, false},
		{"text comparison before a numeric one", `[[ @ == x && 1 -gt 3 ]]`, false},
		{"text comparison after a numeric one", `[[ 1 -gt 3 || @ == x ]]`, false},
		{"quoted operator", `[[ @ == "-gt" ]]`, false},
		{"operator as part of a word", `[[ @ == x-gt ]]`, false},
		{"single brackets", `[ @ -gt 3 ]`, false},
		{"after the test", `[[ 1 -gt 3 ]] || echo @`, false},
		{"before the test", `echo @; [[ 1 -gt 3 ]]`, false},
		{"argument of a substitution", `[[ $(wc -l @) -gt 3 ]]`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idx := strings.IndexByte(tt.command, '@')
			assert.Equal(t, tt.want, inNumericTest(tt.command, idx, posixSyntax))
		})
	}
	assert.False(t, inNumericTest(`[[ @ -gt 3 ]]`, 3, powerShellSyntax))
}
