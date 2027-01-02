// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"slices"
	"strings"
	"unicode/utf8"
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
	// shellHereDoc is inside the body of a here-document or of a PowerShell
	// here-string, where quotes are literal.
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
	frameSubshell     // ( ... ) inside a substitution, or a PowerShell $( ... ) that starts a token
	frameBackquote    // ` ... `
	frameBrace        // ${ ... }: quotes in its word nest inside it
	frameBraceInDouble
	frameArithmetic        // $(( ... )): << is a shift, not a here-document
	frameArithCommand      // (( ... )): arithmetic that is a command
	frameArithParen        // ( ... ) inside arithmetic
	frameArithBracket      // $[ ... ], or [ ... ] inside it
	frameHereString        // PowerShell @"..."@: a body that expands $ but not quotes
	frameLiteralHereString // PowerShell @'...'@: a literal body
)

// hereDoc is a here-document, or a PowerShell here-string, whose body starts
// after the current line.
type hereDoc struct {
	delimiter string
	stripTabs bool // <<- strips leading tabs from each body line
	quoted    bool // delimiter was quoted or escaped, so the body is literal
	// powerShell marks a here-string, which a line that starts with its quote
	// and @ ends. An @'...'@ here-string counts as quoted.
	powerShell bool
}

// ends reports whether line, a body line, closes the here-document.
func (d hereDoc) ends(line string) bool {
	if d.powerShell {
		quote := byte('"')
		if d.quoted {
			quote = '\''
		}
		return hereStringFooter(line, quote) > 0
	}
	if d.stripTabs {
		line = strings.TrimLeft(line, "\t")
	}
	return line == d.delimiter
}

// shellComment is the kind of comment that holds a byte.
type shellComment int

const (
	lineComment  shellComment = iota + 1 // # up to the end of the line
	blockComment                         // PowerShell <# up to #>
)

type shellQuoteInfo struct {
	context    shellContext
	ansic      bool
	arithmetic bool         // inside $(( )), $[ ], or (( )), which expands its text again
	hereDoc    hereDoc      // the enclosing here-document when context is shellHereDoc
	comment    shellComment // the enclosing comment, if any
}

// shellSyntax is how a shell reads escapes, words, and lines outside single
// quotes.
type shellSyntax struct {
	escape     byte   // the byte that makes the next byte literal
	wordBreaks string // the bytes after which a word, and so a comment, can start
	lineBreaks string // the bytes that end a line
	// escapedBlanks are the bytes that stay blank when escaped, as a line
	// break does. Any other escaped byte is part of a word.
	escapedBlanks string
	// powerShell reads typographic quotes as quotes and has block comments and
	// here-strings. It has no $'...', here-documents, or arithmetic, and
	// nothing nests in its ${...}.
	powerShell bool
}

