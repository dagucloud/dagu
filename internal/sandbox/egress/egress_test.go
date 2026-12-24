// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// tcpPair returns the two ends of a TCP connection, which can close one half.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		accepted <- c
	}()
	dialed, err := net.Dial("tcp", l.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = dialed.Close() })
	other := <-accepted
	require.NotNil(t, other)
	t.Cleanup(func() { _ = other.Close() })
	return dialed, other
}

// fakeNet records what a server looks up and dials. Its resolver has the
// search domain "internal". Its dial returns one end of a connection whose
// other end is remote.
type fakeNet struct {
	mu sync.Mutex
	// names are rooted names and their addresses.
	names map[string][]netip.Addr
	// lookupErr, if set, is the error of each lookup.
	lookupErr error
	refuse    map[netip.AddrPort]bool
	looked    []string
	dialed    []netip.AddrPort
	remotes   chan net.Conn
}

func newServer(t *testing.T, network sandbox.Network, names map[string][]netip.Addr) (*Server, *fakeNet) {
	t.Helper()
	f := &fakeNet{names: names, refuse: map[netip.AddrPort]bool{}, remotes: make(chan net.Conn, 1)}
	s := New(network)
	s.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.looked = append(f.looked, host)
		if f.lookupErr != nil {
			return nil, f.lookupErr
		}
		tries := []string{host}
		if !strings.HasSuffix(host, ".") {
			// A name that is not rooted gets the search domain first.
			tries = []string{host + ".internal.", host + "."}
		}
		for _, name := range tries {
			if addrs, ok := f.names[name]; ok {
				return addrs, nil
			}
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	s.dial = func(_ context.Context, addr netip.AddrPort) (net.Conn, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.dialed = append(f.dialed, addr)
		if f.refuse[addr] {
			return nil, errors.New("connection refused")
		}
		local, remote := tcpPair(t)
		f.remotes <- remote
		return local, nil
	}
	s.hostAddrs = func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
	}
	return s, f
}

// request sends Dial on a new stream to s and returns init's end of the
// stream, the answer, and the result of Serve.
func request(t *testing.T, s *Server, host string, port int) (net.Conn, wire.Answer, <-chan error) {
	t.Helper()
	guest, hostEnd := tcpPair(t)
	served := make(chan error, 1)
	go func() { served <- s.Serve(context.Background(), hostEnd) }()
	require.NoError(t, wire.NewWriter(guest).Write(wire.Dial{Host: host, Port: port}))
	m, err := wire.NewInitReader(guest).Read()
	require.NoError(t, err)
	return guest, m.(wire.Answer), served
}

// TestServeRefusesBeforeLookup checks that a name that is refused, also one
// that "*" in sandbox.deny_network would refuse at each address, is not
// looked up, so that its lookup carries nothing out of the sandbox.
func TestServeRefusesBeforeLookup(t *testing.T) {
	t.Parallel()

	listed := sandbox.Network{Allow: destinations(t, "api.example.com")}
	denyingPublic := sandbox.Network{Open: true, Deny: destinations(t, "*")}
	for _, tc := range []struct {
		network sandbox.Network
		host    string
		want    error
	}{
		{listed, "other.example.com", sandbox.ErrNotListed},
		{listed, "my_host.example", sandbox.ErrInvalidHost},
		{denyingPublic, "secret.attacker.example", sandbox.ErrDenied},
	} {
		s, f := newServer(t, tc.network, nil)
		_, answer, served := request(t, s, tc.host, 443)
		require.ErrorIs(t, answer.Err, tc.want, tc.host)
		require.NoError(t, <-served)
		assert.Empty(t, f.looked, tc.host)
	}
}

