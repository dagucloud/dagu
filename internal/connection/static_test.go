// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

func TestCanonicalStaticResource(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://docs.example.com/mcp":                  "https://docs.example.com/mcp",
		" HTTPS://Docs.Example.COM:443/ ":               "https://docs.example.com",
		"https://docs.example.com:8443/mcp?key=s3cret":  "https://docs.example.com:8443/mcp?key=s3cret",
		"https://[::1]:9000/mcp":                        "https://[::1]:9000/mcp",
		"https://docs.example.com/t/0123456789abcdef/x": "https://docs.example.com/t/0123456789abcdef/x",
	} {
		got, err := connection.CanonicalStaticResource(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	// Each error names the host at most, never the path or query.
	for _, raw := range []string{
		"http://docs.example.com/mcp-s3cret",
		"https://user:pw@docs.example.com/mcp-s3cret",
		"https://docs.example.com/mcp-s3cret#frag",
		"/mcp-s3cret",
		"mailto:mcp-s3cret@example.com",
	} {
		_, err := connection.CanonicalStaticResource(raw)
		require.ErrorIs(t, err, connection.ErrInvalid, raw)
		assert.NotContains(t, err.Error(), "s3cret", raw)
		assert.NotContains(t, err.Error(), "pw", raw)
	}
}

func TestValidateStaticValues(t *testing.T) {
	t.Parallel()
	t.Run("Valid", func(t *testing.T) {
		t.Parallel()
		headers, err := connection.ValidateStaticValues(connection.StaticValues{
			Token:   "tok en",
			Headers: map[string]string{"X-Api-Key": "v1", "x-tenant": strings.Repeat("v", 8192)},
		})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"x-api-key": "v1", "x-tenant": strings.Repeat("v", 8192)}, headers)

		// A header authorization without a token is a custom scheme.
		headers, err = connection.ValidateStaticValues(connection.StaticValues{Headers: map[string]string{"Authorization": "Basic abc"}})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"authorization": "Basic abc"}, headers)

		headers, err = connection.ValidateStaticValues(connection.StaticValues{})
		require.NoError(t, err)
		assert.Empty(t, headers)
	})
	const secret = "s3cret-value"
	tooMany := map[string]string{}
	for i := range 17 {
		tooMany["x-h"+strings.Repeat("a", i)] = secret
	}
	tests := map[string]connection.StaticValues{
		"TokenAndAuthorization": {Token: secret, Headers: map[string]string{"authorization": secret}},
		"TokenControlCharacter": {Token: secret + "\n"},
		"TokenTooLong":          {Token: strings.Repeat("t", 8193)},
		"TooManyHeaders":        {Headers: tooMany},
		"NameStartsWithDigit":   {Headers: map[string]string{"1x": secret}},
		"NameWithUnderscore":    {Headers: map[string]string{"x_key": secret}},
		"NameTooLong":           {Headers: map[string]string{"x" + strings.Repeat("a", 64): secret}},
		"NamesDifferByCase":     {Headers: map[string]string{"X-Key": secret, "x-key": secret}},
		"EmptyValue":            {Headers: map[string]string{"x-key": ""}},
		"ValueControlCharacter": {Headers: map[string]string{"x-key": secret + "\r\nx-evil: 1"}},
		"ValueTooLong":          {Headers: map[string]string{"x-key": strings.Repeat("v", 8193)}},
		"ValueNotUTF8":          {Headers: map[string]string{"x-key": "\xff" + secret}},
	}
	for _, name := range []string{
		"Host", "content-length", "content-type", "accept", "accept-encoding", "content-encoding",
		"mcp-session-id", "Mcp-Protocol-Version", "connection", "proxy-connection", "keep-alive",
		"proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade",
	} {
		tests["Reserved/"+name] = connection.StaticValues{Headers: map[string]string{name: secret}}
	}
	for name, values := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := connection.ValidateStaticValues(values)
			require.ErrorIs(t, err, connection.ErrInvalid)
			assert.NotContains(t, err.Error(), secret, "an error never quotes a value")
		})
	}
}

func TestStaticConnectionValidate(t *testing.T) {
	t.Parallel()
	valid := func() *connection.Connection {
		return &connection.Connection{
			Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
			Resource: "https://docs.example.com", Holder: connection.HolderLocal,
		}
	}
	require.NoError(t, valid().Validate())
	for name, change := range map[string]func(*connection.Connection){
		"App": func(c *connection.Connection) { c.App = "app" },
		"Services": func(c *connection.Connection) {
			c.Services = []connection.Service{{Name: "x", Access: connection.AccessRead}}
		},
		"BoundHosts":       func(c *connection.Connection) { c.BoundHosts = []string{"docs.example.com"} },
		"AllowTokenExport": func(c *connection.Connection) { c.AllowTokenExport = true },
		"ResourcePath":     func(c *connection.Connection) { c.Resource = "https://docs.example.com/mcp" },
		"ResourceHTTP":     func(c *connection.Connection) { c.Resource = "http://docs.example.com" },
		"NoResource":       func(c *connection.Connection) { c.Resource = "" },
		"OtherProvider":    func(c *connection.Connection) { c.Provider = connection.ProviderOAuth2 },
	} {
		conn := valid()
		change(conn)
		assert.ErrorIs(t, conn.Validate(), connection.ErrInvalid, name)
	}
}

