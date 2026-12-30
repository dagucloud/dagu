// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var numericTestOperators = []syntax.BinTestOperator{
	syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq,
}

// inNumericTest reports whether the byte at idx is in an operand of a numeric
// comparison of [[ ]], such as [[ $N -gt 3 ]]. The shell reads such an operand
// as arithmetic, also when it is quoted.
func inNumericTest(command string, idx int) bool {
	if !strings.Contains(command, "[[") {
		return false
	}
	// A placeholder has to parse as a name, also inside $(( )).
	command = strings.ReplaceAll(command, "\uE000", "___")
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false // not a command that bash can run
	}
	numeric := false
	// Visit only the nodes around idx, so that the innermost one decides.
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil || idx < int(node.Pos().Offset()) || idx >= int(node.End().Offset()) {
			return false
		}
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
