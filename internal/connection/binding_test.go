// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

func TestBindsURL(t *testing.T) {
	t.Parallel()
	conn := &connection.Connection{
		Provider:   connection.ProviderGoogle,
		Services:   []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
		BoundHosts: []string{"api.example.com:8443", "10.0.0.1", "[2001:db8::1]"},
	}
	tests := []struct {
		url  string
		want bool
	}{
		{url: "https://gmailmcp.googleapis.com/mcp/v1", want: true},
		{url: "https://GMAILMCP.googleapis.com./mcp/v1", want: true},
		{url: "https://gmailmcp.googleapis.com:443/mcp/v1", want: true},
		{url: "https://gmail.googleapis.com/gmail/v1", want: true},
		{url: "https://api.example.com:8443/v1", want: true},
		{url: "https://10.0.0.1/v1", want: true},
		{url: "https://[2001:db8:0::1]/v1", want: true},
		{url: "http://gmailmcp.googleapis.com/mcp/v1"},
		{url: "https://gmailmcp.googleapis.com:8443/mcp/v1"},
		{url: "https://evil.gmailmcp.googleapis.com/mcp/v1"},
		{url: "https://gmailmcp.googleapis.com.evil.com/mcp/v1"},
		{url: "https://api.example.com/v1"},
		{url: "https://10.0.0.2/v1"},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(tt.url)
			require.NoError(t, err)
			assert.Equal(t, tt.want, conn.BindsURL(u))
		})
	}
}

// A mail server matches a bound host as a URL does; an entry without a
// port matches the protocol's TLS ports only.
func TestBindsMailServer(t *testing.T) {
	t.Parallel()
	conn := &connection.Connection{
		Provider:   connection.ProviderOAuth2,
		BoundHosts: []string{"imap.example.com", "smtp.example.com", "mail.example.com:2525"},
	}
	tests := []struct {
		name string
		got  bool
		want bool
	}{
		{name: "IMAPDefaultPort", got: conn.BindsIMAP("IMAP.example.com.", "993"), want: true},
		{name: "IMAPOtherPort", got: conn.BindsIMAP("imap.example.com", "143")},
		{name: "IMAPSubdomain", got: conn.BindsIMAP("evil.imap.example.com", "993")},
		{name: "SMTPImplicitTLS", got: conn.BindsSMTP("smtp.example.com", "465"), want: true},
		{name: "SMTPStartTLS", got: conn.BindsSMTP("smtp.example.com", "587"), want: true},
		{name: "SMTPOtherPort", got: conn.BindsSMTP("smtp.example.com", "25")},
		{name: "ExplicitPort", got: conn.BindsSMTP("mail.example.com", "2525"), want: true},
		{name: "ExplicitPortOnly", got: conn.BindsIMAP("mail.example.com", "993")},
		{name: "Unbound", got: conn.BindsIMAP("imap.other.com", "993")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.got)
		})
	}
}

// A model connection sends its key over http only where its preset is a
// local model, such as a keyless vLLM server, and only to a bound host; a
// bound host without a port matches the default port of the URL's scheme.
func TestBindsModelURL(t *testing.T) {
	t.Parallel()
	model := func(preset string, origins map[connection.Protocol]string) *connection.Connection {
		protocols := make(map[connection.Protocol]connection.ModelProtocol, len(origins))
		for protocol, origin := range origins {
			protocols[protocol] = connection.ModelProtocol{Origin: origin}
		}
		return &connection.Connection{Provider: connection.ProviderModel, Model: &connection.ModelSettings{Preset: preset, Protocols: protocols}}
	}
	local := model("vllm", map[connection.Protocol]string{
		connection.ProtocolOpenAIChat:        "http://gpu.internal:8000",
		connection.ProtocolAnthropicMessages: "http://gpu.example.com",
	})
	anthropic := model("anthropic", map[connection.Protocol]string{connection.ProtocolAnthropicMessages: "https://api.anthropic.com"})

	tests := []struct {
		name     string
		conn     *connection.Connection
		protocol connection.Protocol
		raw      string
		want     bool
	}{
		{name: "LocalHTTP", conn: local, protocol: connection.ProtocolOpenAIChat, raw: "http://gpu.internal:8000/v1", want: true},
		{name: "LocalHTTPDefaultPort", conn: local, protocol: connection.ProtocolAnthropicMessages, raw: "http://gpu.example.com/anthropic", want: true},
		{name: "LocalHTTPOtherPort", conn: local, protocol: connection.ProtocolAnthropicMessages, raw: "http://gpu.example.com:8080"},
		{name: "LocalOffBoundHosts", conn: local, protocol: connection.ProtocolOpenAIChat, raw: "http://other.internal:8000/v1"},
		{name: "HTTPS", conn: anthropic, protocol: connection.ProtocolAnthropicMessages, raw: "https://api.anthropic.com", want: true},
		{name: "HTTPOnHostedPreset", conn: anthropic, protocol: connection.ProtocolAnthropicMessages, raw: "http://api.anthropic.com"},
		{name: "ProtocolOffPreset", conn: anthropic, protocol: connection.ProtocolOpenAIChat, raw: "https://api.anthropic.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(tt.raw)
			require.NoError(t, err)
			assert.Equal(t, tt.want, tt.conn.BindsModelURL(tt.protocol, u))
		})
	}
}
