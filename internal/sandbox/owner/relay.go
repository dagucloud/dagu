// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/platform"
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
	// maxStreams bounds the streams of init that acceptStreams handles at
	// once, so that init cannot take all the descriptors of the owner. It
	// lies well above the connections that package egress carries for a
	// sandbox, so that a sandbox that holds all of those still runs
	// commands.
	maxStreams = 2048
)

// errLeaseEnded is the error of a command of a sandbox whose owner ended
// since the step opened it.
var errLeaseEnded = errors.New("the sandbox stopped since the step began to use it")

// session is a command that runs in the sandbox, for a client.
type session struct {
	// lease is the lease of the step whose command it is.
	lease  string
	conn   net.Conn
	client *wire.Writer
	// group is the process group of the command in the sandbox, once init
	// reported it.
	group int
	// limits wait to reach the client before the next message of init.
	limits []wire.Limit
	// early are the kills at the memory limit while the command started,
	// one of which may be of its own process group.
	early []platform.Limit
	// memory and disk are the limits of the sandbox, which the limits that
	// init reports name.
	memory, disk int64
	// releases end the shares of the command.
	releases []func()
	// services are the ports of this host at which Dagu serves the command,
	// from its start on, which starting tells. The mu of the owner guards
	// starting.
	services []int
	starting bool
	// ctx is done once the session ended, which end does.
	ctx context.Context
	end context.CancelFunc
}

// startSession shares what the command of req needs, and relays its
// session. Its replies go out within ownerwire.RequestTimeout, so that a
// client that does not read holds the loop no longer. A command waits while
// the sandbox starts or ends, and starts it again once it ended.
func (o *owner) startSession(conn net.Conn, req *ownerwire.SessionRequest) {
	_ = conn.SetWriteDeadline(time.Now().Add(ownerwire.RequestTimeout))
	fail := func(err error) {
		_ = ownerwire.WriteFrame(conn, ownerwire.Reply{Error: err.Error()})
		_ = conn.Close()
	}
	l, ok := o.leases[req.Lease]
	if !ok || o.exit != nil {
		fail(errLeaseEnded)
		return
	}
	switch {
	case o.ending():
		o.retrySession(conn, req, o.machine.Done())
		return
	case o.task != nil && (o.task.what != saving || !o.running()):
		// A save of a sandbox that ended tells first what it kept.
		o.retrySession(conn, req, o.task.done)
		return
	case !o.running():
		// The sandbox ended since the lease began. It keeps its share while
		// a step uses it.
		note := func(text string) {
			_ = conn.SetWriteDeadline(time.Now().Add(ownerwire.RequestTimeout))
			_ = ownerwire.WriteFrame(conn, ownerwire.Reply{Note: text})
		}
		err := o.beginStart(*o.record.Settings, note, func(err error) {
			if err != nil {
				fail(err)
				return
			}
			o.startSession(conn, req)
		})
		if err != nil {
			fail(err)
		}
		return
	case o.forgetting != nil:
		o.retrySession(conn, req, o.forgetting)
		return
	}
	if err := o.recordExcluded(req.Excluded); err != nil {
		fail(err)
		return
	}
	s := &session{
		lease: l.id, conn: conn, client: wire.NewWriter(conn), services: req.Services,
		memory: o.record.Settings.Memory, disk: o.record.Settings.Disk,
	}
	s.ctx, s.end = context.WithCancel(context.Background())
	shares := make([]wire.Share, 0, len(req.Shares))
	for _, sh := range req.Shares {
		share, release, err := o.share(sh)
		if err != nil {
			s.release()
			fail(err)
			return
		}
		shares = append(shares, share)
		s.releases = append(s.releases, release)
	}
	if err := ownerwire.WriteFrame(conn, ownerwire.Reply{Shares: &shares}); err != nil {
		s.release()
		_ = conn.Close()
		return
	}
	_ = conn.SetWriteDeadline(time.Time{})
	o.mu.Lock()
	o.sessions[s] = struct{}{}
	o.mu.Unlock()
	var saving <-chan struct{}
	if o.task != nil {
		saving = o.task.done
	}
	go o.relay(s, o.machine, o.streams, saving, o.atLimit)
}

// retrySession starts the session of req again once after is closed, or
// closes conn if the owner ended.
func (o *owner) retrySession(conn net.Conn, req *ownerwire.SessionRequest, after <-chan struct{}) {
	go func() {
		<-after
		if !o.do(func() { o.startSession(conn, req) }) {
			_ = conn.Close()
		}
	}()
}

