// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Error kinds reported in the step output and error message.
const (
	kindTool      = "tool"
	kindProtocol  = "protocol"
	kindTransport = "transport"
	kindAuth      = "auth"
	kindTimeout   = "timeout"
	kindCanceled  = "canceled"
	// kindRateLimited is HTTP 429.
	kindRateLimited = "rate_limited"
	// kindConfirmationRequired is a confirmation request from the server
	// of a call through a connection, which mcp.call declines.
	kindConfirmationRequired = "confirmation_required"
	// kindTooLarge is a call whose responses passed its byte bound, which
	// only a ToolCall sets.
	kindTooLarge = "too_large"
)

// output is the step output. Its fields are in name order, as the output
// has always printed them.
type output struct {
	Content []any `json:"content"`
	IsError bool  `json:"is_error"`
	// JSON is the tool's JSON text as it sent it, which keeps its numbers
	// and needs no decoded copy.
	JSON              json.RawMessage `json:"json"`
	Raw               any             `json:"raw,omitempty"`
	StructuredContent any             `json:"structured_content"`
}

type errorOutput struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	// Connection names the connection of an auth or confirmation_required
	// error.
	Connection string `json:"connection,omitempty"`
	// Detail is reconnect_required or insufficient_scope for an auth
	// error, and Scope the missing scope of insufficient_scope.
	Detail string `json:"detail,omitempty"`
	Scope  string `json:"scope,omitempty"`
	// RetryAfter is the Retry-After of a rate_limited error, as sent.
	RetryAfter string `json:"retry_after,omitempty"`
}

type callError struct {
	kind       string
	message    string
	connection string
	detail     string
	scope      string
	retryAfter string
}

func (e *callError) Error() string {
	return "mcp.call: " + e.kind + " error: " + e.message
}

func (e *callError) body() errorBody {
	return errorBody{
		Kind:       e.kind,
		Message:    e.message,
		Connection: e.connection,
		Detail:     e.detail,
		Scope:      e.scope,
		RetryAfter: e.retryAfter,
	}
}

// newOutput builds the step output. A non-nil files store receives the data
// of binary content items, which then carry the saved file's path.
func newOutput(res *sdk.CallToolResult, includeRaw bool, files *agentstep.ArtifactStore) (output, error) {
	out := output{
		Content:           make([]any, 0, len(res.Content)),
		StructuredContent: res.StructuredContent,
		JSON:              textJSON(res),
		IsError:           res.IsError,
	}
	var writer *binaryWriter
	if files != nil {
		writer = &binaryWriter{files: files}
	}
	for i, content := range res.Content {
		item := any(content)
		if writer != nil {
			saved, err := writer.save(i, content)
			if err != nil {
				return output{}, fmt.Errorf("mcp.call: saving binary content: %w", err)
			}
			item = saved
		}
		out.Content = append(out.Content, item)
	}
	if includeRaw {
		out.Raw = res
	}
	return out, nil
}

// textJSON returns the JSON object or array a tool returned as its only text
// item, for tools that send JSON as text instead of structured content. It is
// nil when the tool sent structured content, which already holds the result.
func textJSON(res *sdk.CallToolResult) json.RawMessage {
	if res.StructuredContent != nil {
		return nil
	}
	var texts []string
	for _, content := range res.Content {
		if text, ok := content.(*sdk.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	if len(texts) != 1 {
		return nil
	}
	text := strings.TrimSpace(texts[0])
	if text == "" || (text[0] != '{' && text[0] != '[') {
		return nil
	}
	if raw := json.RawMessage(text); json.Valid(raw) {
		return raw
	}
	return nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// redactor masks the values of credential headers and query parameters at any
// length, query values both decoded and as written, plus the credential part
// of scheme-prefixed header values such as "Bearer <token>". Other values are
// left alone so ordinary values never rewrite tool output. Secrets are applied
// longest first so a short secret cannot split a longer one.
type redactor []string

// credentialNameWords mark a header or query parameter name as carrying a
// credential.
var credentialNameWords = []string{"auth", "cookie", "key", "token", "secret", "password"}

func isCredentialName(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(credentialNameWords, func(w string) bool {
		return strings.Contains(name, w)
	})
}

func newRedactor(headers map[string]string, rawURL string) redactor {
	var r redactor
	for k, v := range headers {
		if v == "" || !isCredentialName(k) {
			continue
		}
		r = append(r, v)
		if _, rest, ok := strings.Cut(v, " "); ok && rest != "" {
			r = append(r, rest)
		}
	}
	if u, err := url.Parse(rawURL); err == nil {
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			name, raw, _ := strings.Cut(pair, "=")
			if decoded, err := url.QueryUnescape(name); err == nil {
				name = decoded
			}
			if raw == "" || !isCredentialName(name) {
				continue
			}
			r = append(r, raw)
			if decoded, err := url.QueryUnescape(raw); err == nil && decoded != raw {
				r = append(r, decoded)
			}
		}
	}
	return r.with()
}

// with returns r with values added, each a secret masked at any length.
func (r redactor) with(values ...string) redactor {
	out := slices.Clone(r)
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b))
	})
	return out
}