var (
	posixSyntax = shellSyntax{escape: '\\', wordBreaks: " \t\n;&|()", lineBreaks: "\n", escapedBlanks: "\n"}
	// PowerShell escapes with a backtick, reads a backslash as a plain byte,
	// and uses (( )) only to group.
	powerShellSyntax = shellSyntax{
		escape: '`', wordBreaks: " \t\r\n;&|(),", lineBreaks: "\r\n", escapedBlanks: " \t\r\n", powerShell: true,
	}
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
	stack := []shellFrame{frameUnquoted}
	var pending []hereDoc
	// In PowerShell a token also starts right after a string, a block comment,
	// or a brace, unless the string is part of a bare word such as a'b'.
	tokenEnd := 0
	var ownTokens []bool // whether each open PowerShell string is a token
	// A word goes on after an escaped byte and after the ) of an expansion, as
	// in a\ b and $(a)b, although the byte before usually ends one.
	wordGoesOn := -1
	startsToken := func(i int) bool {
		return i != wordGoesOn && (syntax.startsWord(input, i) || syntax.powerShell && i == tokenEnd)
	}
	openString := func(frame shellFrame, ownToken bool) {
		stack = append(stack, frame)
		if syntax.powerShell {
			ownTokens = append(ownTokens, ownToken)
		}
	}
	closeString := func(end int) {
		stack = stack[:len(stack)-1]
		if syntax.powerShell {
			if ownTokens[len(ownTokens)-1] {
				tokenEnd = end
			}
			ownTokens = ownTokens[:len(ownTokens)-1]
		}
	}
	for i := 0; i < idx; i++ {
		top := stack[len(stack)-1]
		c := input[i]
		quote, quoteWidth := syntax.quoteAt(input, i)
		switch top {
		case frameSingle:
			if quote == '\'' {
				closeString(i + quoteWidth)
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
			case quote == '"':
				closeString(i + quoteWidth)
			case c == '`':
				stack = append(stack, frameBackquote)
			case !syntax.powerShell && strings.HasPrefix(input[i:], "$(("):
				stack = append(stack, frameArithmetic)
				i += 2
			case !syntax.powerShell && strings.HasPrefix(input[i:], "$["):
				stack = append(stack, frameArithBracket)
				i++
			case c == '$' && next(input, i) == '(':
				stack = append(stack, frameSubstitution)
				i++
			case c == '$' && next(input, i) == '{':
				stack = append(stack, frameBraceInDouble)
				i++
			}
			continue
		case frameArithmetic, frameArithCommand, frameArithParen, frameArithBracket:
			switch {
			case c == '(':
				stack = append(stack, frameArithParen)
			case c == '[' && top == frameArithBracket:
				stack = append(stack, frameArithBracket)
			case c == ')' && top == frameArithParen, c == ']' && top == frameArithBracket:
				stack = stack[:len(stack)-1]
			case c == ')' && next(input, i) == ')':
				stack = stack[:len(stack)-1]
				i++
				if top == frameArithmetic {
					wordGoesOn = i + 1
				}
			}
			continue
		case frameBrace, frameBraceInDouble:
			switch {
			case c == syntax.escape:
				i++
			case c == '}':
				stack = stack[:len(stack)-1]
			case syntax.powerShell:
				// ${...} holds the name of a variable.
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
		case frameHereString:
			switch {
			case c == syntax.escape:
				i++
			case c == '\n' || c == '\r':
				if width := hereStringFooter(input[i+1:], '"'); width > 0 {
					closeString(i + 1 + width)
					i += width
				}
			case c == '$' && next(input, i) == '(':
				stack = append(stack, frameSubstitution)
				i++
			case c == '$' && next(input, i) == '{':
				stack = append(stack, frameBraceInDouble)
				i++
			}
			continue
		case frameLiteralHereString:
			if c == '\n' || c == '\r' {
				if width := hereStringFooter(input[i+1:], '\''); width > 0 {
					closeString(i + 1 + width)
					i += width
				}
			}
			continue
		case frameUnquoted, frameSubstitution, frameSubshell, frameBackquote:
			// A command context, read below.
		}

		// A command context: unquoted, a substitution, or backquotes.
		switch {
		case c == syntax.escape:
			if strings.IndexByte(syntax.escapedBlanks, next(input, i)) < 0 || !startsToken(i) {
				wordGoesOn = i + 2
			}
			i++
		case syntax.powerShell && c == '@' && startsHereString(input, i, startsToken(i)):
			headerQuote, width := syntax.quoteAt(input, i+1)
			if headerQuote == '\'' {
				openString(frameLiteralHereString, true)
			} else {
				openString(frameHereString, true)
			}
			i += width
		case quote == '\'':
			openString(frameSingle, startsToken(i))
		case quote == '"':
			openString(frameDouble, startsToken(i))
		case !syntax.powerShell && c == '$' && next(input, i) == '\'':
			stack = append(stack, frameANSIC)
			i++
		case !syntax.powerShell && strings.HasPrefix(input[i:], "$(("):
			stack = append(stack, frameArithmetic)
			i += 2
		case !syntax.powerShell && strings.HasPrefix(input[i:], "$["):
			stack = append(stack, frameArithBracket)
			i++
		case !syntax.powerShell && c == '(' && next(input, i) == '(' && syntax.startsWord(input, i):
			stack = append(stack, frameArithCommand)
			i++
		case syntax.powerShell && c == '$' && next(input, i) == '(' && startsToken(i):
			stack = append(stack, frameSubshell)
			i++
		case c == '$' && next(input, i) == '(',
			// A process substitution, as in <(a), is part of a word too.
			!syntax.powerShell && (c == '<' || c == '>') && next(input, i) == '(':
			stack = append(stack, frameSubstitution)
			i++
		case c == '$' && next(input, i) == '{':
			stack = append(stack, frameBrace)
			i++
		case c == '(' && (top == frameSubstitution || top == frameSubshell):
			stack = append(stack, frameSubshell)
		case c == ')' && (top == frameSubstitution || top == frameSubshell):
			stack = stack[:len(stack)-1]
			if top == frameSubstitution {
				wordGoesOn = i + 1
			}
		case c == '`' && top == frameBackquote:
			stack = stack[:len(stack)-1]
		case c == '`':
			stack = append(stack, frameBackquote)
		case syntax.powerShell && (c == '{' || c == '}'):
			tokenEnd = i + 1
		case syntax.powerShell && strings.HasPrefix(input[i:], "<#") && startsToken(i):
			// A block comment runs to the next #>.
			end := strings.Index(input[i+2:], "#>")
			if end < 0 || i+2+end >= idx {
				return shellQuoteInfo{context: shellUnquoted, comment: blockComment}
			}
			i += 2 + end + 1
			tokenEnd = i + 1
		case c == '#' && startsToken(i):
			// A comment runs to the end of the line.
			end := strings.IndexAny(input[i:], syntax.lineBreaks)
			if end < 0 || i+end >= idx {
				return shellQuoteInfo{context: shellUnquoted, comment: lineComment}
			}
			i += end - 1
		case !syntax.powerShell && strings.HasPrefix(input[i:], "<<<"):
			i += 2
		case !syntax.powerShell && strings.HasPrefix(input[i:], "<<"):
			doc, width := parseHereDoc(input[i+2:])
			if doc.delimiter != "" {
				pending = append(pending, doc)
			}
			i += 1 + width
		case c == '\n' && len(pending) > 0:
			bodyEnd, inBody, doc := skipHereDocs(input, i+1, idx, pending)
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
		case frameHereString, frameLiteralHereString:
			doc := hereDoc{quoted: frame == frameLiteralHereString, powerShell: true}
			return shellQuoteInfo{context: shellHereDoc, hereDoc: doc}
		case frameArithmetic, frameArithCommand, frameArithParen, frameArithBracket:
			arithmetic = true
		case frameBrace, frameBraceInDouble:
			continue
		case frameUnquoted, frameSubstitution, frameSubshell, frameBackquote:
			return shellQuoteInfo{context: shellUnquoted, arithmetic: arithmetic}
		}
	}
	return shellQuoteInfo{context: shellUnquoted, arithmetic: arithmetic}
}

func next(input string, i int) byte {
	if i+1 < len(input) {
		return input[i+1]
	}
	return 0
}

// quoteAt returns the quote, ' or ", that starts at byte i, and its width in
// bytes, or 0 when none does. PowerShell reads the typographic quotes as
// quotes too.
func (s shellSyntax) quoteAt(input string, i int) (byte, int) {
	if i >= len(input) {
		return 0, 0
	}
	switch c := input[i]; {
	case c == '\'' || c == '"':
		return c, 1
	case !s.powerShell || c < utf8.RuneSelf:
		return 0, 0
	}
	switch r, width := utf8.DecodeRuneInString(input[i:]); r {
	case '\u2018', '\u2019', '\u201A', '\u201B':
		return '\'', width
	case '\u201C', '\u201D', '\u201E':
		return '"', width
	}
	return 0, 0
}

// startsWord reports whether the byte at i begins a shell word, where a #
// starts a comment.
func (s shellSyntax) startsWord(input string, i int) bool {
	return i == 0 || strings.IndexByte(s.wordBreaks, input[i-1]) >= 0
}

// startsHereString reports whether the @ at i begins the header of a
// PowerShell here-string: a quote with nothing but blanks after it on its
// line. A here-string is a token of its own, or follows an assignment or a
// type, as in $x=@" and [string]@", but not a bare word, as in --body=@".
func startsHereString(input string, i int, startsToken bool) bool {
	if !startsToken {
		word := input[strings.LastIndexAny(input[:i], powerShellSyntax.wordBreaks)+1 : i]
		if word == "" || strings.IndexByte("=]", word[len(word)-1]) < 0 || strings.IndexByte("$[@{", word[0]) < 0 {
			return false
		}
	}
	rest := input[i+1:]
	quote, width := powerShellSyntax.quoteAt(rest, 0)
	end := strings.IndexAny(rest, "\r\n")
	return quote != 0 && end >= 0 && strings.Trim(rest[width:end], " \t") == ""
}

// hereStringFooter returns the width of the quote and @ that close a
// PowerShell here-string quoted with quote when line starts with them, or 0.
func hereStringFooter(line string, quote byte) int {
	if q, width := powerShellSyntax.quoteAt(line, 0); q == quote && strings.HasPrefix(line[width:], "@") {
		return width + 1
	}
	return 0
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
