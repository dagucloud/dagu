// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ConsumerMCPServers is the consumer of RFC 026's mcp_servers, the only
// consumer that a static mcp connection serves (Spec 095).
const ConsumerMCPServers = "mcp_servers"

const (
	// maxStaticHeaders is the most headers a static connection holds.
	maxStaticHeaders = 16
	// headerAuthorization carries a static connection's token.
	headerAuthorization = "authorization"
)

// staticHeaderName is the form of a header name of a static connection.
var staticHeaderName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)

// reservedStaticHeaders are the header names that a static connection may
// not set: those the MCP transport sets itself, and the hop-by-hop headers.
var reservedStaticHeaders = []string{
	"host", "content-length", "content-type", "accept", "accept-encoding",
	"content-encoding", "mcp-session-id", "mcp-protocol-version",
	"connection", "proxy-connection", "keep-alive", "proxy-authenticate",
	"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade",
}

// ErrStaticConnection refuses a static mcp connection to every consumer
// but mcp_servers: no step, secrets entry, mail account, or token request
// receives its values.
var ErrStaticConnection = errors.New("a static mcp connection serves only mcp_servers")

// StaticCredential is what the requests of a static mcp connection carry,
// and where they go. The values and the resource are saved together, so
// each request uses the resource saved with the values it sends.
type StaticCredential struct {
	// Resource is the MCP server's URL in full. Past its host it can hold
	// a secret.
	Resource string
	// Token is sent as a bearer token, or is empty.
	Token string
	// Headers are keyed by lower-case name.
	Headers map[string]string
	// UpdatedAt is when the values were last set.
	UpdatedAt time.Time
}

// StaticValues are the token and headers of a static connection, which a
// rotation replaces as a whole.
type StaticValues struct {
	Token   string
	Headers map[string]string
}

// HasValues reports whether c holds a token or a header.
func (c *StaticCredential) HasValues() bool {
	return c != nil && (c.Token != "" || len(c.Headers) > 0)
}

// HeaderNames returns the names of c's headers, sorted.
func (c *StaticCredential) HeaderNames() []string {
	if c == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(c.Headers))
}

// Origin returns the scheme and host of c's resource, as ResourceOrigin
// does.
func (c *StaticCredential) Origin() string {
	return ResourceOrigin(c.Resource)
}

// ResourceOrigin returns the scheme and host of a static connection's
// resource, all that its record, a response, or an audit entry shows of
// it, or "" when the resource does not parse.
func ResourceOrigin(resource string) string {
	return urlOrigin(resource)
}

// SetHeaders sets c's values on h: its token as a bearer token, and each
// header.
func (c *StaticCredential) SetHeaders(h http.Header) {
	if c.Token != "" {
		h.Set(headerAuthorization, "Bearer "+c.Token)
	}
	for name, value := range c.Headers {
		h.Set(name, value)
	}
}

// Redactor returns a function that replaces in a text each of c's values
// and each part of its resource past its host, whatever its length: each
// path segment, query value, and the path and query whole. Each secret is
// replaced in every form a server can echo: as given, as sent on the wire,
// decoded and escaped for a URL, and escaped in JSON. A secret shorter than
// 8 bytes is replaced only where no letter or digit adjoins it, so that a
// part such as "t" does not replace the letter in every word; it is still
// replaced wherever it stands on its own.
func (c *StaticCredential) Redactor() func(string) string {
	var secrets []string
	add := func(s string) {
		if s != "" && !slices.Contains(secrets, s) {
			secrets = append(secrets, s)
		}
	}
	addForms := func(s string) {
		forms := []string{s, wireForm(s), url.QueryEscape(s), url.PathEscape(s)}
		if decoded, err := url.QueryUnescape(s); err == nil {
			forms = append(forms, decoded)
		}
		if decoded, err := url.PathUnescape(s); err == nil {
			forms = append(forms, decoded)
		}
		for _, form := range forms {
			add(form)
			if quoted, err := json.Marshal(form); err == nil {
				add(string(quoted[1 : len(quoted)-1]))
			}
		}
	}
	addForms(c.Token)
	for _, value := range c.Headers {
		addForms(value)
	}
	// The host is shown, so the URL is redacted from its path on.
	if u, err := url.Parse(c.Resource); err == nil {
		// A bare "/" names no secret and is in nearly every text.
		for _, part := range []string{u.RequestURI(), u.EscapedPath(), u.RawQuery} {
			if part != "/" {
				addForms(part)
			}
		}
		for segment := range strings.SplitSeq(u.EscapedPath(), "/") {
			addForms(segment)
		}
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			_, value, _ := strings.Cut(pair, "=")
			addForms(value)
		}
	}
	if len(secrets) == 0 {
		return func(text string) string { return text }
	}
	// Longer secrets go first, so none leaves a part of itself behind.
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	byFirst := make(map[byte][]string)
	for _, secret := range secrets {
		byFirst[secret[0]] = append(byFirst[secret[0]], secret)
	}
	return func(text string) string {
		var b strings.Builder
		for i := 0; i < len(text); {
			if n := matchSecret(text, i, byFirst[text[i]]); n > 0 {
				b.WriteString(redactedText)
				i += n
				continue
			}
			b.WriteByte(text[i])
			i++
		}
		return b.String()
	}
}

