// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// A static connection's redactor holds each secret decoded, and finds it
// in decoded views of a text rather than in spellings of the secret:
//
//	text -- as written ------------------------------.
//	     -- percent-decoded, "+" kept ----------------+--> match each secret,
//	     -- percent-decoded, "+" as a space ----------|    map the match back
//	     -- JSON-unescaped, then each of the above ---'    to bytes of text,
//	                                                       replace once
//
// Each view maps its bytes back to the bytes of the text they came from,
// so a match replaces exactly the written spelling of the secret.

const (
	// redactedText replaces a secret in a text.
	redactedText = "[redacted]"
	// minSecretPart is the decoded length from which a path segment, query
	// name, or query value of a static connection's resource is a secret on
	// its own (Spec 095).
	minSecretPart = 8
)

// StaticRedactor removes a static connection's secrets from text that its
// MCP server returned. The secrets are each value, at any length, as it is
// sent; the whole path and the whole query of the resource; and each path
// segment, query name, and query value of at least 8 bytes once decoded. A
// path part is decoded as a path, so "+" stays "+", and a query part as a
// query, so "+" is a space. A secret is recognized as written, and after
// one level of percent-decoding, in any hex case, and of JSON string
// unescaping; another transformation, such as a second level of encoding,
// is not recognized.
//
// The work of one call is linear in the length of the text for each
// secret: at most six views of the text, each scanned once per secret.
type StaticRedactor struct {
	secrets []secretPattern
}

// secretPattern is a secret and its prefix function, so that every
// occurrence, overlapping ones included, is found in one pass.
type secretPattern struct {
	text string
	// next[i] is the length of the longest proper prefix of text[:i+1]
	// that is also its suffix.
	next []int
}

// Redactor returns the redactor of c's secrets.
func (c *StaticCredential) Redactor() *StaticRedactor {
	var secrets []string
	add := func(s string) {
		if s != "" && !slices.Contains(secrets, s) {
			secrets = append(secrets, s)
		}
	}
	addPart := func(s string) {
		if len(s) >= minSecretPart {
			add(s)
		}
	}
	add(wireForm(c.Token))
	for _, value := range c.Headers {
		add(wireForm(value))
	}
	if u, err := url.Parse(c.Resource); err == nil {
		// The host is shown, so the URL is a secret from its path on. A bare
		// "/" names no secret and is in nearly every text.
		if path := u.EscapedPath(); path != "/" {
			add(pathDecode(path))
		}
		for segment := range strings.SplitSeq(u.EscapedPath(), "/") {
			addPart(pathDecode(segment))
		}
		add(queryDecode(u.RawQuery))
		// A field without "=" is a name alone, which can hold a secret too.
		for field := range strings.SplitSeq(u.RawQuery, "&") {
			name, value, _ := strings.Cut(field, "=")
			addPart(queryDecode(name))
			addPart(queryDecode(value))
		}
	}
	r := &StaticRedactor{secrets: make([]secretPattern, len(secrets))}
	for i, s := range secrets {
		r.secrets[i] = newSecretPattern(s)
	}
	return r
}

// Text returns text, such as an error, with each secret replaced. It
// looks for the secrets also after JSON string unescaping, since the text
// can hold a JSON body as the server sent it.
func (r *StaticRedactor) Text(text string) string {
	return r.redact(text, true)
}

// Value returns a value already decoded from JSON, such as a tool's name
// or a string of its schema, with each secret replaced.
func (r *StaticRedactor) Value(text string) string {
	return r.redact(text, false)
}

func (r *StaticRedactor) redact(text string, unescapeJSON bool) string {
	if r == nil || len(r.secrets) == 0 || text == "" {
		return text
	}
	bases := []view{identityView(text)}
	if unescapeJSON && strings.IndexByte(text, '\\') >= 0 {
		bases = append(bases, jsonView(text))
	}
	// cover counts, at each byte of text, the matches that start there,
	// less those that end there; a byte is covered while the sum is above
	// zero.
	var cover []int
	for _, base := range bases {
		for _, v := range []view{base, percentView(base, false), percentView(base, true)} {
			for _, secret := range r.secrets {
				secret.each(v.text, func(i, j int) {
					if cover == nil {
						cover = make([]int, len(text)+1)
					}
					cover[v.starts[i]]++
					cover[v.starts[j]]--
				})
			}
		}
	}
	if cover == nil {
		return text
	}
	var b strings.Builder
	depth, inside := 0, false
	for i := 0; i < len(text); i++ {
		depth += cover[i]
		if depth > 0 {
			// Overlapping and adjacent matches give one marker.
			if !inside {
				b.WriteString(redactedText)
				inside = true
			}
			continue
		}
		inside = false
		b.WriteByte(text[i])
	}
	return b.String()
}