// share shares the folder or file of s with the sandbox, until the returned
// release is called. It opens the path under the rule of sandbox.Folders,
// which the list of the host gets a folder into first, and the sandbox
// shares what was opened.
func (o *owner) share(s ownerwire.Share) (wire.Share, func(), error) {
	// A path that init would refuse lists nothing.
	if err := wire.CheckSharePath(s.Path); err != nil {
		return wire.Share{}, nil, fmt.Errorf("share %q: %w", s.Path, err)
	}
	file, err := sandbox.NewFolders(o.cfg.Host).Share(cmp.Or(s.Source, s.Path))
	if err != nil {
		return wire.Share{}, nil, err
	}
	defer func() { _ = file.Close() }()
	return o.machine.Share(s.Path, file, s.ReadOnly)
}

// relay carries the session s between the client and an idle session
// stream of init, which it takes once the client starts the command: init
// opens the next one only then. A save may pause the sandbox, so the wait
// for the stream counts from the end of the save that ran as the session
// began: saving is closed then, and is nil without such a save. A sandbox
// that began to end at its memory limit, once atLimit is closed, takes no
// command. What the client sends reaches init as it is. What init sends is
// read as hostile before it reaches the client, with the limits that the
// sandbox reached. The session ends with the command, or when either side
// closes.
func (o *owner) relay(s *session, m platform.Machine, streams <-chan net.Conn, saving, atLimit <-chan struct{}) {
	defer o.endSession(s)
	in := bufio.NewReader(s.conn)
	if _, err := in.Peek(1); err != nil {
		return
	}
	o.mu.Lock()
	s.starting = true
	o.mu.Unlock()
	var stream net.Conn
	var timeout <-chan time.Time
	if saving == nil {
		timeout = time.After(streamTimeout)
	}
	for stream == nil {
		select {
		case stream = <-streams:
		case <-m.Done():
			return
		case <-atLimit:
			return
		case <-saving:
			saving, timeout = nil, time.After(streamTimeout)
		case <-timeout:
			o.log.Print("init opened no session stream")
			_ = s.client.Write(wire.StartFailed{Reason: fmt.Sprintf("the sandbox did not take the command within %s", streamTimeout)})
			return
		}
	}
	defer func() { _ = stream.Close() }()
	// The command starts after this, once init reads its Start.
	since := time.Now()
	clientGone := make(chan struct{})
	go func() {
		toInit := &initWriter{w: stream}
		_, _ = io.Copy(toInit, in)
		// Init closes the stream once the command ended, also while the
		// client still sends to it. How the command ended is then still to
		// be read.
		if toInit.failed {
			return
		}
		// A client that is gone ends the command: init ends it once the
		// stream closes.
		close(clientGone)
		_ = stream.Close()
	}()
	r := wire.NewHostReader(stream)
	for {
		msg, err := r.Read()
		o.flush(s)
		if err != nil {
			select {
			case <-clientGone:
				return
			default:
			}
			if err != io.EOF {
				o.log.Printf("a session of init: %v", err)
			}
			// A stream that broke before its command ended means that the
			// sandbox ends. The client hears of it once the owner knows, so
			// that its next command waits for the next start: once the
			// sandbox ended, or began to end at its memory limit.
			select {
			case <-m.Done():
			case <-atLimit:
			case <-time.After(endTimeout):
			}
			return
		}
		if limit, ok := s.limitOf(msg); ok {
			if s.client.Write(limit) != nil {
				return
			}
			continue
		}
		if _, ok := msg.(wire.Exit); ok {
			// A write that fails at the disk limit often ends the command
			// at once, so the disk is measured as it ends. A command that
			// freed the space before it ended hears what the watch found.
			if text, full := m.FullDisk(since); full {
				_ = s.client.Write(wire.Limit{Kind: wire.LimitDisk, Text: text})
			}
		}
		if s.client.Write(msg) != nil {
			return
		}
		switch msg := msg.(type) {
		case wire.Started:
			o.started(s, msg.Pid)
		case wire.StartFailed, wire.SetupDone, wire.Exit, wire.Found:
			return
		}
	}
}

// initWriter writes to a stream of init, and records whether a write
// failed.
type initWriter struct {
	w      io.Writer
	failed bool
}

