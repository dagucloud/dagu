// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MapParamValues returns params, the text of a sub-DAG's params, with resolve
// applied to each value.
//
// resolve gets each value in double quotes on its own, without the quotes, and
// what it returns is that one value, whatever characters it holds. Text outside
// double quotes can stand for several params: resolve gets it as one text, and
// what it returns is params text itself. Quotes within a ${...} of that text,
// as in ${NAME:-"a b"}, are part of the reference. A value that the loader cut
// at a space in a reference, as in A="${NAME:-a" "b}", counts as one value.
//
// A placeholder stands in for what is not for resolve to read: a value in
// double quotes in the text around it, and an escaped character in a value.
// resolve may move, repeat, or drop a placeholder, but not change it. Only in
// the pattern of a shell operator, such as ${FILE##*\\}, does resolve get an
// escaped character as params has it: the pattern reads escapes itself, and a
// placeholder there would match nothing.
func MapParamValues(params string, resolve func(string) (string, error)) (string, error) {
	// The text outside the values resolves in one piece, since a token can end
	// within a reference, as in ${NAME:-a b}.
	var text strings.Builder
	values := newPlaceholders()
	cutEnd := 0 // Up to here, params is a cut reference that stays cut.
	for i := 0; i < len(params); {
		token, end, ok := paramTokenAt(params, i)
		if !ok {
			text.WriteByte(params[i])
			i++
			continue
		}
		start := end - len(token.Value)
		text.WriteString(params[i:start])
		if opening, closing, ok := cutReference(params, start, end); ok && start >= cutEnd && !endsInReference(text.String()) {
			if value, next, ok := joinCutValue(params, start, opening, closing); ok {
				params = params[:start] + value + params[next:]
				i = start
				continue
			}
			cutEnd = closing
		}
		i = end
		valueText, escaped, err := quotedParamText(token.Value)
		if err != nil || start < cutEnd || endsInReference(text.String()) {
			text.WriteString(token.Value)
			continue
		}
		value, err := resolve(valueText)
		if err != nil {
			return "", err
		}
		text.WriteString(values.add(QuoteParamValue(escaped.restore(value))))
	}
	resolved, err := resolve(text.String())
	if err != nil {
		return "", err
	}
	return values.restore(resolved), nil
}

// endsInReference reports whether text ends within a ${...}.
func endsInReference(text string) bool {
	start := strings.LastIndex(text, "${")
	return start >= 0 && !strings.Contains(text[start:], "}")
}

// cutReference returns the index of the ${ and of the } of a reference that
// starts in the quoted value params[start:end] and ends after it. Only a
// reference with an operator can hold the space that it was cut at.
func cutReference(params string, start, end int) (opening, closing int, ok bool) {
	if params[start] != '"' {
		return 0, 0, false
	}
	var open []int // The index of each ${ that has no } yet.
	for i := start; i < len(params); i++ {
		switch {
		case i >= end && len(open) == 0:
			return 0, 0, false
		case i == end && !referenceOperator.MatchString(params[open[0]:end]):
			return 0, 0, false
		case strings.HasPrefix(params[i:], "${"):
			open = append(open, i)
		case params[i] == '}' && i >= end && len(open) == 1:
			return open[0], i, true
		case params[i] == '}' && len(open) > 0:
			open = open[:len(open)-1]
		}
	}
	return 0, 0, false
}

// joinCutValue returns the quoted value at start as it was before the loader
// cut it within the reference at opening to closing, and the index where the
// params go on: "${NAME:-a" "b}" and "${NAME:-a" b} are both "${NAME:-a b}".
//
// It fails for a reference that holds another ${...} or an apostrophe. Some of
// these resolve, but only with the quotes of the cut in them.
func joinCutValue(params string, start, opening, closing int) (value string, next int, ok bool) {
	word := params[opening+len("${") : closing]
	if strings.Contains(word, "${") || strings.Contains(word, "'") {
		return "", 0, false
	}
	var joined strings.Builder
	quoted := false
	for next = start; next < len(params); next++ {
		char := params[next]
		if char == '"' {
			quoted = !quoted
			if next > closing && !quoted {
				next++
				break
			}
			continue
		}
		if !quoted {
			if next > closing && isParamSpace(char) {
				break
			}
			// Text without quotes is not escaped yet.
			end := next + 1
			for end < len(params) && params[end] != '"' && (end <= closing || !isParamSpace(params[end])) {
				end++
			}
			escaped := strconv.Quote(params[next:end])
			joined.WriteString(escaped[1 : len(escaped)-1])
			next = end - 1
			continue
		}
		joined.WriteByte(char)
		if char == '\\' && next+1 < len(params) {
			next++
			joined.WriteByte(params[next])
		}
	}
	value = `"` + joined.String() + `"`
	_, err := unquoteParamValue(value)
	return value, next, err == nil
}

