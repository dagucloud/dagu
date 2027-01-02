// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// arithmeticPattern matches every command that can hold arithmetic, and some
// that do not: (( )), $[ ], let, a subscript, a substring offset, a numeric
// or -v test of [[ ]], and a declaration with -i.
var arithmeticPattern = regexp.MustCompile(`(?s)\(\(|\$\[|\blet\b|\w\[|\[[^]]*\]\+?=|\$\{[^}]*:[^-=?+]|` +
	`\[\[.*-(?:eq|ne|lt|le|gt|ge|v)\b|\b(?:declare|typeset|local)\b.*\s-[[:alpha:]]*i`)

var numericTestOperators = []syntax.BinTestOperator{
	syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq,
}

// inArithmetic reports whether the byte at idx is in text that bash reads as
// arithmetic, such as $(( )), the subscript of ${a[i]}, or an operand of
// [[ $N -gt 3 ]]. The shell expands such text again, also when it is quoted.
// For a command with syntax that only zsh or ksh knows, it reports whether
// the command can hold arithmetic.
func inArithmetic(command string, idx int) bool {
	if !arithmeticPattern.MatchString(command) {
		return false
	}
	// A placeholder has to parse as a name, also inside $(( )).
	command = strings.ReplaceAll(command, "\uE000", "___")
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	arithmetic := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if !holds(node, idx) {
			// The body of a here-document lies outside the nodes around it.
			return true
		}
		// The nodes around idx come outside in.
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			arithmetic = false
		default:
			arithmetic = arithmetic || readsArithmetic(node, idx)
		}
		return true
	})
	return arithmetic
}

// readsArithmetic reports whether node, which holds the byte at idx, reads
// that byte as arithmetic.
func readsArithmetic(node syntax.Node, idx int) bool {
	switch node := node.(type) {
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.CStyleLoop, *syntax.LetClause:
		return true
	case *syntax.BinaryTest:
		return slices.Contains(numericTestOperators, node.Op)
	case *syntax.UnaryTest:
		// The name of -v can hold a subscript.
		return node.Op == syntax.TsVarSet
	case *syntax.ParamExp:
		// syntax.Walk does not visit the offset and length of a substring.
		return holds(node.Index, idx) || node.Slice != nil && (holds(node.Slice.Offset, idx) || holds(node.Slice.Length, idx))
	case *syntax.Assign:
		return holds(node.Index, idx)
	case *syntax.ArrayElem:
		return holds(node.Index, idx)
	case *syntax.DeclClause:
		return slices.ContainsFunc(node.Args, isIntegerFlag)
	}
	return false
}

// isIntegerFlag reports whether a declaration argument is a flag such as -i
// or -ri, which makes the shell read each value of the declaration as
// arithmetic.
func isIntegerFlag(arg *syntax.Assign) bool {
	if arg.Value == nil || arg.Name != nil {
		return false
	}
	flags := arg.Value.Lit()
	return strings.HasPrefix(flags, "-") && strings.Contains(flags, "i")
}

// holds reports whether node spans the byte at idx.
func holds(node syntax.Node, idx int) bool {
	return node != nil && int(node.Pos().Offset()) <= idx && idx < int(node.End().Offset())
}
