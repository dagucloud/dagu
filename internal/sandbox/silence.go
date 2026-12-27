// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// MaxSilence is how long a server that Dagu downloads an image or a build of
// an agent CLI from may send nothing before the download fails (Spec 117,
// "Images").
const MaxSilence = time.Minute

// BoundSilence returns a copy of t, or of http.DefaultTransport if t is nil,
// that speaks HTTP/1.1 only and uses a connection for one request, and whose
// requests fail once their server sent nothing for limit while Dagu waits for
// it: for the answer to a request, or for more of the answer while a read
// waits. Each byte that comes counts, so an answer that keeps coming, however
// slowly, is never cut, and time in which Dagu reads nothing, as while it
// writes what it read, does not count. The error names the address that the
// connection reached: that of the server, or of the proxy to it.
func BoundSilence(t *http.Transport, limit time.Duration) *http.Transport {
	if t == nil {
		t = defaultTransport()
	}
	t = t.Clone()
	// A connection serves one request of HTTP/1.1, so that its silence is
	// that of the request, and a request that fails for silence is not sent
	// again: the transport does that when a reused connection fails before
	// the answer. The TLS configuration of a clone offers HTTP/2, whatever
	// Protocols holds.
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.DisableKeepAlives = true
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	dial := t.DialContext
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &boundConn{Conn: conn, address: address, limit: limit}, nil
	}
	return t
}

// defaultTransport returns http.DefaultTransport, or, when a program that
// embeds Dagu replaced it with another kind, a transport that takes its
// proxy from the environment as http.DefaultTransport does.
func defaultTransport() *http.Transport {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t
	}
	return &http.Transport{Proxy: http.ProxyFromEnvironment}
}

// boundConn is a connection whose read fails once nothing came for limit
// since the read began, or since the last write, whichever is later: a
// write sends a request, whose answer is due from then on.
type boundConn struct {
	net.Conn
	address string
	limit   time.Duration
}

func (c *boundConn) Write(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func (c *boundConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(p)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		err = fmt.Errorf("%s sent nothing for %s", c.address, c.limit)
	}
	return n, err
}
