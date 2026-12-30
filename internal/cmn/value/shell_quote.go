// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"slices"
	"strings"
)

// shellContext is the quoting context of a byte in a POSIX shell command.
type shellContext int

const (
	shellUnquoted shellContext = iota
	// shellSingleQuoted is inside '...' or $'...': the shell expands nothing.
	shellSingleQuoted
	// shellDoubleQuoted is inside "...": the shell expands parameters but
	// not a leading ~.
	shellDoubleQuoted
	// shellHereDoc is inside a here-document body, where quotes are literal.
	shellHereDoc
)

// shellFrame is one level of nested shell quoting or substitution.
type shellFrame int

const (
	frameUnquoted shellFrame = iota
	frameSingle
	frameANSIC        // $'...': single-quoted, with backslash escapes
	frameDouble       // "..."
	frameSubstitution // $( ... ): unquoted until its closing parenthesis
	frameSubshell     // ( ... ) inside a substitution
	frameBackquote    // ` ... `
	frameBrace        // ${ ... }: quotes in its word nest inside it
	frameBraceInDouble
	frameArithmetic // $(( ... )) or (( ... )): << is a shift, not a here-document
	frameArithParen // ( ... ) inside arithmetic
)

// hereDoc is a here-document whose body starts after the current line.
type hereDoc struct {
	delimiter string
	stripTabs bool // <<- strips leading tabs from each body line
	quoted    bool // delimiter was quoted or escaped, so the body is literal
}

// ends reports whether line, a body line, closes the here-document.
func (d hereDoc) ends(line string) bool {
	if d.stripTabs {
		line = strings.TrimLeft(line, "\t")
	}
	return line == d.delimiter
}

type shellQuoteInfo struct {
	context    shellContext
	ansic      bool
	arithmetic bool    // inside $(( )) or (( )), which expands its text again
	hereDoc    hereDoc // the enclosing here-document when context is shellHereDoc
}

// shellSyntax is how a shell reads escapes and parentheses outside single
// quotes.
type shellSyntax struct {
	escape     byte // the byte that makes the next byte literal
	arithmetic bool // $(( )) and (( )) are arithmetic
}

var (
	posixSyntax = shellSyntax{escape: '\\', arithmetic: true}
	// PowerShell escapes with a backtick, reads a backslash as a plain byte,
	// and uses (( )) only to group.
	powerShellSyntax = shellSyntax{escape: '`'}
)

// shellContextAt reports the quoting context of the byte at idx in a POSIX
// shell command. It follows single, double, and $'...' quotes, backslash
// escapes, $(...) and backquoted substitutions, ${...} parameter expansions,
// comments, and here-documents, each of which changes how later quotes are
// read.
func shellContextAt(input string, idx int) shellContext {
	return shellQuoteInfoAt(input, idx, posixSyntax).context
}

func shellQuoteInfoAt(input string, idx int, syntax shellSyntax) shellQuoteInfo {
	return scanShell(input, idx, syntax, nil)
}

