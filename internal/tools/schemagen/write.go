// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schemagen

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
)

// object is a JSON object that keeps the order of its members.
type object []member

type member struct {
	key   string
	value any
}

// indentUnit is the indent of one level of the schema file.
const indentUnit = "  "

// writeJSON writes v, an object, a list, a string or a bool, in the style of
// the schema file. Down to expand levels, each member or item takes a line
// of its own, under indent; below them, a value takes one line, with spaces
// inside the braces of an object and after each colon and comma.
func writeJSON(b *strings.Builder, v any, indent string, expand int) {
	switch v := v.(type) {
	case object:
		if len(v) == 0 {
			b.WriteString("{}")
			return
		}
		open, sep, closing := "{ ", ", ", " }"
		if expand > 0 {
			open, sep, closing = "{\n"+indent+indentUnit, ",\n"+indent+indentUnit, "\n"+indent+"}"
		}
		b.WriteString(open)
		for i, m := range v {
			if i > 0 {
				b.WriteString(sep)
			}
			writeString(b, m.key)
			b.WriteString(": ")
			writeJSON(b, m.value, indent+indentUnit, expand-1)
		}
		b.WriteString(closing)
	case []string:
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		writeJSON(b, items, indent, expand)
	case []any:
		open, sep, closing := "[", ", ", "]"
		if expand > 0 && len(v) > 0 {
			open, sep, closing = "[\n"+indent+indentUnit, ",\n"+indent+indentUnit, "\n"+indent+"]"
		}
		b.WriteString(open)
		for i, item := range v {
			if i > 0 {
				b.WriteString(sep)
			}
			writeJSON(b, item, indent+indentUnit, expand-1)
		}
		b.WriteString(closing)
	case string:
		writeString(b, v)
	case bool:
		b.WriteString(strconv.FormatBool(v))
	default:
		panic(fmt.Sprintf("schemagen: no JSON form for %T", v))
	}
}

// writeString writes s as a JSON string. A rune that is a control or not
// ASCII is an escape, so the file shows each space that a pattern holds.
func writeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, high, low)
		case r < 0x20 || r > 0x7e:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// lineIndent returns the white space that starts the line of doc that holds
// offset.
func lineIndent(doc []byte, offset int) string {
	lineStart := strings.LastIndexByte(string(doc[:offset]), '\n') + 1
	end := lineStart
	for end < offset && (doc[end] == ' ' || doc[end] == '\t') {
		end++
	}
	return string(doc[lineStart:end])
}
