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
// as in ${NAME:-"a b"}, are part of the reference. A placeholder stands in for
// what is not for resolve to read: a value in double quotes in the text around
// it, and an escaped character in a value. resolve may move, repeat, or drop a
// placeholder, but not change it. Only in the pattern of a shell operator, such
// as ${FILE##*\\}, does resolve get an escaped character as params has it: the
// pattern reads escapes itself, and a placeholder there would match nothing.
func MapParamValues(params string, resolve func(string) (string, error)) (string, error) {
	// The text outside the values resolves in one piece, since a token can end
	// within a reference, as in ${NAME:-a b}.
	var text strings.Builder
	values := newPlaceholders()
	for i := 0; i < len(params); {
		token, end, ok := paramTokenAt(params, i)
		if !ok {
			text.WriteByte(params[i])
			i++
			continue
		}
		text.WriteString(params[i : end-len(token.Value)])
		i = end
		valueText, escaped, err := quotedParamText(token.Value)
		if err != nil || endsInReference(text.String()) {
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
