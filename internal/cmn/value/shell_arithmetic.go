// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// numericTestPattern matches every command that can hold a numeric comparison
// of [[ ]], and some that do not.
var numericTestPattern = regexp.MustCompile(`(?s)\[\[.*-(?:eq|ne|lt|le|gt|ge)\b`)

var numericTestOperators = []syntax.BinTestOperator{
	syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq,
}

// inNumericTest reports whether the byte at idx is in an operand of a numeric
// comparison of [[ ]], such as [[ $N -gt 3 ]]. The shell reads such an operand
// as arithmetic, also when it is quoted. For a command with syntax that only
// zsh or ksh knows, it reports whether the command can hold such a comparison.
func inNumericTest(command string, idx int) bool {
	if !numericTestPattern.MatchString(command) {
		return false
	}
	// A placeholder has to parse as a name, also inside $(( )).
	command = strings.ReplaceAll(command, "\uE000", "___")
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	numeric := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil || idx < int(node.Pos().Offset()) || idx >= int(node.End().Offset()) {
			// The body of a here-document lies outside the nodes around it.
			return true
		}
		// The innermost node around idx comes last, so it decides.
		switch node := node.(type) {
		case *syntax.BinaryTest:
			numeric = slices.Contains(numericTestOperators, node.Op)
		case *syntax.CmdSubst, *syntax.ProcSubst:
			numeric = false
		}
		return true
	})
	return numeric
}