// minFreeSecret is the length from which a secret is replaced wherever it
// occurs, also inside a word.
const minFreeSecret = 8

// matchSecret returns the length of the first of secrets that text holds
// at i, or 0. A secret shorter than minFreeSecret matches only where no
// letter or digit adjoins it.
func matchSecret(text string, i int, secrets []string) int {
	for _, secret := range secrets {
		end := i + len(secret)
		if !strings.HasPrefix(text[i:], secret) {
			continue
		}
		if len(secret) >= minFreeSecret || ((i == 0 || !isAlnum(text[i-1])) && (end == len(text) || !isAlnum(text[end]))) {
			return len(secret)
		}
	}
	return 0
}

func isAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// wireForm returns value as an HTTP/1.1 header carries it, without the
// spaces and tabs around it.
func wireForm(value string) string {
	return strings.Trim(value, " \t")
}

// redactedText replaces a secret in a text.
const redactedText = "[redacted]"

// CanonicalStaticResource returns the URL of a static connection's MCP
// server in canonical form, as CanonicalResource does: HTTPS, with its
// scheme and host in lower case, without the default port or a path of
// only "/". Unlike an OAuth connection's, its query may hold a secret,
// since it is stored encrypted. It fails with ErrInvalid for a URL that is
// not HTTPS or has user information or a fragment, naming its host only.
func CanonicalStaticResource(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Opaque != "" || u.Hostname() == "":
		return "", invalidf("resource: expected an absolute URL")
	case !strings.EqualFold(u.Scheme, "https"):
		return "", invalidf("resource of host %s: expected the scheme https", u.Host)
	case u.User != nil:
		return "", invalidf("resource of host %s must not have user information", u.Host)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "", invalidf("resource of host %s must not have a fragment", u.Host)
	}
	canonicalizeHTTPS(u)
	return u.String(), nil
}

// ValidateStaticValues checks the values of a static connection and
// returns its headers keyed by lower-case name. A header name matches
// ^[A-Za-z][A-Za-z0-9-]{0,63}$, is not a header that the MCP transport
// sets or a hop-by-hop header, and differs from every other name by more
// than case. A header authorization is not given with a token. Each value
// is not empty, has no control character and has at most 8192 bytes. At
// most 16 headers are given. It fails with ErrInvalid; an error names a
// header, never a value.
func ValidateStaticValues(values StaticValues) (map[string]string, error) {
	if values.Token != "" {
		if err := validateValue("token", values.Token); err != nil {
			return nil, err
		}
	}
	if len(values.Headers) > maxStaticHeaders {
		return nil, invalidf("headers has %d entries, above the limit of %d", len(values.Headers), maxStaticHeaders)
	}
	headers := make(map[string]string, len(values.Headers))
	for _, name := range slices.Sorted(maps.Keys(values.Headers)) {
		if !staticHeaderName.MatchString(name) {
			return nil, invalidf("header name %q must be a letter followed by up to 63 letters, digits, and hyphens", name)
		}
		lower := strings.ToLower(name)
		switch {
		case slices.Contains(reservedStaticHeaders, lower):
			return nil, invalidf("header %q is set by Dagu or is hop-by-hop, so a connection cannot set it", lower)
		case lower == headerAuthorization && values.Token != "":
			return nil, invalidf("token is sent as the header authorization, so a connection takes token or a header authorization, not both")
		}
		if _, ok := headers[lower]; ok {
			return nil, invalidf("header %q is given twice, in names that differ only by case", lower)
		}
		if err := validateValue(fmt.Sprintf("the value of header %q", lower), values.Headers[name]); err != nil {
			return nil, err
		}
		headers[lower] = values.Headers[name]
	}
	return headers, nil
}

// validateStatic reports whether c fits the static grant: an mcp
// connection with no app, none of the fields that a token's consumers use,
// and the origin of its MCP server as its resource.
func (c *Connection) validateStatic() error {
	switch {
	case c.Provider != ProviderMCP:
		return invalidf("the %s grant is only for %s", GrantStatic, ProviderMCP)
	case c.App != "":
		return invalidf("a %s %s connection holds its own credential and has no app", GrantStatic, ProviderMCP)
	case len(c.Services) > 0, len(c.Scopes) > 0, len(c.BoundHosts) > 0:
		return invalidf("a %s %s connection has no services, scopes, or bound hosts", GrantStatic, ProviderMCP)
	case c.AllowTokenExport:
		return invalidf("a %s %s connection never exports its credential", GrantStatic, ProviderMCP)
	case c.Model != nil:
		return invalidf("model settings are set only for %s", ProviderModel)
	}
	canonical, err := CanonicalStaticResource(c.Resource)
	if err != nil {
		return err
	}
	if origin := urlOrigin(canonical); origin != c.Resource {
		return invalidf("the resource of a %s connection is the origin of its MCP server, %s", GrantStatic, origin)
	}
	return nil
}

// admitStatic reports why consumers may not use c, a static connection:
// it takes only mcp_servers, at least once.
func (c *Connection) admitStatic(consumers []string) error {
	if len(consumers) == 0 || slices.ContainsFunc(consumers, func(consumer string) bool { return consumer != ConsumerMCPServers }) {
		return fmt.Errorf("connection %q: %w, not %s", c.Name, ErrStaticConnection, cmp.Or(strings.Join(consumers, ", "), "none"))
	}
	return nil
}
