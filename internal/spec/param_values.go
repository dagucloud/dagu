// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// MapParamValues returns params, the text of a sub-DAG's params, with resolve
// applied to each value.
//
// resolve gets each value in double quotes on its own, without the quotes, and
// what it returns is that one value, whatever characters it holds. Text outside
// double quotes can stand for several params: resolve gets it as one text, and
// what it returns is params text itself. A placeholder stands in for what is
// not for resolve to read: a value in double quotes in the text around it, and
// an escaped character in a value. resolve may move, repeat, or drop a
// placeholder, but not change it. Only in the pattern of a shell operator, such
// as ${FILE##*\\}, does resolve get an escaped character as params has it: the
// pattern reads escapes itself, and a placeholder there would match nothing.
func MapParamValues(params string, resolve func(string) (string, error)) (string, error) {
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
		if !isQuotedParamValue(token.Value) || endsInReference(text.String()) {
			text.WriteString(token.Value)
			continue
		}
		value, err := resolveQuotedParamValue(token.Value, resolve)
		if err != nil {
			return "", err
		}
		text.WriteString(values.add(QuoteParamValue(value)))
	}
	resolved, err := resolve(text.String())
	if err != nil {
		return "", err
	}
	return values.restore(resolved), nil
}

// isQuotedParamValue reports whether value is a complete string in double
// quotes.
func isQuotedParamValue(value string) bool {
	if !strings.HasPrefix(value, `"`) {
		return false
	}
	_, err := unquoteParamValue(value)
	return err == nil
}

// endsInReference reports whether text ends within a ${...}, whose quotes are
// its own, as in ${NAME:-"a b"}.
func endsInReference(text string) bool {
	start := strings.LastIndex(text, "${")
	return start >= 0 && !strings.Contains(text[start:], "}")
}

// escapedParamText matches, in the text between double quotes, an escaped
// character, or a reference with a shell operator up to the end of the pattern
// that the operator takes, as in ${FILE##*\\} or ${NAME/\"/_}.
var escapedParamText = regexp.MustCompile(
	`\$\{\w+(?:[#%][^}]*|//?(?:\\.|[^/}\\])*)` +
		`|\\(?:x[[:xdigit:]]{2}|u[[:xdigit:]]{4}|U[[:xdigit:]]{8}|[0-7]{3}|.)`)

// resolveQuotedParamValue applies resolve to a value in double quotes and
// returns the plain value.
func resolveQuotedParamValue(quoted string, resolve func(string) (string, error)) (string, error) {
	escaped := newPlaceholders()
	text := escapedParamText.ReplaceAllStringFunc(quoted[1:len(quoted)-1], func(match string) string {
		plain, err := unquoteParamValue(`"` + match + `"`)
		if err != nil || plain == match {
			return match
		}
		if strings.HasPrefix(match, "$") {
			// A reference that resolve leaves in place is text after all. The
			// mark tells it from the same characters in an inserted value.
			mark := escaped.next()
			escaped.pairs = append(escaped.pairs, mark+match, plain, mark, "")
			return mark + match
		}
		return escaped.add(plain)
	})
	resolved, err := resolve(text)
	if err != nil {
		return "", err
	}
	return escaped.restore(resolved), nil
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

// add returns the placeholder that stands in for text.
func (p *placeholders) add(text string) string {
	if i := slices.Index(p.pairs, text); i >= 0 {
		return p.pairs[i-1]
	}
	placeholder := p.next()
	p.pairs = append(p.pairs, placeholder, text)
	return placeholder
}

// next returns a placeholder that is not in use.
func (p *placeholders) next() string {
	return fmt.Sprintf("\x01%s_%d\x01", p.key, len(p.pairs)/2)
}

func (p *placeholders) restore(text string) string {
	return strings.NewReplacer(p.pairs...).Replace(text)
}
