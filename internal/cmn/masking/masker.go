// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package masking

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// DefaultMaskString is the default replacement string for masked values
	DefaultMaskString = "*******"
)

// SourcedEnvVars groups environment variables by their source
type SourcedEnvVars struct {
	Secrets []string // Environment variables from secrets
}

// providerTokens are the formats of provider OAuth tokens, which a step can
// print without Dagu knowing the value.
var providerTokens = []providerToken{
	{prefix: "ya29.", symbols: "._-", minBody: 20},              // Google access tokens
	{prefix: "1//", symbols: "_-", minBody: 40, inBase64: true}, // Google refresh tokens
}

// CommonTokens matches common credential formats: GitHub tokens, AWS access
// key IDs, and Slack tokens. A masker takes it as a pattern to hide tokens
// whose values are unknown.
var CommonTokens = regexp.MustCompile(
	`\bgh[pousr]_[A-Za-z0-9]{36,}\b` +
		`|\bgithub_pat_[A-Za-z0-9_]{22,}\b` +
		`|\b(?:AKIA|ASIA)[0-9A-Z]{16}\b` +
		`|\bxox[abposr]-[A-Za-z0-9-]{10,}`,
)

// Masker provides masking functionality for sensitive data. It is safe for
// concurrent use.
type Masker struct {
	// values finds the values to mask; nil when there are none. Add
	// replaces it, so a reader loads it once per text.
	values atomic.Pointer[valueTrie]
	// patterns match further text to mask, such as token formats.
	patterns []*regexp.Regexp

	// mu serializes Add.
	mu sync.Mutex
	// secrets holds the values given so far, from which Add rebuilds values.
	secrets []string
}

// providerToken is a token format: a literal prefix and a body of at least
// minBody letters, digits, and symbols.
type providerToken struct {
	prefix  string
	symbols string
	minBody int
	// inBase64 reports that base64 data can hold the prefix, so a prefix
	// right after a base64 character does not start a token.
	inBase64 bool
}

// span is a range of text to mask, from start up to end.
type span struct {
	start, end int
	// value reports that the span is a whole JSON value, so its mask is
	// written as a JSON string.
	value bool
}

// NewMasker creates a masker from sourced environment variables. Each value
// is masked as written and as it appears inside a JSON or Go string, so a
// secret that escaping rewrites is still hidden in quoted text. Line breaks at
// the end of a value are not masked, and the value is found without them.
func NewMasker(sources SourcedEnvVars) *Masker {
	values := make([]string, 0, len(sources.Secrets))
	for _, env := range sources.Secrets {
		_, val := splitEnv(env)
		values = append(values, val)
	}
	return NewValueMasker(values)
}

// NewValueMasker creates a masker that hides each of values, as NewMasker
// does for the values of environment variables, and every match of
// patterns. Empty values are ignored.
func NewValueMasker(values []string, patterns ...*regexp.Regexp) *Masker {
	m := &Masker{patterns: patterns, secrets: slices.Clone(values)}
	m.values.Store(newValueTrie(maskForms(m.secrets)))
	return m
}

// Add makes m also mask each of values, as NewValueMasker does, in every
// text masked after Add returns. Writers that already wrap m, such as a
// MaskingWriter, mask them in the text they write from then on. Empty
// values are ignored.
func (m *Masker) Add(values ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	added := false
	for _, val := range values {
		if val != "" && !slices.Contains(m.secrets, val) {
			m.secrets = append(m.secrets, val)
			added = true
		}
	}
	if added {
		m.values.Store(newValueTrie(maskForms(m.secrets)))
	}
}

// Remove makes m no longer mask values, in text masked after it returns.
func (m *Masker) Remove(values ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := slices.DeleteFunc(slices.Clone(m.secrets), func(secret string) bool { return slices.Contains(values, secret) })
	if len(kept) < len(m.secrets) {
		m.secrets = kept
		m.values.Store(newValueTrie(maskForms(m.secrets)))
	}
}