func TestServeDialsOnlyCheckedAddresses(t *testing.T) {
	t.Parallel()

	s, f := newServer(t, sandbox.Network{Open: true}, map[string][]netip.Addr{
		"example.com.": {
			netip.MustParseAddr("127.0.0.1"),
			netip.MustParseAddr("192.0.2.10"), // this host
			netip.MustParseAddr("10.0.0.1"),
			netip.MustParseAddr("2606:4700::1"),
			netip.MustParseAddr("::ffff:1.1.1.1"),
		},
	})
	f.refuse[netip.MustParseAddrPort("[2606:4700::1]:443")] = true
	guest, answer, served := request(t, s, "EXAMPLE.com", 443)
	require.NoError(t, answer.Err)
	assert.Equal(t, []string{"example.com."}, f.looked, "the name that matched is the name that is looked up")
	assert.Equal(t, []netip.AddrPort{
		netip.MustParseAddrPort("[2606:4700::1]:443"),
		netip.MustParseAddrPort("1.1.1.1:443"),
	}, f.dialed)

	// The bytes of the connection pass both ways, and each side can close
	// its writing half and still read.
	remote := <-f.remotes
	_, err := guest.Write([]byte("request"))
	require.NoError(t, err)
	require.NoError(t, guest.(*net.TCPConn).CloseWrite())
	got, err := io.ReadAll(remote)
	require.NoError(t, err)
	assert.Equal(t, "request", string(got))
	_, err = remote.Write([]byte("response"))
	require.NoError(t, err)
	require.NoError(t, remote.Close())
	got, err = io.ReadAll(guest)
	require.NoError(t, err)
	assert.Equal(t, "response", string(got))
	require.NoError(t, <-served)
}

// TestServeIgnoresSearchDomains checks that the search domains of the host
// do not lead a name past sandbox.deny_network.
func TestServeIgnoresSearchDomains(t *testing.T) {
	t.Parallel()

	network := sandbox.Network{Open: true, Deny: destinations(t, "*.internal")}
	s, f := newServer(t, network, map[string][]netip.Addr{
		"db.internal.": {netip.MustParseAddr("1.1.1.1")},
	})
	_, answer, served := request(t, s, "db", 80)
	require.ErrorIs(t, answer.Err, sandbox.ErrNoAddress)
	require.NoError(t, <-served)
	assert.Empty(t, f.dialed)
}

func TestServeAnswers(t *testing.T) {
	t.Parallel()

	names := map[string][]netip.Addr{
		"private.example.": {netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("192.168.0.1")},
		"down.example.":    {netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("127.0.0.1")},
	}
	for _, tc := range []struct {
		host      string
		lookupErr error
		want      error
	}{
		{host: "private.example", want: sandbox.ErrPrivateAddress},
		{host: "missing.example", want: sandbox.ErrNoAddress},
		// The name may exist.
		{host: "slow.example", lookupErr: &net.DNSError{Err: "i/o timeout", IsTimeout: true}, want: wire.ErrUnreachable},
		{host: "down.example", want: wire.ErrUnreachable},
		{host: "169.254.169.254", want: sandbox.ErrHostAddress},
	} {
		s, f := newServer(t, sandbox.Network{Open: true}, names)
		f.lookupErr = tc.lookupErr
		f.refuse[netip.MustParseAddrPort("1.1.1.1:443")] = true
		_, answer, served := request(t, s, tc.host, 443)
		require.ErrorIs(t, answer.Err, tc.want, tc.host)
		require.NoError(t, <-served)
	}
}

// TestServeSharesTheTime checks that an address that drops packets leaves
// time to dial the next one.
func TestServeSharesTheTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dropping := netip.MustParseAddr("1.1.1.1")
		s, _ := newServer(t, sandbox.Network{Open: true}, map[string][]netip.Addr{
			"example.com.": {dropping, netip.MustParseAddr("8.8.8.8")},
		})
		s.dial = func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			if addr.Addr() == dropping {
				<-ctx.Done()
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			local, remote := net.Pipe()
			t.Cleanup(func() { _ = remote.Close() })
			return local, nil
		}
		guest, hostEnd := net.Pipe()
		go func() { _ = s.Serve(context.Background(), hostEnd) }()
		require.NoError(t, wire.NewWriter(guest).Write(wire.Dial{Host: "example.com", Port: 443}))
		m, err := wire.NewInitReader(guest).Read()
		require.NoError(t, err)
		assert.NoError(t, m.(wire.Answer).Err)
		require.NoError(t, guest.Close())
	})
}

