// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// freeText are the keys whose string values are prose, which masking
// leaves meaning the same. Every other string is refused when it holds a
// stored value, and so is every string under a key of literals.
var (
	freeText = map[string]bool{"description": true, "title": true}
	literals = map[string]bool{"enum": true, "const": true, "default": true, "examples": true}
	// namedSchemas are the keywords whose object maps names to schemas.
	namedSchemas = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}
)

// minSecretPart is the shortest path segment or query value of a
// resource that counts as a secret on its own. A shorter one, such as
// mcp or 1, would mask or refuse every tool that holds it, and is too
// short to be a credential.
const minSecretPart = 8

// scrubber removes a static connection's stored values from what its
// server lists (Spec 095 Credentials).
type scrubber struct {
	// parts match anywhere: the values, and each path segment and query
	// value of at least 8 bytes.
	parts []string
	// wholes are the resource's whole path past its host and its whole
	// query; they match where they end at a token boundary.
	wholes []string
}

// newScrubber returns a scrubber of cred's values and of its resource: the
// whole path past the host and the whole query, and each path segment and
// query value of at least 8 bytes. Each counts as written, decoded, and as
// JSON escapes either.
func newScrubber(cred connection.StaticCredential) *scrubber {
	var parts, wholes []string
	// HTTP sends a value without its outer spaces and tabs, so a server
	// can echo that form.
	for _, v := range append([]string{cred.Token}, slices.Collect(maps.Values(cred.Headers))...) {
		parts = append(parts, v, textproto.TrimString(v))
	}
	decodedForms := func(raw string, unescape func(string) (string, error)) []string {
		if decoded, err := unescape(raw); err == nil && decoded != raw {
			return []string{raw, decoded}
		}
		return []string{raw}
	}
	if u, err := url.Parse(cred.Resource); err == nil {
		if path := u.EscapedPath(); strings.Trim(path, "/") != "" {
			wholes = append(wholes, decodedForms(path, url.PathUnescape)...)
			for segment := range strings.SplitSeq(path, "/") {
				parts = append(parts, longForms(decodedForms(segment, url.PathUnescape))...)
			}
		}
		if u.RawQuery != "" {
			wholes = append(wholes, decodedForms("?"+u.RawQuery, url.QueryUnescape)...)
			// Each value counts as it is written between "&" and as
			// decoded, also where url.ParseQuery would drop its pair, such
			// as one with a ";".
			for pair := range strings.SplitSeq(u.RawQuery, "&") {
				_, value, _ := strings.Cut(pair, "=")
				parts = append(parts, longForms(decodedForms(value, url.QueryUnescape))...)
			}
		}
	}
	return &scrubber{parts: escapedForms(parts), wholes: escapedForms(wholes)}
}

// accountLabel returns the account of st, the token state of conn, with
// each stored value of the state masked: a static credential's values and
// resource, or the resource and every OAuth token.
func accountLabel(conn *connection.Connection, st *connection.TokenState) string {
	var s *scrubber
	if st.StaticCredential != nil {
		s = newScrubber(*st.StaticCredential)
	} else {
		s = newScrubber(connection.StaticCredential{Resource: conn.Resource, Token: st.RefreshToken})
		var tokens []string
		for _, token := range st.AccessTokens {
			tokens = append(tokens, token.Token, textproto.TrimString(token.Token))
		}
		s.parts = append(s.parts, escapedForms(tokens)...)
	}
	return s.mask(st.Account)
}

// longForms returns the forms of at least 8 bytes.
func longForms(forms []string) []string {
	return slices.DeleteFunc(forms, func(f string) bool { return len(f) < minSecretPart })
}

// escapedForms returns the distinct non-empty values, each as written and
// as it appears inside a JSON string: with and without HTML characters as
// \u escapes, and each of those as ASCII only.
func escapedForms(values []string) []string {
	var forms []string
	add := func(f string) {
		if f != "" && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	for _, v := range values {
		add(v)
		for _, escapeHTML := range []bool{false, true} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(escapeHTML)
			// Encoding a string cannot fail.
			_ = enc.Encode(v)
			quoted := strings.TrimSuffix(buf.String(), "\n")
			body := quoted[1 : len(quoted)-1]
			add(body)
			add(asciiOnly(body))
		}
	}
	return forms
}

