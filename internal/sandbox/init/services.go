// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"context"
	"fmt"
	"log"
	"net"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// services are the ports of 127.0.0.1 in the sandbox at which a command
// finds what Dagu serves for it on the host, such as the relay of its model:
//
//	program -> 127.0.0.1:port -> init -> service stream -> host
//
// The programs of the sandbox share its loopback interface, so those of other
// commands reach the ports too, and what listens on the host tells them apart.
type services struct {
	dial      func(wire.Kind) (net.Conn, error)
	listeners []net.Listener
	// ctx ends with the command, by end, and ends its connections.
	ctx context.Context
	end context.CancelFunc
}

// listenServices opens the ports of a command, or none when one of them is
// taken in the sandbox. dial opens a stream to the host.
func listenServices(dial func(wire.Kind) (net.Conn, error), ports []int) (*services, error) {
	s := &services{dial: dial}
	s.ctx, s.end = context.WithCancel(context.Background())
	for _, port := range ports {
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			s.close()
			return nil, fmt.Errorf("a service of Dagu for the command needs port %d of the sandbox: %w", port, err)
		}
		s.listeners = append(s.listeners, l)
		go s.accept(l, port)
	}
	return s, nil
}

// close closes the ports and their connections, if they are open. A program
// that outlives the command can hold one.
func (s *services) close() {
	s.end()
	for _, l := range s.listeners {
		_ = l.Close()
	}
}

// accept carries each connection to l to the service at port, until l closes.
func (s *services) accept(l net.Listener, port int) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			stream, err := openStream(s.dial, wire.KindService, wire.DialService{Port: port})
			if err != nil {
				log.Printf("connect to the service at port %d: %v", port, err)
				_ = conn.Close()
				return
			}
			stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
			defer stop()
			wire.Splice(conn, stream)
		}()
	}
}