// TestServeEndsWithContext checks that a done context ends a stream that
// waits for its destination.
func TestServeEndsWithContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newServer(t, sandbox.Network{Open: true}, nil)
		ctx, cancel := context.WithCancel(context.Background())
		guest, hostEnd := net.Pipe()
		served := make(chan error, 1)
		go func() { served <- s.Serve(ctx, hostEnd) }()
		synctest.Wait()
		start := time.Now()
		cancel()
		<-served
		assert.Zero(t, time.Since(start))
		_, err := guest.Read(make([]byte, 1))
		assert.ErrorIs(t, err, io.EOF, "the server closes the stream")
	})
}

func TestServeLimitsConnections(t *testing.T) {
	t.Parallel()

	s, _ := newServer(t, sandbox.Network{Open: true}, nil)
	for range maxConns {
		s.slots <- struct{}{}
	}
	guest, hostEnd := tcpPair(t)
	served := make(chan error, 1)
	go func() { served <- s.Serve(context.Background(), hostEnd) }()
	m, err := wire.NewInitReader(guest).Read()
	require.NoError(t, err)
	assert.ErrorIs(t, m.(wire.Answer).Err, wire.ErrUnreachable)
	assert.Error(t, <-served)
}

func TestServeRefusesAnotherMessage(t *testing.T) {
	t.Parallel()

	s, _ := newServer(t, sandbox.Network{Open: true}, nil)
	guest, hostEnd := tcpPair(t)
	served := make(chan error, 1)
	go func() { served <- s.Serve(context.Background(), hostEnd) }()
	require.NoError(t, wire.NewWriter(guest).Write(wire.Exit{}))
	assert.ErrorIs(t, <-served, wire.ErrProtocol)
	_, err := guest.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF, "the server closes the stream")
}

func destinations(t *testing.T, texts ...string) []sandbox.Destination {
	t.Helper()
	list := make([]sandbox.Destination, 0, len(texts))
	for _, text := range texts {
		d, err := sandbox.ParseDestination(text, sandbox.DefaultPort)
		require.NoError(t, err)
		list = append(list, d)
	}
	return list
}

// TestServeHostInternal checks that host.internal leads to the loopback
// interface of the host, 127.0.0.1 and then ::1, on a listed port only, that
// denying either address on the port denies it, and that its name is never
// looked up.
func TestServeHostInternal(t *testing.T) {
	t.Parallel()

	network := sandbox.Network{Allow: destinations(t, "*", "host.internal:5432")}
	s, f := newServer(t, network, nil)
	f.refuse[netip.MustParseAddrPort("127.0.0.1:5432")] = true
	guest, answer, served := request(t, s, "HOST.internal", 5432)
	require.NoError(t, answer.Err)
	require.NoError(t, guest.Close())
	require.NoError(t, (<-f.remotes).Close())
	require.NoError(t, <-served)
	assert.Equal(t, []netip.AddrPort{
		netip.MustParseAddrPort("127.0.0.1:5432"),
		netip.MustParseAddrPort("[::1]:5432"),
	}, f.dialed)

	for _, port := range []int{443, 6379} {
		_, answer, served = request(t, s, "host.internal", port)
		require.ErrorIs(t, answer.Err, sandbox.ErrThisHost, port)
		require.NoError(t, <-served)
	}
	assert.Empty(t, f.looked)

	for _, deny := range []string{"127.0.0.1:5432", "[::1]:5432"} {
		network.Deny = destinations(t, deny)
		s, f := newServer(t, network, nil)
		_, answer, served := request(t, s, "host.internal", 5432)
		require.ErrorIs(t, answer.Err, sandbox.ErrDenied, deny)
		require.NoError(t, <-served)
		assert.Empty(t, f.dialed, deny)
	}
}
