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
	"regexp"
)

// lookupSource matches the local address in the text of a failed name lookup,
// such as "read udp 10.0.0.5:48223->10.0.0.1:53: i/o timeout".
var lookupSource = regexp.MustCompile(`\S+->`)

// checkTime matches the time of the check in the text of a certificate that
// expired or is not valid yet, such as "current time 2026-12-31T12:00:00Z is
// after 2026-12-01T00:00:00Z".
var checkTime = regexp.MustCompile(`current time \S+ is `)

// RequestError describes err, the error of a request or a connection that got
// no response, without text that may carry a token. *url.Error adds the full
// URL, and net/http quotes text from the server in some errors (a Location
// header it can't parse, a malformed status line). So only errors whose text
// holds at most a host and port are described. The same failure gives the
// same text.
func RequestError(err error) string {
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		return withoutSource(opErr).Error()
	}
	if tlsErr, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return checkTime.ReplaceAllString(tlsErr.Error(), "now is ")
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

// withoutSource returns a copy of opErr, and of each *net.OpError or
// *net.DNSError it wraps directly, with the local address cleared. That
// address holds an ephemeral port that changes on every request, and behind an
// https:// proxy the failing error sits inside a proxyconnect one.
func withoutSource(opErr *net.OpError) *net.OpError {
	op := *opErr
	op.Source = nil
	switch inner := op.Err.(type) {
	case *net.OpError:
		op.Err = withoutSource(inner)
	case *net.DNSError:
		// The resolver keeps the failed read or write only as text.
		lookup := *inner
		lookup.Err = lookupSource.ReplaceAllString(lookup.Err, "")
		op.Err = &lookup
	}
	return &op
}
