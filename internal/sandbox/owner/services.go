// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// maxServiceConns bounds the connections of one sandbox to the services
	// of its commands that are open at once. With those that package egress
	// carries, it stays below maxStreams, so that a sandbox that holds all of
	// them still runs commands.
	maxServiceConns = 512
	// serviceTimeout bounds the wait for the port of a service stream, and
	// for the service to take the connection.
	serviceTimeout = 10 * time.Second
)

// serveService answers a service stream whose hello was read: it reads the
// port, connects to it on 127.0.0.1 when it is a service of a command that
// runs, and carries the bytes until either side or the command ends. It
// closes the stream. slots bounds the connections of the sandbox. An error is
// a stream that breaks the protocol, or a service that does not answer.
func (o *owner) serveService(stream net.Conn, slots chan struct{}) error {
	defer func() { _ = stream.Close() }()
	answers := wire.NewWriter(stream)
	refuse := func(err error) error {
		return errors.Join(err, answers.Write(wire.Answer{Err: wire.ErrUnreachable}))
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return refuse(fmt.Errorf("the sandbox has %d connections to services open, the most that it can", maxServiceConns))
	}

	if err := stream.SetReadDeadline(time.Now().Add(serviceTimeout)); err != nil {
		return err
	}
	m, err := wire.NewHostReader(stream).Read()
	if err != nil {
		return err
	}
	dial, ok := m.(wire.DialService)
	if !ok {
		return fmt.Errorf("%w: %T instead of DialService", wire.ErrProtocol, m)
	}
	if err := stream.SetReadDeadline(time.Time{}); err != nil {
		return err
	}

	command := o.commandOf(dial.Port)
	if command == nil {
		return refuse(fmt.Errorf("port %d is no service of a command that runs", dial.Port))
	}
	dialer := net.Dialer{Timeout: serviceTimeout}
	service, err := dialer.DialContext(command, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(dial.Port)))
	if err != nil {
		return refuse(err)
	}
	stop := context.AfterFunc(command, func() {
		_ = stream.Close()
		_ = service.Close()
	})
	defer stop()
	if err := answers.Write(wire.Answer{}); err != nil {
		_ = service.Close()
		return err
	}
	wire.Splice(stream, service)
	return nil
}

// commandOf returns the context of the command that runs with a service at
// port, which is done once the command ended, or nil.
func (o *owner) commandOf(port int) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	for s := range o.sessions {
		if s.starting && slices.Contains(s.services, port) {
			return s.ctx
		}
	}
	return nil
}