// A static connection serves only mcp_servers, and a run on a worker
// cannot use one whose MCP server is the Dagu host.
func TestAdmitStaticConnection(t *testing.T) {
	t.Parallel()
	conn := &connection.Connection{Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: "https://docs.example.com"}
	require.NoError(t, conn.Admit(context.Background(), nil, []string{connection.ConsumerMCPServers}, nil, nil))
	for _, consumers := range [][]string{nil, {"mcp.call"}, {"http.request"}, {"secret"}, {connection.ConsumerMCPServers, "mail"}, {"claude"}} {
		err := conn.Admit(context.Background(), nil, consumers, nil, nil)
		assert.ErrorIs(t, err, connection.ErrStaticConnection, "%v", consumers)
	}

	require.NoError(t, conn.AdmitOnWorker())
	for _, resource := range []string{"https://localhost:8443", "https://127.0.0.1", "https://[::1]:9000", "https://mcp.localhost"} {
		local := *conn
		local.Resource = resource
		assert.ErrorContains(t, local.AdmitOnWorker(), "a run on a worker cannot use it", resource)
	}
}

// The redactor recognizes each secret as written, and after one level of
// percent-decoding, in any hex case, with "+" kept or as a space, and of
// JSON string unescaping. Each value counts at any length, as it is sent;
// the whole path and query count; and so does each path segment, query
// name, and query value of at least 8 bytes once decoded, a path part
// decoded as a path and a query part as a query. The host is kept.
func TestStaticRedactor(t *testing.T) {
	t.Parallel()
	cred := connection.StaticCredential{
		Resource: "https://docs.example.com/t/seg%2bment/%61+%62%63/a%20bc/mcp?tenant%2bname=1&sig=val%2bue123&flag&barefield1",
		Token:    "tok-1&<x>",
		Headers:  map[string]string{"x-api-key": "  team/key  ", "x-short": "k9"},
	}
	redact := cred.Redactor()
	for name, tt := range map[string]struct{ text, want string }{
		"Token":                  {"echo tok-1&<x>.", "echo [redacted]."},
		"TokenJSON":              {`{"e":"tok-1\u0026\u003cx\u003e"}`, `{"e":"[redacted]"}`},
		"TokenURL":               {"q=tok-1%26%3Cx%3E", "q=[redacted]"},
		"HeaderSentEscaped":      {"echo team%2Fkey.", "echo [redacted]."},
		"ShortHeader":            {"id_k9_x", "id_[redacted]_x"},
		"QueryNameOtherCase":     {"tenant%2Bname", "[redacted]"},
		"QueryNameSameCase":      {"tenant%2bname", "[redacted]"},
		"QueryNameDecoded":       {"tenant+name", "[redacted]"},
		"ValueOtherCase":         {"val%2Bue123", "[redacted]"},
		"SegmentOtherCase":       {"seg%2Bment", "[redacted]"},
		"SegmentPartlyEscaped":   {"seg%2bm%65nt", "[redacted]"},
		"BareField":              {"barefield1", "[redacted]"},
		"InsideIdentifier":       {"id_tenant%2Bname_x", "id_[redacted]_x"},
		"WholePathReencoded":     {"/t/seg+ment/a+bc/a%20bc/mcp", "[redacted]"},
		"WholeQueryMixedCase":    {"tenant%2bname=1&sig=val%2Bue123&flag&barefield1", "[redacted]"},
		"FullURL":                {"https://docs.example.com/t/seg%2bment/%61+%62%63/a%20bc/mcp?tenant%2bname=1&sig=val%2bue123&flag&barefield1", "https://docs.example.com[redacted]?[redacted]"},
		"ShortSegmentAlone":      {"see a%20bc and a bc", "see a%20bc and a bc"},
		"PlusInSegmentNotSpace":  {"seg ment", "seg ment"},
		"ShortPartsInIdentifier": {"mcp_search flag t", "mcp_search flag t"},
	} {
		assert.Equal(t, tt.want, redact.Text(tt.text), name)
	}
}

// The whole path and query are recognized as Go's standard encoders spell
// them again, with "+" for a space and for itself in the path.
func TestStaticRedactorReencoded(t *testing.T) {
	t.Parallel()
	cred := connection.StaticCredential{Resource: "https://docs.example.com/a%2bb/c%20d?a=hi%20x&b=%2b"}
	assert.Equal(t, "[redacted]?[redacted]", cred.Redactor().Text("/a+b/c%20d?a=hi+x&b=%2B"))
}

// Overlapping occurrences of a secret give one marker.
func TestStaticRedactorOverlap(t *testing.T) {
	t.Parallel()
	cred := connection.StaticCredential{Token: "abcabc"}
	assert.Equal(t, "x [redacted] y", cred.Redactor().Text("x abcabcabc y"))
}

// A text at the size limit of a tool, with the most and the longest values
// that a connection holds, each almost matching everywhere, is redacted in
// time linear in its length. A matcher that went back over the text for
// each partial match would take minutes.
func TestStaticRedactorBound(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("a", 8191) + "b"
	cred := connection.StaticCredential{Token: value, Headers: map[string]string{}}
	for i := range 16 {
		cred.Headers[fmt.Sprintf("x-h%d", i)] = strings.Repeat("a", 8190-i) + "b"
	}
	text := strings.Repeat("a%61", 16<<10)
	redact := cred.Redactor()

	start := time.Now()
	got := redact.Text(text)
	assert.Equal(t, text, got)
	assert.Less(t, time.Since(start), 10*time.Second)
}
