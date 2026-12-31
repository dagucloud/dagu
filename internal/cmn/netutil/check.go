// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// NewCheckClient returns a client for requests that check how a server
// answers. It sends them through proxy, gives up on one after timeout, and
// returns a redirect as the response instead of following it. With
// skipTLSVerify, it accepts any certificate. CloseIdleConnections releases
// its connections.
func NewCheckClient(proxy func(*http.Request) (*url.URL, error), timeout time.Duration, skipTLSVerify bool) *http.Client {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.Proxy = proxy
	if skipTLSVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ProxyHost returns the host and port of the proxy that proxy chooses for
// req, without its credentials, or "" for none.
func ProxyHost(proxy func(*http.Request) (*url.URL, error), req *http.Request) string {
	proxyURL, err := proxy(req)
	if err != nil || proxyURL == nil {
		return ""
	}
	return proxyURL.Host
}

// RequestError describes err, the error of a request or a connection that got
// no response, without text that may carry a token. *url.Error adds the full
// URL, and net/http quotes text from the server in some errors (a Location
// header it can't parse, a malformed status line). So only errors whose text
// holds at most a host and port are described.
func RequestError(err error) string {
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		return withoutSource(opErr).Error()
	}
	if tlsErr, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return tlsErr.Error()
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.Timeout() {
		return urlErr.Err.Error()
	}
	for _, known := range []error{io.EOF, io.ErrUnexpectedEOF, http.ErrSchemeMismatch} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "details left out, they may contain the URL or response text"
}

// withoutSource returns a copy of opErr, and of each *net.OpError it wraps
// directly, with the local address cleared. That address holds an ephemeral
// port that changes on every request, and behind an https:// proxy the
// failing error sits inside a proxyconnect one.
func withoutSource(opErr *net.OpError) *net.OpError {
	op := *opErr
	op.Source = nil
	if inner, ok := op.Err.(*net.OpError); ok {
		op.Err = withoutSource(inner)
	}
	return &op
}