// maskForms returns the distinct forms of values to mask: each without the line
// breaks at its end, as written and as it appears inside a quoted string.
// Values with nothing else are skipped.
func maskForms(values []string) []string {
	seen := make(map[string]bool)
	forms := make([]string, 0, len(values))
	for _, val := range values {
		// A file often ends with a line break that the secret does not have,
		// and programs drop it, as $(...) in a shell does.
		val = strings.TrimRight(val, "\r\n")
		// An empty value would mask between every character.
		if val == "" {
			continue
		}
		for _, form := range quotedForms(val) {
			if !seen[form] {
				seen[form] = true
				forms = append(forms, form)
			}
		}
	}
	return forms
}

// quotedForms returns val and its spellings inside quotes, with repeats: in a
// quoted param, and in a JSON string that holds val or such a param. The JSON
// ones are escaped with and without HTML characters as \u escapes, each as
// written and as ASCII only.
func quotedForms(val string) []string {
	var forms []string
	for _, text := range append([]string{val}, paramBodies(val)...) {
		forms = append(forms, text)
		for _, escapeHTML := range []bool{false, true} {
			body := jsonStringBody(text, escapeHTML)
			forms = append(forms, body, asciiOnly(body))
		}
	}
	return forms
}

// paramBodies returns the spellings of val between the quotes of a param, which
// Dagu quotes as a Go string. spec.QuoteParamValue writes a backslash at the
// end of a param as a hex escape.
func paramBodies(val string) []string {
	quoted := strconv.Quote(val)
	body := quoted[1 : len(quoted)-1]
	if before, ok := strings.CutSuffix(body, `\\`); ok {
		return []string{body, before + `\x5c`}
	}
	return []string{body}
}

// jsonStringBody encodes val as a JSON string and returns the text between
// the quotes.
func jsonStringBody(val string, escapeHTML bool) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(escapeHTML)
	// Encoding a string cannot fail.
	_ = encoder.Encode(val)
	quoted := strings.TrimSuffix(buf.String(), "\n")
	return quoted[1 : len(quoted)-1]
}

// asciiOnly rewrites every non-ASCII rune of an escaped JSON string body as
// \uXXXX escapes, as encoders that emit ASCII only do.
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

// MaskString replaces each value and pattern match in input with the mask.
// Matches that overlap are masked as one span, so no match leaves part of
// another visible.
func (m *Masker) MaskString(input string) string {
	return m.mask(input, false)
}

// Matches reports whether a value or pattern of m appears in text, in any
// spelling that MaskString masks. Unlike a comparison with the masked text,
// it also finds a value that equals the mask.
func (m *Masker) Matches(text string) bool {
	return len(m.spans(text, false)) > 0
}

// Ranges returns the start and end offset of each part of text that MaskString
// masks, in order. No two of them overlap.
func (m *Masker) Ranges(text string) [][2]int {
	spans := m.spans(text, false)
	ranges := make([][2]int, len(spans))
	for i, s := range spans {
		ranges[i] = [2]int{s.start, s.end}
	}
	return ranges
}

// mask masks input as MaskString does, and also masks provider token
// formats when tokens is set.
func (m *Masker) mask(input string, tokens bool) string {
	return writeSpans(input, m.spans(input, tokens))
}

// spans returns the ranges of text that values or patterns match, sorted,
// with overlapping ranges joined. With tokens set, the ranges include the
// provider tokens in text.
func (m *Masker) spans(text string, tokens bool) []span {
	return m.scan(text, 0, tokens).spans
}

// scanResult is what scan finds in a text.
type scanResult struct {
	// spans are the ranges to mask, sorted, with overlapping ranges joined.
	spans []span
	// open is the offset from which text that follows could still change
	// spans: the start of a value or provider token that text ends before
	// completing. It is the length of text when nothing can.
	open int
	// token is the format of a provider token that runs to the end of text
	// from offset tokenAt, so the text that follows can continue it; nil
	// when no token does.
	token   *providerToken
	tokenAt int
}