// quotedParamText returns the text between the double quotes of a param value,
// with placeholders for the escaped characters. It fails when value is not in
// double quotes or has an escape that the child reads as it is.
func quotedParamText(value string) (string, *placeholders, error) {
	if !strings.HasPrefix(value, `"`) {
		return "", nil, strconv.ErrSyntax
	}
	var text strings.Builder
	escaped := newPlaceholders()
	for rest := value[1 : len(value)-1]; rest != ""; {
		if pattern := rest[:shellPatternEnd(rest)]; pattern != "" {
			plain, err := unquoteParamValue(`"` + pattern + `"`)
			if err != nil {
				return "", nil, err
			}
			// A reference that is not resolved is text after all. The mark
			// tells it from the same characters in an inserted value.
			mark := escaped.add("")
			escaped.pairs = append([]string{mark + pattern, plain}, escaped.pairs...)
			text.WriteString(mark + pattern)
			rest = rest[len(pattern):]
			continue
		}
		if rest[0] != '\\' {
			text.WriteByte(rest[0])
			rest = rest[1:]
			continue
		}
		_, _, tail, err := strconv.UnquoteChar(rest, '"')
		if err != nil {
			return "", nil, err
		}
		plain, err := strconv.Unquote(`"` + rest[:len(rest)-len(tail)] + `"`)
		if err != nil {
			return "", nil, err
		}
		text.WriteString(escaped.add(plain))
		rest = tail
	}
	return text.String(), escaped, nil
}

var (
	// referenceOperator matches the start of a reference with an operator.
	referenceOperator = regexp.MustCompile(`^\$\{\w+(?:\.\w+)*[-+?=:%#/]`)
	// shellPatternOperator matches the start of a reference with a shell
	// operator that takes a pattern.
	shellPatternOperator = regexp.MustCompile(`^\$\{\w+(?:[#%]|//?)`)
	// pathReference matches a reference with a path, the only one that
	// resolves within the pattern of another, as in ${FILE%.${build.ext}}.
	pathReference = regexp.MustCompile(`^\$\{\w+\.[^}]+\}`)
)

// shellPatternEnd returns where the pattern ends in a reference that text
// starts with, as ${FILE##*\\} and ${NAME/\"/_}. It is 0 when text starts with
// something else or the reference has no end.
func shellPatternEnd(text string) int {
	operator := shellPatternOperator.FindString(text)
	if operator == "" {
		return 0
	}
	end := 0
	for i := len(operator); i < len(text); i++ {
		switch text[i] {
		case '$':
			i += max(0, len(pathReference.FindString(text[i:]))-1)
		case '/':
			if end == 0 && strings.HasSuffix(operator, "/") {
				end = i
			}
		case '}':
			if end == 0 {
				end = i
			}
			return end
		}
	}
	return 0
}

// placeholders stand in for text while references are resolved.
//
// A placeholder starts and ends with a control character. That ends a $NAME
// before it, is part of no name, quote, or shell operator, and, being ASCII, is
// safe in a shell pattern, where some other characters are not. The random key
// between them keeps a placeholder apart from the text of the params and from
// any value.
type placeholders struct {
	key   string
	pairs []string // placeholder and text, as strings.NewReplacer takes them
}

func newPlaceholders() *placeholders {
	return &placeholders{key: rand.Text()}
}

// add returns a new placeholder that stands in for text.
func (p *placeholders) add(text string) string {
	placeholder := fmt.Sprintf("\x01%s_%d\x01", p.key, len(p.pairs)/2)
	p.pairs = append(p.pairs, placeholder, text)
	return placeholder
}

func (p *placeholders) restore(text string) string {
	return strings.NewReplacer(p.pairs...).Replace(text)
}
