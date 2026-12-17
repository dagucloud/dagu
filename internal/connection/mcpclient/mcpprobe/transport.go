// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpprobe

import (
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// errOtherURL refuses a request to a URL other than the stored resource.
var errOtherURL = errors.New("the request is not to the connection's URL, and was not sent")

// Transport returns the transport of an MCP client that calls the server
// at cred.Resource with cred's values (Spec 095 Credentials). It sends a
// request only to cred.Resource itself, and refuses any other URL without
// sending it. Each request goes over HTTPS with a verified certificate, or
// over plain HTTP to an http URL of a client of WithPlainHTTP,
// directly and not through a proxy, on a connection of its own, and a
// redirect reaches the caller as it is. A dial and its TLS handshake take
// at most 30 seconds, and a response's headers at most 32 KiB; the
// request's context bounds the rest, and the caller bounds the bytes it
// reads.
func (c *Client) Transport(cred connection.StaticCredential) http.RoundTripper {
	base := c.transport(c.listRequestTimeout)
	// A tool can take long to answer. The caller's context bounds the wait.
	base.ResponseHeaderTimeout = 0
	t := &staticTransport{header: credentialHeader(cred), base: base}
	if target, err := url.Parse(cred.Resource); err == nil && c.takes(target) {
		t.target = target.String()
	}
	return t
}

// staticTransport adds a static credential's values to each request to
// its target, and sends no other.
type staticTransport struct {
	// target is the only URL that receives the values; empty refuses
	// every request.
	target string
	header http.Header
	base   *http.Transport
}

func (t *staticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.target == "" || req.URL.String() != t.target || (req.Host != "" && req.Host != req.URL.Host) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errOtherURL
	}
	req = req.Clone(req.Context())
	for name, values := range t.header {
		req.Header[name] = slices.Clone(values)
	}
	return t.base.RoundTrip(req)
}