// view is a text derived from a raw text. starts[i] is the offset in the
// raw text of the bytes that view byte i came from, and starts[len(text)]
// is the raw text's length, so view bytes [i, j) came from raw bytes
// [starts[i], starts[j]).
type view struct {
	text   string
	starts []int
}

func identityView(raw string) view {
	starts := make([]int, len(raw)+1)
	for i := range starts {
		starts[i] = i
	}
	return view{text: raw, starts: starts}
}

// percentView decodes each percent escape of base, in any hex case, and
// "+" as a space when plusSpace is set. An invalid escape stays as it is.
// It returns an empty view, which matches nothing, when it would equal
// base.
func percentView(base view, plusSpace bool) view {
	if strings.IndexByte(base.text, '%') < 0 && (!plusSpace || strings.IndexByte(base.text, '+') < 0) {
		return view{}
	}
	var b strings.Builder
	starts := make([]int, 0, len(base.text)+1)
	for i := 0; i < len(base.text); {
		c := base.text[i]
		switch {
		case c == '%' && i+2 < len(base.text) && isHex(base.text[i+1]) && isHex(base.text[i+2]):
			b.WriteByte(unhex(base.text[i+1])<<4 | unhex(base.text[i+2]))
			starts = append(starts, base.starts[i])
			i += 3
			continue
		case c == '+' && plusSpace:
			c = ' '
		}
		b.WriteByte(c)
		starts = append(starts, base.starts[i])
		i++
	}
	starts = append(starts, base.starts[len(base.text)])
	return view{text: b.String(), starts: starts}
}

// jsonView unescapes each JSON string escape of raw, wherever it is. An
// invalid escape stays as it is.
func jsonView(raw string) view {
	var b strings.Builder
	starts := make([]int, 0, len(raw)+1)
	emit := func(s string, at int) {
		b.WriteString(s)
		for range len(s) {
			starts = append(starts, at)
		}
	}
	for i := 0; i < len(raw); {
		if raw[i] == '\\' && i+1 < len(raw) {
			if s, n := jsonEscape(raw[i:]); n > 0 {
				emit(s, i)
				i += n
				continue
			}
		}
		emit(raw[i:i+1], i)
		i++
	}
	starts = append(starts, len(raw))
	return view{text: b.String(), starts: starts}
}

// jsonEscape decodes the JSON string escape that s starts with, and
// returns it with the length of the escape, or 0 when s starts with none.
func jsonEscape(s string) (string, int) {
	switch s[1] {
	case '"', '\\', '/':
		return s[1:2], 2
	case 'b':
		return "\b", 2
	case 'f':
		return "\f", 2
	case 'n':
		return "\n", 2
	case 'r':
		return "\r", 2
	case 't':
		return "\t", 2
	case 'u':
		r, ok := hex4(s[2:])
		if !ok {
			return "", 0
		}
		if utf16.IsSurrogate(r) && len(s) >= 12 && s[6] == '\\' && s[7] == 'u' {
			if low, ok := hex4(s[8:]); ok {
				if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
					return string(pair), 12
				}
			}
		}
		return string(r), 6
	}
	return "", 0
}

// hex4 reads the four hex digits that s starts with.
func hex4(s string) (rune, bool) {
	if len(s) < 4 {
		return 0, false
	}
	var r rune
	for i := range 4 {
		if !isHex(s[i]) {
			return 0, false
		}
		r = r<<4 | rune(unhex(s[i]))
	}
	return r, true
}

func newSecretPattern(s string) secretPattern {
	next := make([]int, len(s))
	for i, k := 1, 0; i < len(s); i++ {
		for k > 0 && s[i] != s[k] {
			k = next[k-1]
		}
		if s[i] == s[k] {
			k++
		}
		next[i] = k
	}
	return secretPattern{text: s, next: next}
}

// each calls fn with the bounds of every occurrence of p in text,
// overlapping ones included, in one pass over text.
func (p secretPattern) each(text string, fn func(i, j int)) {
	m, k := len(p.text), 0
	for i := 0; i < len(text); i++ {
		for k > 0 && text[i] != p.text[k] {
			k = p.next[k-1]
		}
		if text[i] == p.text[k] {
			k++
		}
		if k == m {
			fn(i+1-m, i+1)
			k = p.next[k-1]
		}
	}
}

// pathDecode decodes a path or one of its segments, keeping "+", or
// returns it as written when it holds an invalid escape.
func pathDecode(s string) string {
	if decoded, err := url.PathUnescape(s); err == nil {
		return decoded
	}
	return s
}

// queryDecode decodes a query or one of its names or values, with "+" as a
// space, or returns it as written when it holds an invalid escape.
func queryDecode(s string) string {
	if decoded, err := url.QueryUnescape(s); err == nil {
		return decoded
	}
	return s
}

// wireForm returns value as an HTTP/1.1 header carries it, without the
// spaces and tabs around it.
func wireForm(value string) string {
	return strings.Trim(value, " \t")
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	}
	return c - 'a' + 10
}
