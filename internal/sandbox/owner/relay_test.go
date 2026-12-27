// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// TestStreamBound checks that the owner takes no stream of init while it
// handles maxStreams, takes the next once one of them closes, does not
// count the session streams that wait for commands, and stops when the
// sandbox ends.
func TestStreamBound(t *testing.T) {
	m := &streamMachine{t: t, streams: make(chan net.Conn), done: make(chan struct{})}
	idle := make(chan net.Conn, maxStreams)
	o := &owner{log: log.New(io.Discard, "", 0)}
	ended := make(chan struct{})
	go func() {
		o.acceptStreams(m, idle, egress.New(sandbox.Network{}))
		close(ended)
	}()

	// A stream whose hello has not come holds its place.
	silent := make([]net.Conn, maxStreams)
	for i := range silent {
		silent[i] = m.open()
	}
	ours, theirs := net.Pipe()
	t.Cleanup(func() { _ = theirs.Close() })
	select {
	case m.streams <- ours:
		t.Fatal("the owner took a stream while it handled maxStreams")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, silent[0].Close())
	select {
	case m.streams <- ours:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner took no stream after one closed")
	}
	for _, conn := range silent[1:] {
		require.NoError(t, conn.Close())
	}

	// Session streams that wait for commands hold no place, so the owner
	// takes more than maxStreams of them.
	require.NoError(t, wire.WriteHello(theirs, wire.KindSession))
	for range maxStreams {
		require.NoError(t, wire.WriteHello(m.open(), wire.KindSession))
	}
	m.open()

	close(m.done)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner went on taking streams after the sandbox ended")
	}
}

// TestEndWhileClientSends checks that a client hears how its command ended
// also when init closed the stream while the client still sent to it.
func TestEndWhileClientSends(t *testing.T) {
	var sent bytes.Buffer
	w := wire.NewWriter(&sent)
	require.NoError(t, w.Write(wire.Started{Pid: 7}))
	require.NoError(t, w.Write(wire.Exit{Code: 3}))
	stream := &endedStream{sent: sent.Bytes(), refused: make(chan struct{}), closed: make(chan struct{})}
	streams := make(chan net.Conn, 1)
	streams <- stream
	client, conn := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	s := &session{conn: conn, client: wire.NewWriter(conn), end: func() {}}
	o := &owner{log: log.New(io.Discard, "", 0), sessions: map[*session]struct{}{s: {}}}
	go o.relay(s, &streamMachine{t: t, done: make(chan struct{})}, streams, nil, nil)

	require.NoError(t, client.SetDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, wire.NewWriter(client).Write(wire.CloseStdin{}))
	r := wire.NewClientReader(client)
	m, err := r.Read()
	require.NoError(t, err)
	require.Equal(t, wire.Started{Pid: 7}, m)
	m, err = r.Read()
	require.NoError(t, err)
	require.Equal(t, wire.Exit{Code: 3}, m)
}

// endedStream is a stream that init closed after it sent sent. It refuses
// each write, and gives what init sent only after the first one.
type endedStream struct {
	net.Conn
	sent            []byte
	refused, closed chan struct{}
	refuse, end     sync.Once
}

func (s *endedStream) Write([]byte) (int, error) {
	s.refuse.Do(func() { close(s.refused) })
	return 0, syscall.EPIPE
}

func (s *endedStream) Read(p []byte) (int, error) {
	<-s.refused
	// A relay that closes the stream for the refused write does it now.
	select {
	case <-s.closed:
		return 0, net.ErrClosed
	case <-time.After(50 * time.Millisecond):
	}
	if len(s.sent) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.sent)
	s.sent = s.sent[n:]
	return n, nil
}

func (s *endedStream) Close() error {
	s.end.Do(func() { close(s.closed) })
	return nil
}

// streamMachine is a sandbox whose init opens the streams of the test. Its
// methods other than Accept, Done, and FullDisk are not implemented.
type streamMachine struct {
	platform.Machine
	t       *testing.T
	streams chan net.Conn
	done    chan struct{}
}

func (m *streamMachine) Accept() (net.Conn, error) {
	select {
	case conn := <-m.streams:
		return conn, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *streamMachine) Done() <-chan struct{} { return m.done }

func (m *streamMachine) FullDisk(time.Time) (string, bool) { return "", false }

// open opens a stream once the owner takes one, and returns the end of
// init.
func (m *streamMachine) open() net.Conn {
	m.t.Helper()
	ours, theirs := net.Pipe()
	m.t.Cleanup(func() { _ = theirs.Close() })
	select {
	case m.streams <- ours:
	case <-time.After(5 * time.Second):
		m.t.Fatal("the owner took no stream")
	}
	return theirs
}

// TestServiceStream checks that the owner connects a service stream only to
// a port that a running command named, and ends the connection with the
// command.
func TestServiceStream(t *testing.T) {
	service, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	go func() {
		for {
			conn, err := service.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn) }()
		}
	}()
	port := service.Addr().(*net.TCPAddr).Port
	o := &owner{log: log.New(io.Discard, "", 0), sessions: map[*session]struct{}{}}
	slots := make(chan struct{}, 1)
	// dial asks the owner for the port as init does, and returns the stream
	// with the answer. A refused stream gave its slot back by then.
	dial := func() (net.Conn, error) {
		ours, theirs := net.Pipe()
		t.Cleanup(func() { _ = theirs.Close() })
		served := make(chan struct{})
		go func() {
			defer close(served)
			_ = o.serveService(ours, slots)
		}()
		require.NoError(t, theirs.SetDeadline(time.Now().Add(5*time.Second)))
		// The owner can answer before it read the request.
		go func() { _ = wire.NewWriter(theirs).Write(wire.DialService{Port: port}) }()
		m, err := wire.NewInitReader(theirs).Read()
		require.NoError(t, err)
		answer := m.(wire.Answer)
		if answer.Err != nil {
			<-served
		}
		return theirs, answer.Err
	}

	_, err = dial()
	require.ErrorIs(t, err, wire.ErrUnreachable, "no command named the port")

	s := &session{services: []int{port}}
	s.ctx, s.end = context.WithCancel(context.Background())
	o.sessions[s] = struct{}{}
	_, err = dial()
	require.ErrorIs(t, err, wire.ErrUnreachable, "the command that named the port did not start")

	s.starting = true
	stream, err := dial()
	require.NoError(t, err)
	_, err = stream.Write([]byte("hello"))
	require.NoError(t, err)
	got := make([]byte, 5)
	_, err = io.ReadFull(stream, got)
	require.NoError(t, err)
	require.Equal(t, "hello", string(got))

	_, err = dial()
	require.ErrorIs(t, err, wire.ErrUnreachable, "the sandbox has no connection left")

	s.release()
	_, err = stream.Read(got)
	require.ErrorIs(t, err, io.EOF, "the connection outlived the command")
}
