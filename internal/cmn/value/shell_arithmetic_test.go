// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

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
		{"part of an operand", `[[ 10#@ -eq 10 ]]`, true},
		{"quoted expression", `[[ "(@ + 1) * 2" -gt 3 ]]`, true},
		{"negated group", `[[ ! ( @ -gt 3 ) ]]`, true},
		{"after a text comparison", `[[ a =~ ^[[:alpha:]]+$ && @ -gt 3 ]]`, true},
		{"next to arithmetic", "[[ $(( \uE000N + 1 )) -gt @ ]]", true},
		{"over several lines", "if true; then\n  [[ 3 -gt \\\n    @ ]]\nfi", true},
		{"in a piped here-document", "cat <<EOF | sort\n$([[ @ -gt 3 ]] && echo big)\nEOF", true},
		{"with syntax of zsh", `[[ @ -gt 3 ]] && ls *.csv(N)`, true},
		{"quoted operator of ksh", `[[ 3 "-gt" @ ]]`, true},
		{"text comparison", `[[ @ == x ]]`, false},
		{"text comparison with an operator's name", `[[ @ == -gt && 1 -eq 1 ]]`, false},
		{"text comparison with a pattern", `[[ "@" == *" -gt "* ]]`, false},
		{"text comparison after a numeric one", `[[ 1 -gt 3 || @ == x ]]`, false},
		{"text comparison with syntax of zsh", `[[ @ == x ]] && ls *.csv(N)`, false},
		{"argument of a substitution", `[[ $(wc -l < @) -gt 3 ]]`, false},
		{"argument of another command", `echo [[ @ -gt 3 ]]`, false},
		{"after the test", `[[ 1 -gt 3 ]]>/dev/null; echo @`, false},
		{"single brackets", `[ @ -gt 3 ] || [[ a == b ]]`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, inNumericTest(tt.command, strings.IndexByte(tt.command, '@')))
		})
	}
}