// scanShell reads input up to end and reports the quoting context there. When
// visit is set, it gets each syntax element's position and the frames around
// it, innermost last, and stops the scan by returning false.
func scanShell(input string, end int, syntax shellSyntax, visit func(i int, stack []shellFrame) bool) shellQuoteInfo {
	stack := []shellFrame{frameUnquoted}
	var pending []hereDoc
	for i := 0; i < end; i++ {
		if visit != nil && !visit(i, stack) {
			break
		}
		top := stack[len(stack)-1]
		c := input[i]
		switch top {
		case frameSingle:
			if c == '\'' {
				stack = stack[:len(stack)-1]
			}
			continue
		case frameANSIC:
			switch c {
			case '\\':
				i++
			case '\'':
				stack = stack[:len(stack)-1]
			}
			continue
		case frameDouble:
			switch {
			case c == syntax.escape:
				i++
			case c == '"':
				stack = stack[:len(stack)-1]
			case c == '`':
				stack = append(stack, frameBackquote)
			case syntax.arithmetic && strings.HasPrefix(input[i:], "$(("):
				stack = append(stack, frameArithmetic)
				i += 2
			case c == '$' && next(input, i) == '(':
				stack = append(stack, frameSubstitution)
				i++
			case c == '$' && next(input, i) == '{':
				stack = append(stack, frameBraceInDouble)
				i++
			}
			continue
		case frameArithmetic, frameArithParen:
			switch {
			case c == '(':
				stack = append(stack, frameArithParen)
			case c == ')' && top == frameArithParen:
				stack = stack[:len(stack)-1]
			case c == ')' && next(input, i) == ')':
				stack = stack[:len(stack)-1]
				i++
			}
			continue
		case frameBrace, frameBraceInDouble:
			switch {
			case c == syntax.escape:
				i++
			case c == '}':
				stack = stack[:len(stack)-1]
			case c == '"':
				stack = append(stack, frameDouble)
			case c == '\'' && top == frameBrace:
				// Inside "${...}" an apostrophe is literal.
				stack = append(stack, frameSingle)
			case c == '$' && next(input, i) == '(':
				stack = append(stack, frameSubstitution)
				i++
			case c == '$' && next(input, i) == '{':
				stack = append(stack, frameBrace)
				i++
			}
			continue
		case frameUnquoted, frameSubstitution, frameSubshell, frameBackquote:
			// A command context, read below.
		}

		// A command context: unquoted, a substitution, or backquotes.
		switch {
		case c == syntax.escape:
			i++
		case c == '\'':
			stack = append(stack, frameSingle)
		case c == '"':
			stack = append(stack, frameDouble)
		case c == '$' && next(input, i) == '\'':
			stack = append(stack, frameANSIC)
			i++
		case syntax.arithmetic && strings.HasPrefix(input[i:], "$(("):
			stack = append(stack, frameArithmetic)
			i += 2
		case syntax.arithmetic && c == '(' && next(input, i) == '(' && startsWord(input, i):
			stack = append(stack, frameArithmetic)
			i++
		case c == '$' && next(input, i) == '(':
			stack = append(stack, frameSubstitution)
			i++
		case c == '$' && next(input, i) == '{':
			stack = append(stack, frameBrace)
			i++
		case c == '(' && (top == frameSubstitution || top == frameSubshell):
			stack = append(stack, frameSubshell)
		case c == ')' && (top == frameSubstitution || top == frameSubshell):
			stack = stack[:len(stack)-1]
		case c == '`' && top == frameBackquote:
			stack = stack[:len(stack)-1]
		case c == '`':
			stack = append(stack, frameBackquote)
		case c == '#' && startsWord(input, i):
			// A comment runs to the end of the line.
			lineEnd := strings.IndexByte(input[i:], '\n')
			if lineEnd < 0 || i+lineEnd >= end {
				return shellQuoteInfo{context: shellUnquoted}
			}
			i += lineEnd - 1
		case c == '<' && strings.HasPrefix(input[i:], "<<<"):
			i += 2
		case c == '<' && next(input, i) == '<':
			doc, width := parseHereDoc(input[i+2:])
			if doc.delimiter != "" {
				pending = append(pending, doc)
			}
			i += 1 + width
		case c == '\n' && len(pending) > 0:
			bodyEnd, inBody, doc := skipHereDocs(input, i+1, end, pending)
			if inBody {
				return shellQuoteInfo{context: shellHereDoc, hereDoc: doc}
			}
			pending = nil
			i = bodyEnd - 1
		}
	}
	return quoteInfoOf(stack)
}

func quoteInfoOf(stack []shellFrame) shellQuoteInfo {
	arithmetic := false
	for _, frame := range slices.Backward(stack) {
		switch frame {
		case frameSingle:
			return shellQuoteInfo{context: shellSingleQuoted}
		case frameANSIC:
			return shellQuoteInfo{context: shellSingleQuoted, ansic: true}
		case frameDouble:
			return shellQuoteInfo{context: shellDoubleQuoted, arithmetic: arithmetic}
		case frameArithmetic, frameArithParen:
			arithmetic = true
		case frameBrace, frameBraceInDouble:
			continue
		case frameUnquoted, frameSubstitution, frameSubshell, frameBackquote:
			return shellQuoteInfo{context: shellUnquoted, arithmetic: arithmetic}
		}
	}
	return shellQuoteInfo{context: shellUnquoted, arithmetic: arithmetic}
}