// scan returns the ranges of text to mask, as spans does, and what text
// that follows could change. before is the byte that precedes text in a
// stream, or 0 when nothing does.
func (m *Masker) scan(text string, before byte, tokens bool) scanResult {
	r := scanResult{open: len(text)}
	if m == nil {
		return r
	}
	if values := m.values.Load(); values != nil {
		for i := range len(text) {
			if !values.starts(text[i]) {
				continue
			}
			n, open := values.longestPrefix(text[i:])
			if n > 0 {
				r.spans = append(r.spans, span{start: i, end: i + n})
			}
			if open {
				r.open = min(r.open, i)
			}
		}
	}
	for _, pattern := range m.patterns {
		for _, match := range pattern.FindAllStringIndex(text, -1) {
			r.spans = append(r.spans, span{start: match[0], end: match[1]})
		}
	}
	if tokens {
		for i := range providerTokens {
			r.addTokens(text, before, &providerTokens[i])
		}
	}
	r.spans = joinSpans(r.spans)
	return r
}

// addTokens adds to r the tokens of format token in text, which follows
// the byte before. Only a prefix where a token can start is followed into
// its body, so text is read once: a rejected prefix costs no more than the
// search for the next one.
func (r *scanResult) addTokens(text string, before byte, token *providerToken) {
	for offset := 0; ; {
		i := strings.Index(text[offset:], token.prefix)
		if i < 0 {
			break
		}
		start := offset + i
		body := start + len(token.prefix)
		end := body
		followed := !token.inBase64 || tokenStart(text, start, before)
		if followed {
			for end < len(text) && token.inBody(text[end]) {
				end++
			}
		}
		if end-body < token.minBody {
			// A body cut short by the end of text can still grow.
			if followed && end == len(text) {
				r.open = min(r.open, start)
			}
			offset = start + 1
			continue
		}
		r.spans = append(r.spans, span{start: start, end: end})
		if end == len(text) && r.token == nil {
			r.token, r.tokenAt = token, start
		}
		offset = end
	}
	// Text that ends inside the prefix can still start a token.
	for n := len(token.prefix) - 1; n > 0; n-- {
		if strings.HasSuffix(text, token.prefix[:n]) {
			r.open = min(r.open, len(text)-n)
			return
		}
	}
}

// inBody reports whether b can be part of a token body.
func (t providerToken) inBody(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' ||
		strings.IndexByte(t.symbols, b) >= 0
}

// tokenStart reports whether a token whose prefix base64 data can hold
// starts at offset start of text, which follows the byte before. A prefix
// right after a base64 or token character lies inside other text, such as
// base64 data.
func tokenStart(text string, start int, before byte) bool {
	b := before
	if start > 0 {
		b = text[start-1]
	}
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return false
	case b == '+', b == '/', b == '_', b == '-':
		return false
	default:
		return true
	}
}

// joinSpans sorts spans and joins the ones that overlap. Spans that only
// touch stay apart, each with its own mask.
func joinSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	joined := spans[:0]
	for _, s := range spans {
		if last := len(joined) - 1; last >= 0 && s.start < joined[last].end {
			joined[last].end = max(joined[last].end, s.end)
			joined[last].value = joined[last].value || s.value
			continue
		}
		joined = append(joined, s)
	}
	return joined
}

// writeSpans returns text with each of spans, which are sorted and apart,
// replaced by the mask.
func writeSpans(text string, spans []span) string {
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	last := 0
	for _, s := range spans {
		out.WriteString(text[last:s.start])
		if s.value {
			out.WriteString(`"` + DefaultMaskString + `"`)
		} else {
			out.WriteString(DefaultMaskString)
		}
		last = s.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// MaskBytes replaces sensitive values in the input bytes
func (m *Masker) MaskBytes(input []byte) []byte {
	return []byte(m.MaskString(string(input)))
}

// splitEnv splits an environment variable string of the form "KEY=value" into its key and value.
// If the input does not contain an '=', it returns two empty strings.
func splitEnv(env string) (string, string) {
	key, value, found := strings.Cut(env, "=")
	if !found {
		return "", ""
	}
	return key, value
}
