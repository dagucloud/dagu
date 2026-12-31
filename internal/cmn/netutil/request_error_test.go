// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil_test

import (
	"errors"
	"net"
	"testing"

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
