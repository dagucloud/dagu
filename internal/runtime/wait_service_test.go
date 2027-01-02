// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The transport goes on with a dial after the check that started it gives
// up, so a service that never finishes the TLS handshake must not keep one
// more connection open after each check.
func TestServiceCheckClosesHungConnections(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	open, most := 0, 0
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			open++
			most = max(most, open)
			mu.Unlock()
			go func() {
				// The hello of the client gets no answer. Reading ends once
				// the client closes the connection.
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
				mu.Lock()
				open--
				mu.Unlock()
			}()
		}
	}()

	condition := newServiceCondition(&url.URL{Scheme: "https", Host: ln.Addr().String()})
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		reason, err := condition.check(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, reason)
		cancel()
	}

	mu.Lock()
	defer mu.Unlock()
	// A connection that a check gave up on can close just after the next
	// check opens its own.
	require.LessOrEqual(t, most, 2, "connections open at once")
}

// A service whose certificate cannot be verified does not answer.
func TestServiceCheckVerifiesCertificate(t *testing.T) {
	t.Parallel()

	service := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(service.Close)
	target, err := url.Parse(service.URL)
	require.NoError(t, err)
	condition := newServiceCondition(target)

	reason, err := condition.check(context.Background())
	require.NoError(t, err)
	require.Contains(t, reason, "certificate")
}

// A request over HTTP/2 that gets no answer does not keep its connection open
// after the check.
func TestServiceCheckClosesHTTP2Connection(t *testing.T) {
	t.Parallel()

	// The check is given up once the service has the request, however long the
	// connection took.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var proto atomic.Int32
	service := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		proto.Store(int32(r.ProtoMajor))
		cancel()
		<-r.Context().Done()
	}))
	service.EnableHTTP2 = true
	closed := make(chan struct{})
	var once sync.Once
	service.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			once.Do(func() { close(closed) })
		}
	}
	service.StartTLS()
	t.Cleanup(service.Close)
	target, err := url.Parse(service.URL)
	require.NoError(t, err)
	condition := newServiceCondition(target)
	condition.transport.TLSClientConfig = service.Client().Transport.(*http.Transport).TLSClientConfig.Clone()

	reason, err := condition.check(ctx)

	require.NoError(t, err)
	require.NotEmpty(t, reason)
	require.Equal(t, int32(2), proto.Load(), "the request went over HTTP/2")
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection outlived the check")
	}
}
