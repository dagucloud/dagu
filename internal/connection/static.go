// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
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
	// ReplacesRejected is set while the credential follows one whose
	// server rejected it, until a listing connects it, so that the
	// connection is reported connected again then (Spec 095).
	ReplacesRejected bool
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

// ResourceOrigin returns the scheme and host of a static connection's
// resource, all that its record, a response, or an audit entry shows of
// it, or "" when the resource does not parse.
func ResourceOrigin(resource string) string {
	return urlOrigin(resource)
}

// CanonicalStaticResource returns the URL of a static connection's MCP
// server in canonical form, as CanonicalResource does: HTTPS, with its
// scheme and host in lower case, without the default port or a path of
// only "/". Unlike an OAuth connection's, its query may hold a secret,
// since it is stored encrypted. It fails with ErrInvalid for a URL that is
// not HTTPS, has user information, a fragment, an IPv6 zone, or a malformed
// escape in its query, naming its host at most.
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
	case strings.Contains(u.Hostname(), "%"):
		// A zone names an interface of one machine, which a credential
		// stored on a server and used from workers cannot rely on.
		return "", invalidf("resource: an IPv6 zone is not supported")
	case !validEscapes(u.RawQuery):
		// The query can hold a secret, so the error names none of it.
		return "", invalidf("resource of host %s has a malformed percent escape in its query", u.Host)
	}
	canonicalizeHTTPS(u)
	return u.String(), nil
}

// ValidateInlineURL checks the url of an inline entry of mcp_servers (Spec
// 090 "MCP servers"): an absolute http or https URL with no user
// information, which the gateway could not remove from what the server
// returns. An error is fixed text, with no part of the url, since any part
// can come from a secret.
func ValidateInlineURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Opaque != "" || u.Hostname() == "":
		return errors.New("url: expected an absolute URL")
	case !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https"):
		return errors.New("url: expected the scheme http or https")
	case u.User != nil:
		return errors.New("url must not have user information; send a credential in headers")
	}
	return nil
}

// ValidateInlineHeaders checks the headers of an inline entry of
// mcp_servers by the rules of the headers of a static connection, as
// ValidateStaticValues does, and returns them keyed by lower-case name. An
// error names a header, never a value.
func ValidateInlineHeaders(headers map[string]string) (map[string]string, error) {
	out, err := ValidateStaticValues(StaticValues{Headers: headers})
	if err != nil {
		// The entry is no connection record, so the error leaves out the
		// words of ErrInvalid.
		return nil, errors.New(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	}
	return out, nil
}

// validEscapes reports whether each "%" of s starts an escape of two hex
// digits. url.Parse checks the escapes of a path but not of a query.
func validEscapes(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
			return false
		}
		i += 2
	}
	return true
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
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
func (c *Connection) admitStatic(consumers []Consumer) error {
	if len(consumers) == 0 || slices.ContainsFunc(consumers, func(consumer Consumer) bool { return !isMCPServers(consumer) }) {
		names := make([]string, len(consumers))
		for i, consumer := range consumers {
			names[i] = consumer.Name
		}
		return fmt.Errorf("connection %q: %w, not %s", c.Name, ErrStaticConnection, cmp.Or(strings.Join(names, ", "), "none"))
	}
	return nil
}

// isMCPServers reports whether consumer is mcp_servers.
func isMCPServers(consumer Consumer) bool {
	return consumer.Name == ConsumerMCPServers
}
