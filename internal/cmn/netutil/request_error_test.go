// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil_test

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/netutil"
	"github.com/stretchr/testify/require"
)

func TestRequestErrorClearsNestedLocalAddress(t *testing.T) {
	t.Parallel()

	newErr := func(port int) error {
		inner := &net.OpError{
			Op:     "read",
			Net:    "tcp",
			Source: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port},
			Addr:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 61431},
			Err:    errors.New("connection reset by peer"),
		}
		return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: inner}
	}

	first, second := netutil.RequestError(newErr(61432)), netutil.RequestError(newErr(61433))
	require.Equal(t, first, second)
	require.NotContains(t, first, "61432")
}

// Go's resolver keeps the failed read from the name server only as text.
func TestRequestErrorClearsLookupLocalAddress(t *testing.T) {
	t.Parallel()

	newErr := func(source string) error {
		return &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{
			Err:    "read udp " + source + "->10.0.0.1:53: read: connection refused",
			Name:   "api.example.com",
			Server: "10.0.0.1:53",
		}}
	}

	const want = "dial tcp: lookup api.example.com on 10.0.0.1:53: read udp 10.0.0.1:53: read: connection refused"
	require.Equal(t, want, netutil.RequestError(newErr("10.0.0.5:48223")))
	require.Equal(t, want, netutil.RequestError(newErr("[fe80::1%en0]:48224")))
}

// Go names the time of the check in the error of a certificate that expired.
func TestRequestErrorKeepsExpiredCertificateTheSame(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	checkAt := func(now time.Time) string {
		transport := server.Client().Transport.(*http.Transport).Clone()
		transport.TLSClientConfig.Time = func() time.Time { return now }
		client := &http.Client{Transport: transport}
		resp, err := client.Get(server.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
		return netutil.RequestError(err)
	}

	first := checkAt(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	second := checkAt(time.Date(2100, 1, 1, 0, 0, 5, 0, time.UTC))
	require.Equal(t, first, second)
	require.Contains(t, first, "certificate has expired")
	require.NotContains(t, first, "2100")
}
