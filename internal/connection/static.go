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

// Redactor returns a function that replaces in a text each of c's values,
// at any length, and each part of its resource past its host that can hold
// a secret: the whole path, the whole query, the whole request URI, and
// each path segment, query name, and query value of at least 8 bytes. A
// shorter segment, name, or value is not a secret on its own; it is
// replaced only within the whole path or query. Each secret is replaced
// wherever it occurs, also inside a longer word, in every form a server can
// echo it, as secretForms lists them.
func (c *StaticCredential) Redactor() func(string) string {
	var secrets []string
	add := func(s string) {
		if s != "" && !slices.Contains(secrets, s) {
			secrets = append(secrets, s)
		}
	}
	addForms := func(s string) {
		for _, form := range secretForms(s) {
			add(form)
		}
	}
	addPart := func(part string) {
		if len(part) >= minSecretPart {
			addForms(part)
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
			addPart(segment)
		}
		// A field without "=" is a name alone, which can hold a secret too.
		for field := range strings.SplitSeq(u.RawQuery, "&") {
			name, value, _ := strings.Cut(field, "=")
			addPart(name)
			addPart(value)
		}
	}
	if len(secrets) == 0 {
		return func(text string) string { return text }
	}
	// The replacer tries its pairs in order at each position, so a longer
	// secret goes first and leaves no part of itself behind.
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(secrets))
	for _, secret := range secrets {
		pairs = append(pairs, secret, redactedText)
	}
	return strings.NewReplacer(pairs...).Replace
}

// minSecretPart is the length from which a path segment, query name, or
// query value of a static connection's resource is a secret on its own.
const minSecretPart = 8

// secretForms returns every form in which a server can echo the secret s,
// whatever kind of value or URL part it is and however its percent escapes
// were written: s as given and as sent on the wire; s decoded as a path and
// as a query component; each of those escaped as a path and as a query
// component; s as given and each of those escapes, with upper- and with
// lower-case hex digits; and each of these escaped in JSON. Changing only
// the case of s's own escapes covers a whole path or query, whose
// separators a component escape would encode. An echo that mixes the cases
// of its escapes, or escapes a character that needs none, is not one of
// them.
func secretForms(s string) []string {
	texts := []string{s}
	if decoded, err := url.PathUnescape(s); err == nil {
		texts = append(texts, decoded)
	}
	if decoded, err := url.QueryUnescape(s); err == nil {
		texts = append(texts, decoded)
	}
	forms := []string{wireForm(s), hexCase(s, true), hexCase(s, false)}
	for _, text := range texts {
		forms = append(forms, text)
		for _, escaped := range []string{url.PathEscape(text), url.QueryEscape(text)} {
			forms = append(forms, hexCase(escaped, true), hexCase(escaped, false))
		}
	}
	all := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		all = append(all, form)
		if quoted, err := json.Marshal(form); err == nil {
			all = append(all, string(quoted[1:len(quoted)-1]))
		}
	}
	return all
}

// hexCase returns s with the hex digits of each percent escape in upper
// case, or in lower case when upper is false.
func hexCase(s string, upper bool) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' && isHex(b[i+1]) && isHex(b[i+2]) {
			b[i+1], b[i+2] = setCase(b[i+1], upper), setCase(b[i+2], upper)
			i += 2
		}
	}
	return string(b)
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// setCase returns the ASCII letter c in upper case, or in lower case when
// upper is false, and any other byte as it is.
func setCase(c byte, upper bool) byte {
	switch {
	case upper && 'a' <= c && c <= 'z':
		return c - ('a' - 'A')
	case !upper && 'A' <= c && c <= 'Z':
		return c + ('a' - 'A')
	}
	return c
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
