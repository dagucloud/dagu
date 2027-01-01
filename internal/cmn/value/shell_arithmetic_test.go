// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each command marks the queried byte with @.
func TestInArithmetic(t *testing.T) {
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
		{"arithmetic expansion", `echo $(( @ + 1 ))`, true},
		{"bracket expansion", `echo "$[ @ + 1 ]"`, true},
		{"default value in arithmetic", `echo $(( ${N:-@} + 1 ))`, true},
		{"arithmetic command", `(( @ > 1 ))`, true},
		{"loop header", `for((i = @; i < 3; i++)); do :; done`, true},
		{"argument of let", `let "n = @ + 1"`, true},
		{"subscript", `echo "${a[@]}"`, true},
		{"subscript of a length", `echo ${#a[@]}`, true},
		{"assigned subscript", `a[@]=1`, true},
		{"array element subscript", `a=([@]=1)`, true},
		{"substring offset", `echo ${s:@}`, true},
		{"substring length", `echo "${s:1:@}"`, true},
		{"name of a set test", `[[ -v @ ]]`, true},
		{"integer declaration", `declare -i n=@`, true},
		{"local integer", `f() { local -ri n=1 m=@; }`, true},
		{"let with syntax of zsh", `let n=@ && ls *.csv(N)`, true},
		{"text comparison", `[[ @ == x ]]`, false},
		{"text comparison with an operator's name", `[[ @ == -gt && 1 -eq 1 ]]`, false},
		{"text comparison with a pattern", `[[ "@" == *" -gt "* ]]`, false},
		{"text comparison after a numeric one", `[[ 1 -gt 3 || @ == x ]]`, false},
		{"text comparison with syntax of zsh", `[[ @ == x ]] && ls *.csv(N)`, false},
		{"argument of a substitution", `[[ $(wc -l < @) -gt 3 ]]`, false},
		{"argument of another command", `echo [[ @ -gt 3 ]]`, false},
		{"after the test", `[[ 1 -gt 3 ]]>/dev/null; echo @`, false},
		{"single brackets", `[ @ -gt 3 ] || [[ a == b ]]`, false},
		{"loop body", `for ((i = 0; i < 3; i++)); do echo @; done`, false},
		{"after a subscript", `echo ${a[1]} @`, false},
		{"default value", `echo ${s:-@}`, false},
		{"text test", `[[ -n @ ]]`, false},
		{"declaration", `declare -r n=@`, false},
		{"argument of a substitution in arithmetic", `echo $(( $(wc -l < @) + 1 ))`, false},
		{"syntax of zsh", `echo @ ${s:-x} && ls *.csv(N)`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, inArithmetic(tt.command, strings.IndexByte(tt.command, '@')))
		})
	}
}