func (w *initWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.failed = err != nil
	return n, err
}

// limitOf returns what the client of s hears of a limit that init reports,
// and whether msg is one.
func (s *session) limitOf(msg wire.Message) (wire.Limit, bool) {
	switch msg := msg.(type) {
	case wire.OutOfMemory:
		killed := "a process"
		if msg.Killed > 1 {
			killed = fmt.Sprintf("%d processes", msg.Killed)
		}
		return wire.Limit{Kind: wire.LimitMemory, Text: fmt.Sprintf("the sandbox ran out of memory at its limit of %s, and its kernel killed %s of the command",
			sandbox.FormatSize(s.memory), killed), Killed: true}, true
	case wire.DiskFull:
		return wire.Limit{Kind: wire.LimitDisk, Text: fmt.Sprintf("the sandbox used nearly all of its disk of %s; a write past it fails as on a full disk", sandbox.FormatSize(s.disk))}, true
	}
	return wire.Limit{}, false
}

// started records the process group of the command of s, once the client
// heard that the command runs, and gives it the kill of its group that
// came before.
func (o *owner) started(s *session, group int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	s.group = group
	for _, l := range s.early {
		if l.Group == group {
			s.limits = append(s.limits, wire.Limit{Kind: wire.LimitMemory, Text: l.Text, Killed: true})
		}
	}
	s.early = nil
}

// endSession forgets s, ends its shares and the connections to its services,
// and closes its client. Init took the shares of the command from their paths
// before it told how the command ended; a process that still holds one does
// not delay its end.
func (o *owner) endSession(s *session) {
	o.mu.Lock()
	delete(o.sessions, s)
	o.mu.Unlock()
	s.release()
	_ = s.conn.Close()
}

// release ends the shares of the command of s, and the connections to its
// services.
func (s *session) release() {
	s.end()
	for _, release := range s.releases {
		release()
	}
	s.releases = nil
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
// kill, is how the command ended. A command that starts hears only of the
// kill of its own group.
func (o *owner) onLimit(l platform.Limit) {
	o.log.Print(l.Text)
	o.mu.Lock()
	defer o.mu.Unlock()
	killed := false
	for s := range o.sessions {
		if s.group != 0 && s.group == l.Group {
			s.limits = append(s.limits, wire.Limit{Kind: wire.LimitMemory, Text: l.Text, Killed: true})
			killed = true
		}
	}
	for s := range o.sessions {
		switch {
		case s.group == 0 && l.Group != 0:
			s.early = append(s.early, l)
		case s.group != 0 && !killed:
			s.limits = append(s.limits, wire.Limit{Kind: wire.LimitMemory, Text: l.Text, Killed: l.Ended})
		}
	}
}

// acceptStreams takes the streams that init opens until the sandbox ends:
// idle session streams for the commands to come, network streams, which
// egress serves, and service streams. It handles at most maxStreams at once,
// and takes the next once one is done: a network or service stream when its
// connection ends, and a session stream once it waits for a command or is
// closed. Init does not decide how many session streams the owner keeps: at
// most cap(streams) wait, and each other one carries a command of a client.
func (o *owner) acceptStreams(m platform.Machine, streams chan<- net.Conn, network *egress.Server) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-m.Done()
		cancel()
	}()
	slots := make(chan struct{}, maxStreams)
	serviceSlots := make(chan struct{}, maxServiceConns)
	for {
		select {
		case slots <- struct{}{}:
		case <-m.Done():
			return
		}
		conn, err := m.Accept()
		if err != nil {
			// The sandbox ends, and machineEnded logs why.
			return
		}
		go func() {
			defer func() { <-slots }()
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
				// Egress gets the stream as Accept returned it, so that
				// package net can splice it with a TCP connection.
				if err := network.Serve(ctx, conn); err != nil {
					o.log.Printf("a network stream of init: %v", err)
				}
			case wire.KindService:
				if err := o.serveService(conn, serviceSlots); err != nil {
					o.log.Printf("a service stream of init: %v", err)
				}
			case wire.KindSession:
				select {
				case streams <- conn:
				default:
					// Init keeps one idle session stream; more come from
					// programs in the sandbox.
					_ = conn.Close()
				}
			case wire.KindControl:
				// The machine takes the control stream before it serves
				// others, so this one comes from a program in the sandbox.
				_ = conn.Close()
			}
		}()
	}
}