// inNumericTest reports whether the byte at idx is in an operand of a numeric
// comparison of [[ ]], such as [[ $N -gt 3 ]]. The shell expands the text of
// such an operand again, as in $(( )), even when it is quoted.
func inNumericTest(input string, idx int, syntax shellSyntax) bool {
	if !syntax.arithmetic {
		return false
	}
	// Keyed by the depth of the command that holds an open [[: whether its
	// current expression, up to the next && || ( ) or ]], compares numbers.
	numeric := make(map[int]bool)
	held := -1 // the depth of the [[ that holds idx
	scanShell(input, len(input), syntax, func(i int, stack []shellFrame) bool {
		depth := commandDepth(stack)
		_, open := numeric[depth]
		if held < 0 && i >= idx {
			if !open {
				return false
			}
			held = depth
		}
		if len(stack)-1 != depth && stack[len(stack)-1] != frameSubshell {
			return true // inside quotes, an expansion, or arithmetic
		}
		switch {
		case !open:
			if wordAt(input, i, "[[") {
				numeric[depth] = false
			}
		case wordAt(input, i, "]]"):
			if held == depth {
				return false
			}
			delete(numeric, depth)
		case strings.IndexByte("&|()", input[i]) >= 0:
			if held == depth {
				return false
			}
			numeric[depth] = false
		case slices.ContainsFunc(numericTestOperators, func(op string) bool { return wordAt(input, i, op) }):
			numeric[depth] = true
		}
		return true
	})
	return numeric[held]
}

var numericTestOperators = []string{"-eq", "-ne", "-lt", "-le", "-gt", "-ge"}

// commandDepth returns the index of the innermost frame that starts a command
// of its own. A subshell counts as part of the command around it.
func commandDepth(stack []shellFrame) int {
	for i, frame := range slices.Backward(stack) {
		switch frame {
		case frameUnquoted, frameSubstitution, frameBackquote:
			return i
		case frameSingle, frameANSIC, frameDouble, frameSubshell, frameBrace, frameBraceInDouble,
			frameArithmetic, frameArithParen:
		}
	}
	return 0
}

func next(input string, i int) byte {
	if i+1 < len(input) {
		return input[i+1]
	}
	return 0
}

// wordDelimiters are the bytes that end an unquoted shell word.
const wordDelimiters = " \t\n;&|()"

// startsWord reports whether the byte at i begins a shell word, where a #
// starts a comment.
func startsWord(input string, i int) bool {
	if i == 0 {
		return true
	}
	return strings.IndexByte(wordDelimiters, input[i-1]) >= 0
}

// wordAt reports whether word is the whole shell word at i.
func wordAt(input string, i int, word string) bool {
	rest, ok := strings.CutPrefix(input[i:], word)
	return ok && startsWord(input, i) && (rest == "" || strings.IndexByte(wordDelimiters, rest[0]) >= 0)
}

// parseHereDoc reads the [-]word after << and returns the here-document and
// the number of bytes it used. Quotes in the word are removed, as the shell
// does when it matches the delimiter.
func parseHereDoc(rest string) (hereDoc, int) {
	var doc hereDoc
	i := 0
	if i < len(rest) && rest[i] == '-' {
		doc.stripTabs = true
		i++
	}
	for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
		i++
	}
	var word strings.Builder
	for i < len(rest) && strings.IndexByte(" \t\n;&|<>()", rest[i]) < 0 {
		switch c := rest[i]; c {
		case '\'', '"':
			doc.quoted = true
			if end := strings.IndexByte(rest[i+1:], c); end >= 0 {
				word.WriteString(rest[i+1 : i+1+end])
				i += end + 2
				continue
			}
		case '\\':
			doc.quoted = true
			i++
			if i < len(rest) {
				word.WriteByte(rest[i])
			}
			i++
			continue
		}
		word.WriteByte(rest[i])
		i++
	}
	doc.delimiter = word.String()
	return doc, i
}

// skipHereDocs walks the bodies of the pending here-documents from start. It
// reports whether idx falls inside a body, and which one, and if not, where
// the text after the last body begins.
func skipHereDocs(input string, start, idx int, pending []hereDoc) (int, bool, hereDoc) {
	pos := start
	for _, doc := range pending {
		for pos < len(input) {
			end := strings.IndexByte(input[pos:], '\n')
			lineEnd := len(input)
			if end >= 0 {
				lineEnd = pos + end
			}
			if doc.ends(input[pos:lineEnd]) {
				pos = lineEnd + 1
				break
			}
			if idx < lineEnd+1 {
				return 0, true, doc
			}
			pos = lineEnd + 1
		}
		if pos > idx {
			// idx is on the delimiter line itself.
			return pos, false, hereDoc{}
		}
	}
	return pos, false, hereDoc{}
}
