// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sock

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestNewClientInitializesReusableHTTPClient verifies the cached HTTP client setup.
func TestNewClientInitializesReusableHTTPClient(t *testing.T) {
	t.Parallel()

	client := NewClient("unix.sock")

	require.NotNil(t, client.client)
	require.Equal(t, defaultTimeout, client.client.Timeout)
	require.NotNil(t, client.client.Transport)
}

// A handler that answers later than the client's timeout fails the request
// with ErrTimeout. The timeout is cut from its default, so the test does not
// wait for it.
func TestDialTimeout(t *testing.T) {
	t.Parallel()

	f, err := os.CreateTemp("", "sock_client_test")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	srv, err := NewServer(f.Name(), func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listen := make(chan error, 1)
	go func() { _ = srv.Serve(ctx, listen) }()
	require.NoError(t, <-listen)

	client := NewClient(f.Name())
	client.client.Timeout = 100 * time.Millisecond
	_, err = client.Request(http.MethodGet, "/status")
	require.ErrorIs(t, err, ErrTimeout)
}
