// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

// Command init is the first process of a sandbox. It runs the commands that
// the host asks for, and carries the TCP connections of the programs in the
// sandbox to the host. Package wire describes how.
//
// Init opens every stream to the host at wire.HostSocket, or in the VM on a
// Mac at vsock port wire.HostPort. It keeps one session stream open for the
// next command, and opens another as soon as a command arrives on it. It
// ends when it cannot reach the host, which ends the sandbox.
//
// Before init starts, the sandbox has:
//
//   - wire.HostSocket, a Unix socket of the host
//   - wire.ShareRoot, where each folder or file that the host shares appears
//     under its name before the command that needs it starts
//   - /proc, /dev with /dev/net/tun and /dev/pts, and a root file system
//     that keeps its files from one start of the sandbox to the next
//
// Init writes /etc/resolv.conf, and keeps the excluded folders of each
// working directory below /.dagu/exclude. It runs as root of the sandbox.
//
// In the VM on a Mac, the kernel starts init with the argument vm from the
// initial RAM disk, and init makes what the sandbox has itself. vm.go
// describes how.
//
// "make sandbox" builds it as a static program beside dagu, and "make
// sandbox-init" for amd64 and arm64. Of the code of sandboxes, only init
// imports the TCP/IP stack of gVisor.
package main

import (
	"fmt"
	"net"
	"os"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

func main() {
	fmt.Fprintln(os.Stderr, "sandbox init:", run())
	os.Exit(1)
}

// run serves the host until the sandbox stops, and returns only when it
// fails.
func run() error {
	dial := dialHost
	var stopVM func()
	if slices.Equal(os.Args[1:], []string{vmArg}) {
		stop, err := bootVM()
		if err != nil {
			return fmt.Errorf("boot the VM: %w", err)
		}
		dial, stopVM = dialVM, stop
	}
	s := newServer(dial)
	if err := startNetwork(dial, s.listeners.refused); err != nil {
		return fmt.Errorf("start the network: %w", err)
	}
	// The stop makes the disk read-only, so it waits for the files that the
	// network writes. Otherwise init would fail, and the VM restart.
	if stopVM != nil {
		go stopVM()
	}
	return s.serve()
}

// dialHost opens a stream of a kind to the host.
func dialHost(kind wire.Kind) (net.Conn, error) {
	conn, err := net.Dial("unix", wire.HostSocket)
	if err != nil {
		return nil, err
	}
	return startStream(conn, kind)
}

// startStream writes the hello of a kind on conn, or closes conn.
func startStream(conn net.Conn, kind wire.Kind) (net.Conn, error) {
	if err := wire.WriteHello(conn, kind); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