// asciiOnly rewrites each non-ASCII rune of an escaped JSON string body as
// \u escapes, as encoders that emit ASCII only do.
func asciiOnly(body string) string {
	var out strings.Builder
	for _, r := range body {
		switch {
		case r < utf8.RuneSelf:
			out.WriteRune(r)
		case r > 0xFFFF:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.String()
}

// matches calls found with the range in text of each match of a part, or
// of a whole that ends at a token boundary: the end of text, or a byte
// other than a letter, a digit, or one of "-._~:". It matches on a copy
// of text in which each JSON escape "\/" reads as "/", wherever it
// stands, and reports ranges of text itself. It stops once found returns
// false. So the path /mcp matches a link to /mcp/docs but not the word
// mcp or the name mcp_search.
func (s *scrubber) matches(text string, found func(start, end int) bool) {
	scan, offsets := unescapeSlashes(text)
	original := func(at int) int {
		switch {
		case offsets == nil:
			return at
		case at == len(scan):
			return len(text)
		}
		return offsets[at]
	}
	find := func(form string, bounded bool) bool {
		for from := 0; ; {
			at := strings.Index(scan[from:], form)
			if at < 0 {
				return true
			}
			start, end := from+at, from+at+len(form)
			if (!bounded || end == len(scan) || !tokenByte(scan[end])) && !found(original(start), original(end)) {
				return false
			}
			from = start + 1
		}
	}
	for _, part := range s.parts {
		if !find(part, false) {
			return
		}
	}
	for _, whole := range s.wholes {
		if !find(whole, true) {
			return
		}
	}
}

// unescapeSlashes returns text with each JSON escape "\/" read as "/", and
// for each byte of the copy the offset in text of the byte it comes from.
// An escaped backslash stays as it is, so "\\/" keeps its "/". It returns
// text and no offsets when text has no "\/".
func unescapeSlashes(text string) (string, []int) {
	if !strings.Contains(text, `\/`) {
		return text, nil
	}
	var scan strings.Builder
	offsets := make([]int, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			switch text[i+1] {
			case '/':
				scan.WriteByte('/')
				offsets = append(offsets, i)
				i++
				continue
			case '\\':
				scan.WriteString(`\\`)
				offsets = append(offsets, i, i+1)
				i++
				continue
			}
		}
		scan.WriteByte(text[i])
		offsets = append(offsets, i)
	}
	return scan.String(), offsets
}

// holds reports whether text holds a stored value. It stops at the first
// match.
func (s *scrubber) holds(text string) bool {
	held := false
	s.matches(text, func(int, int) bool {
		held = true
		return false
	})
	return held
}

// mask returns text with each run of overlapping or adjacent matches
// replaced by one mask. It keeps, for each byte, the furthest end of a
// match that starts there, so its memory grows with text alone.
func (s *scrubber) mask(text string) string {
	var ends []int
	s.matches(text, func(start, end int) bool {
		if ends == nil {
			ends = make([]int, len(text))
		}
		ends[start] = max(ends[start], end)
		return true
	})
	if ends == nil {
		return text
	}
	var out strings.Builder
	// until is the end of the mask written last, or -1.
	until := -1
	for i := range len(text) {
		switch end := ends[i]; {
		case i < until, i == until && end > i:
			until = max(until, end)
		case end > i:
			out.WriteString(masking.DefaultMaskString)
			until = end
		default:
			out.WriteByte(text[i])
		}
	}
	return out.String()
}

// tokenByte reports whether c continues a token: a letter, a digit, or one
// of "-._~:". Any other byte, such as "/", bounds one.
func tokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~:", c) >= 0
}

