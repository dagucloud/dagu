// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"io"
	"net"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// helloTimeout bounds the wait for the hello of a stream of init.
	helloTimeout = 10 * time.Second
	// streamTimeout bounds the wait of a command for a session stream of
	// init.
	streamTimeout = time.Minute
	// endTimeout bounds the wait for the end of a sandbox whose stream of
	// a command broke.
	endTimeout = 5 * time.Second
)

// session is a command that runs in the sandbox, for a client.
type session struct {
	client *wire.Writer
	// group is the process group of the command in the sandbox.
	group int
	// limits wait to reach the client before the next message of init.
	limits []wire.Limit
}

// startSession shares what the command of req needs, and relays its
// session.
func (o *owner) startSession(conn net.Conn, req *sessionRequest) {
	fail := func(err error) {
		_ = writeFrame(conn, reply{Error: err.Error()})
		_ = conn.Close()
	}
	l, ok := o.leases[req.Lease]
	if !ok {
		fail(errLeaseEnded)
		return
	}
	// The sandbox may have ended since the lease began.
	if err := o.run(l, func(text string) { _ = writeFrame(conn, reply{Note: text}) }); err != nil {
		fail(err)
		return
	}
	shares := make([]wire.Share, 0, len(req.Shares))
	for _, path := range req.Shares {
		share, err := o.machine.Share(path)
		if err != nil {
			fail(err)
			return
		}
		shares = append(shares, share)
	}
	if err := writeFrame(conn, reply{Shares: &shares}); err != nil {
		_ = conn.Close()
		return
	}
	go o.relay(conn, o.machine, o.streams)
}

// relay carries the session of a command between the client and an idle
// session stream of init. What the client sends reaches init as it is. What
// init sends is read as hostile before it reaches the client, with the
// limits that the sandbox reached. The session ends with the command, or
// when either side closes.
func (o *owner) relay(client net.Conn, m machine, streams <-chan net.Conn) {
	defer func() { _ = client.Close() }()
	var stream net.Conn
	select {
	case stream = <-streams:
	case <-m.Done():
		return
	case <-time.After(streamTimeout):
		o.log.Print("init opened no session stream")
		return
	}
	defer func() { _ = stream.Close() }()
	go func() {
		// A client that is gone ends the command: init ends it once the
		// stream closes.
		_, _ = io.Copy(stream, client)
		_ = stream.Close()
	}()
	s := &session{client: wire.NewWriter(client)}
	defer func() {
		o.mu.Lock()
		delete(o.sessions, s)
		o.mu.Unlock()
	}()
	r := wire.NewHostReader(stream)
	for {
		msg, err := r.Read()
		o.flush(s)
		if err != nil {
			if err != io.EOF {
				o.log.Printf("a session of init: %v", err)
			}
			// A stream that broke before its command ended means that the
			// sandbox ends. The client hears of it once the sandbox ended,
			// so that its next command starts the sandbox again.
			select {
			case <-m.Done():
			case <-time.After(endTimeout):
			}
			return
		}
		if _, ok := msg.(wire.Exit); ok {
			// A write that fails at the disk limit often ends the command
			// at once, so the disk is measured as it ends.
			if text, full := m.FullDisk(); full {
				_ = s.client.Write(wire.Limit{Text: text})
			}
		}
		if s.client.Write(msg) != nil {
			return
		}
		switch msg := msg.(type) {
		case wire.Started:
			// The client hears of limits once its command runs.
			o.mu.Lock()
			s.group = msg.Pid
			o.sessions[s] = struct{}{}
			o.mu.Unlock()
		case wire.StartFailed, wire.Exit:
			return
		}
	}
}

// flush sends the limits that wait for the client of s.
func (o *owner) flush(s *session) {
	o.mu.Lock()
	limits := s.limits
	s.limits = nil
	o.mu.Unlock()
	for _, l := range limits {
		_ = s.client.Write(l)
	}
}

// onLimit tells the commands what Dagu does at the memory limit of the
// sandbox: the command whose process Dagu kills hears that it was killed,
// and each command hears that the sandbox ends, or which other process was
// killed. The commands hear it before what init sends next, which, after a
// kill, is how the command ended.
func (o *owner) onLimit(l limit) {
	o.log.Print(l.Text)
	o.mu.Lock()
	defer o.mu.Unlock()
	var killed []*session
	if l.Group != 0 {
		for s := range o.sessions {
			if s.group == l.Group {
				killed = append(killed, s)
			}
		}
	}
	if len(killed) > 0 {
		for _, s := range killed {
			s.limits = append(s.limits, wire.Limit{Text: l.Text, Killed: true})
		}
		return
	}
	for s := range o.sessions {
		s.limits = append(s.limits, wire.Limit{Text: l.Text, Killed: l.Ended})
	}
}

// acceptStreams takes the streams that init opens until the sandbox ends:
// idle session streams for the commands to come, and network streams,
// which egress serves.
func (o *owner) acceptStreams(m machine, streams chan<- net.Conn, network *egress.Server) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-m.Done()
		cancel()
	}()
	for {
		conn, err := m.Accept()
		if err != nil {
			return
		}
		go func() {
			_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
			kind, err := wire.ReadHello(conn)
			_ = conn.SetReadDeadline(time.Time{})
			if err != nil {
				o.log.Printf("a stream of init: %v", err)
				_ = conn.Close()
				return
			}
			switch kind {
			case wire.KindNetwork:
				if err := network.Serve(ctx, conn); err != nil {
					o.log.Printf("a network stream of init: %v", err)
				}
			case wire.KindSession:
				select {
				case streams <- conn:
				default:
					// Init keeps one idle session stream; more come from
					// programs in the sandbox.
					_ = conn.Close()
				}
			}
		}()
	}
}
