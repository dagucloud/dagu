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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The first address that hangs does not hold up the check: the next one is
// asked after internetFallbackDelay, and its answer is enough. The connection
// to the first address does not outlive the check.
func TestInternetCheckAsksNextAddress(t *testing.T) {
	t.Parallel()

	hung, closed := hangingAddress(t)
	condition := internetConditionOf(t, "http://"+hung, answeringServer(t, 0, http.StatusNoContent).URL)

	start := time.Now()
	reason, err := condition.check(context.Background())

	require.NoError(t, err)
	require.Empty(t, reason)
	require.GreaterOrEqual(t, time.Since(start), internetFallbackDelay)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection to the first address outlived the check")
	}
}

// An address that answers after the next one was asked still counts.
func TestInternetCheckTakesLateAnswer(t *testing.T) {
	t.Parallel()

	late := answeringServer(t, internetFallbackDelay+500*time.Millisecond, http.StatusNoContent)
	hung, _ := hangingAddress(t)
	condition := internetConditionOf(t, late.URL, "http://"+hung)

	reason, err := condition.check(context.Background())

	require.NoError(t, err)
	require.Empty(t, reason)
}

// When all addresses fail, the reason is the one of the first. A failure
// asks the next address at once, and each address gets one request.
func TestInternetCheckReasonOfFirstAddress(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	refused := ln.Addr().String()
	require.NoError(t, ln.Close())
	unavailable := answeringServer(t, 0, http.StatusServiceUnavailable)
	condition := internetConditionOf(t, "http://"+refused, unavailable.URL)

	start := time.Now()
	reason, err := condition.check(context.Background())

	require.NoError(t, err)
	require.Contains(t, reason, "dial tcp "+refused)
	require.Less(t, time.Since(start), internetFallbackDelay)
	require.Equal(t, int32(1), unavailable.requests.Load())
}

func internetConditionOf(t *testing.T, addresses ...string) internetCondition {
	t.Helper()
	var condition internetCondition
	for _, raw := range addresses {
		address, err := url.Parse(raw)
		require.NoError(t, err)
		condition.addresses = append(condition.addresses, newServiceCondition(address))
	}
	return condition
}

type countingServer struct {
	*httptest.Server
	requests atomic.Int32
}

// answeringServer answers each request with status after delay.
func answeringServer(t *testing.T, delay time.Duration, status int) *countingServer {
	t.Helper()
	s := &countingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.requests.Add(1)
		time.Sleep(delay)
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

// hangingAddress accepts one connection and never answers. closed is closed
// once the client closes the connection.
func hangingAddress(t *testing.T) (addr string, closed <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(io.Discard, conn)
		close(done)
	}()
	return ln.Addr().String(), done
}