// tool returns wire with the stored values masked in its description and
// in the free text of its schema and annotations, or fails with
// catalog_unsafe when one is anywhere else.
func (s *scrubber) tool(wire wireTool) (connection.Tool, error) {
	if s.holds(wire.Name) {
		return connection.Tool{}, errCatalogUnsafe
	}
	schema, err := s.scrubJSON(wire.InputSchema)
	if err != nil {
		return connection.Tool{}, err
	}
	annotations, err := s.scrubJSON(wire.Annotations)
	if err != nil {
		return connection.Tool{}, err
	}
	return connection.Tool{
		Name:        wire.Name,
		Description: s.mask(wire.Description),
		InputSchema: schema,
		Annotations: annotations,
	}, nil
}

// scrubJSON returns raw with the stored values masked in its free text. Keys,
// and every other string, such as one under enum, const, pattern, $ref,
// $id, default, or examples, are refused when they hold a stored value.
func (s *scrubber) scrubJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, errStaticNotMCP
	}
	v, err := s.value(v, false, false)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, errStaticNotMCP
	}
	return out, nil
}

// value scrubs v, a string of free text when free is set. Under literal,
// nothing is free text. A number is never free text, so one that holds a
// stored value is refused.
func (s *scrubber) value(v any, free, literal bool) (any, error) {
	switch v := v.(type) {
	case json.Number:
		if s.holds(v.String()) {
			return nil, errCatalogUnsafe
		}
	case string:
		switch {
		case !s.holds(v):
			return v, nil
		case free && !literal:
			return s.mask(v), nil
		}
		return nil, errCatalogUnsafe
	case []any:
		for i, item := range v {
			scrubbed, err := s.value(item, false, literal)
			if err != nil {
				return nil, err
			}
			v[i] = scrubbed
		}
	case map[string]any:
		for key, item := range v {
			if s.holds(key) {
				return nil, errCatalogUnsafe
			}
			if schemas, ok := item.(map[string]any); ok && namedSchemas[key] && !literal {
				if err := s.names(schemas); err != nil {
					return nil, err
				}
				continue
			}
			scrubbed, err := s.value(item, freeText[key], literal || literals[key])
			if err != nil {
				return nil, err
			}
			v[key] = scrubbed
		}
	}
	return v, nil
}

// names scrubs schemas, a map from names to schemas, such as properties.
// Each name is refused when it holds a stored value, and is no keyword,
// so a property named default is a schema like any other.
func (s *scrubber) names(schemas map[string]any) error {
	for name, schema := range schemas {
		if s.holds(name) {
			return errCatalogUnsafe
		}
		scrubbed, err := s.value(schema, false, false)
		if err != nil {
			return err
		}
		schemas[name] = scrubbed
	}
	return nil
}

// scrubResult returns raw, JSON that a tool returned, with the stored
// values masked in every string, keys included. It fails with
// result_unsafe when a number holds a value, or when masking makes two
// keys of one object equal. Under decoded, raw was decoded before, which
// can rewrite a number, so any number fails when a value could be one.
func (s *scrubber) scrubResult(raw json.RawMessage, decoded bool) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, errStaticNotMCP
	}
	v, err := s.resultValue(v, decoded && s.numeric())
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, errStaticNotMCP
	}
	return out, nil
}

// resultValue scrubs v. Under noNumbers, any number fails.
func (s *scrubber) resultValue(v any, noNumbers bool) (any, error) {
	switch v := v.(type) {
	case json.Number:
		if noNumbers || s.holds(v.String()) {
			return nil, errResultUnsafe
		}
	case string:
		return s.mask(v), nil
	case []any:
		for i, item := range v {
			scrubbed, err := s.resultValue(item, noNumbers)
			if err != nil {
				return nil, err
			}
			v[i] = scrubbed
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			masked := s.mask(key)
			if _, taken := out[masked]; taken {
				return nil, errResultUnsafe
			}
			scrubbed, err := s.resultValue(item, noNumbers)
			if err != nil {
				return nil, err
			}
			out[masked] = scrubbed
		}
		return out, nil
	}
	return v, nil
}

// numeric reports whether a stored value could be written as a JSON
// number.
func (s *scrubber) numeric() bool {
	for _, v := range slices.Concat(s.parts, s.wholes) {
		if v != "" && strings.Trim(v, "0123456789+-.eE") == "" {
			return true
		}
	}
	return false
}