func (r redactor) apply(s string) string {
	for _, secret := range r {
		s = strings.ReplaceAll(s, secret, "***")
	}
	return s
}

// walk masks secrets in decoded string values only, so JSON syntax, numbers,
// booleans and keys are never altered.
func (r redactor) walk(v any) any {
	switch t := v.(type) {
	case string:
		return r.apply(t)
	case []any:
		for i := range t {
			t[i] = r.walk(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = r.walk(t[k])
		}
	}
	return v
}

// writeRedacted writes v as JSON with secrets masked in its string values
// only, as walk masks them. It encodes v once, and passes over the encoding
// token by token unless no string in it is escaped and no secret occurs in
// it, so no decoded copy of v is built. The pass also writes each string
// as writeJSON does, though v holds JSON that a tool or go-sdk encoded,
// such as a tool's JSON text, or go-sdk's text items, which escape & and <
// as six-character unicode escapes.
func writeRedacted(w io.Writer, v any, r redactor) error {
	var buf bytes.Buffer
	if err := writeJSON(&buf, v); err != nil {
		return err
	}
	if data := buf.Bytes(); !bytes.Contains(data, []byte{'\\'}) && !r.occursIn(data) {
		_, err := buf.WriteTo(w)
		return err
	}
	var out bytes.Buffer
	err := rewriteJSON(&out, buf.Bytes(), func(text string, key bool) string {
		if key {
			return text
		}
		return r.apply(text)
	})
	if err != nil {
		return err
	}
	out.WriteByte('\n')
	_, err = out.WriteTo(w)
	return err
}

// occursIn reports whether a secret occurs in data as written. In JSON with
// no escape, every string is written as it is, so this finds a secret in
// any string.
func (r redactor) occursIn(data []byte) bool {
	for _, secret := range r {
		if bytes.Contains(data, []byte(secret)) {
			return true
		}
	}
	return false
}

// rewriteJSON writes the one JSON value of data to out with each string,
// a key when key is set, replaced by what rewrite returns for it, keeping
// numbers and booleans as written.
func rewriteJSON(out *bytes.Buffer, data []byte, rewrite func(text string, key bool) string) error {
	type frame struct {
		object bool
		items  int
	}
	var stack []frame
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	// One encoder writes every scalar, as writeJSON would, into out.
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	scalar := func(v any) error {
		if err := enc.Encode(v); err != nil {
			return err
		}
		out.Truncate(out.Len() - 1)
		return nil
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		isKey := false
		if delim, ok := tok.(json.Delim); !ok || (delim != '}' && delim != ']') {
			if n := len(stack); n > 0 {
				top := &stack[n-1]
				switch {
				case top.object && top.items%2 == 1:
					out.WriteByte(':')
				case top.items > 0:
					out.WriteByte(',')
				}
				isKey = top.object && top.items%2 == 0
				top.items++
			}
		}
		switch t := tok.(type) {
		case json.Delim:
			out.WriteString(t.String())
			if t == '{' || t == '[' {
				stack = append(stack, frame{object: t == '{'})
			} else {
				stack = stack[:len(stack)-1]
			}
		case string:
			if err := scalar(rewrite(t, isKey)); err != nil {
				return err
			}
		case json.Number:
			out.WriteString(string(t))
		default:
			if err := scalar(t); err != nil {
				return err
			}
		}
	}
}
