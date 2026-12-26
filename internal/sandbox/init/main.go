// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

// Command init is the first process of a sandbox. It runs the commands that
// the host asks for, and carries the TCP connections of the programs in the
// sandbox to the host. Package wire describes how.
//
// Init opens every stream to the host: in gVisor, it asks the host for each
// on the socket at wire.HostFD, and in the VM on a Mac, it opens each at
// vsock port wire.HostPort. It keeps one session stream open for the next
// command, and opens another as soon as a command arrives on it. It ends
// when it cannot reach the host, which ends the sandbox.
//
// The commands run as root of the sandbox, with the capabilities of
// commandCapabilities, and no others. Init keeps its own.
//
// In gVisor, init holds wire.HostFD and each stream so that they close on
// exec: no command inherits them. Nor does a program take a descriptor or a
// folder from init, also as root of the sandbox with Yama turned off: init
// is not dumpable, and no command has CAP_SYS_PTRACE, so the kernel of
// gVisor or of the VM does not let it trace init, open /proc/1/mem, take a
// descriptor of init with pidfd_getfd, or open one through /proc/1/fd, nor
// a folder through /proc/1/root.
//
// Before init starts, the sandbox has:
//
//   - wire.HostFD, a socket of the host, which the commands do not inherit
//   - wire.ShareRoot, where each folder or file that the host shares appears
//     under its name before the command that needs it starts
//   - /proc, /dev with /dev/net/tun and /dev/pts, and a root file system
//     that keeps its files from one start of the sandbox to the next
//
// Only init reaches wire.ShareRoot: a command sees the shares of its own
// session at their paths, as type shares describes. For that, init runs a
// copy of itself with the argument stage once, before any command. Init
// writes /etc/resolv.conf, keeps the excluded folders below /.dagu/exclude,
// and the records of the setups that ran below /.dagu/setup. It runs as
// root of the sandbox.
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
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"slices"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// hostName is the name of the sandbox, which every resolver in it finds, so
// that programs can listen at it: init's DNS answers it with loopback.
const hostName = "localhost"

func main() {
	if slices.Equal(os.Args[1:], []string{stageArg}) {
		holdStage()
		return
	}
	fmt.Fprintln(os.Stderr, "sandbox init:", run())
	os.Exit(1)
}

// run serves the host until the sandbox stops, and returns only when it
// fails.
func run() error {
	// Yama alone does not keep the programs of the sandbox from tracing
	// init, since root of the sandbox can turn it off.
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("make init not dumpable: %w", err)
	}
	var dial func(wire.Kind) (net.Conn, error)
	var guest *vm
	if slices.Equal(os.Args[1:], []string{vmArg}) {
		var err error
		guest, err = bootVM()
		if err != nil {
			return fmt.Errorf("boot the VM: %w", err)
		}
		dial = dialVM
	} else {
		h, err := openHost()
		if err != nil {
			return fmt.Errorf("take the socket of the host: %w", err)
		}
		dial = h.dial
		if err := exposeTmp(); err != nil {
			return err
		}
	}
	if err := unix.Sethostname([]byte(hostName)); err != nil {
		return fmt.Errorf("set the host name: %w", err)
	}
	s := newServer(dial)
	s.shares.answersRemovals = guest != nil
	if err := s.shares.hide(); err != nil {
		return fmt.Errorf("hide the folder of shares: %w", err)
	}
	// A stop can cut short the deletion of what init forgot, which the host
	// does not ask for again.
	go func() {
		if err := s.shares.emptyTrash(); err != nil {
			log.Printf("delete forgotten excluded folders: %v", err)
		}
	}()
	if err := confineCommands(); err != nil {
		return fmt.Errorf("keep capabilities from the commands: %w", err)
	}
	if err := startNetwork(dial, s.listeners.refused); err != nil {
		return fmt.Errorf("start the network: %w", err)
	}
	// The stop makes the disk read-only, so it waits for the files that the
	// network writes. Otherwise init would fail, and the VM restart.
	if guest != nil {
		s.limits = guest.limits
		if err := guest.serve(); err != nil {
			return err
		}
	}
	return s.serve()
}

// host asks the host for streams on the socket at wire.HostFD.
type host struct {
	// mu keeps each answer with its question.
	mu   sync.Mutex
	conn *net.UnixConn
}

// openHost takes the socket at wire.HostFD. The descriptor closes, and the
// socket stays open at another that the commands do not inherit.
func openHost() (*host, error) {
	f := os.NewFile(wire.HostFD, "host")
	conn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("descriptor %d is not a Unix socket", wire.HostFD)
	}
	return &host{conn: uc}, nil
}

// dial opens a stream of a kind to the host.
func (h *host) dial(kind wire.Kind) (net.Conn, error) {
	conn, err := h.open()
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

// open asks the host for a stream, and takes it from the answer.
func (h *host) open() (net.Conn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := h.conn.Write([]byte{0}); err != nil {
		return nil, err
	}
	// The space of oob holds one control message of one descriptor.
	oob := make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := h.conn.ReadMsgUnix(make([]byte, 1), oob)
	switch {
	case err != nil:
		return nil, err
	case n == 0:
		return nil, io.EOF
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, err
	}
	if len(msgs) != 1 {
		return nil, errNoStream
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil {
		return nil, err
	}
	if len(fds) != 1 {
		return nil, errNoStream
	}
	f := os.NewFile(uintptr(fds[0]), "stream")
	defer func() { _ = f.Close() }()
	return net.FileConn(f)
}

var errNoStream = errors.New("the answer of the host carries no stream")
