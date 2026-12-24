// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	terminalpkg "github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellHost is a host whose sandboxes open with a box that runs a fake
// shell: it echoes its input, and exits at the input "exit".
type shellHost struct {
	opened chan string // "namespace/name image" of each OpenShell
	box    *shellBox
}

func (h *shellHost) OpenShell(_ context.Context, namespace, name, image string, log io.Writer) (terminalpkg.Sandbox, error) {
	h.opened <- namespace + "/" + name + " " + image
	_, _ = fmt.Fprintf(log, "made the sandbox %s\n", name)
	return h.box, nil
}

func (h *shellHost) List(context.Context, string) ([]apiv1.SandboxInfo, error) { return nil, nil }
func (h *shellHost) Stop(context.Context, string, string) error                { return nil }
func (h *shellHost) Delete(context.Context, string, string) error              { return nil }
func (h *shellHost) Check(context.Context) error                               { return nil }

type shellBox struct {
	started chan wire.Start
	closed  chan struct{}
}

func (b *shellBox) Shell(ctx context.Context, vars []string, _ ...string) (*guest.Cmd, error) {
	host, init := net.Pipe()
	go b.serve(init)
	cmd := guest.Command(ctx, host, "/bin/sh")
	cmd.Dir, cmd.Env = "/root", vars
	return cmd, nil
}

func (b *shellBox) Close() error {
	close(b.closed)
	return nil
}

// serve is the side of init of the session of the shell.
func (b *shellBox) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r, w := wire.NewInitReader(conn), wire.NewWriter(conn)
	m, err := r.Read()
	if err != nil {
		return
	}
	b.started <- m.(wire.Start)
	if w.Write(wire.Started{Pid: 2}) != nil {
		return
	}
	for {
		m, err := r.Read()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case wire.Stdin:
			if strings.Contains(string(m), "exit") {
				_ = w.Write(wire.Exit{})
				return
			}
			if w.Write(wire.StdinCredit{Bytes: len(m)}) != nil || w.Write(wire.Stdout(m)) != nil {
				return
			}
		case wire.Signal:
			_ = w.Write(wire.Exit{Signal: m.Number})
			return
		}
	}
}

// A session that names a sandbox opens it, says what the opening does, runs
// the shell of the sandbox with the terminal of the UI, and ends the use of
// the sandbox when the shell exits.
func TestTerminal_SandboxShell(t *testing.T) {
	host := &shellHost{
		opened: make(chan string, 1),
		box:    &shellBox{started: make(chan wire.Start, 1), closed: make(chan struct{})},
	}
	server, token := setupTerminalServer(t, 1,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.SandboxEnabled = true }),
		test.WithServerOptions(frontend.WithSandboxHost(host)))

	conn, resp, err := dialTerminalWith(server, url.Values{"token": {token}, "sandbox": {"dev"}, "image": {"alpine"}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	assert.Equal(t, "default/dev alpine", receive(t, host.opened))
	start := receive(t, host.box.started)
	assert.Equal(t, []string{"TERM=xterm-256color"}, start.Env)
	assert.NotNil(t, start.Terminal)

	sendInput(t, conn, "echo hi\r")
	sendInput(t, conn, "exit\r")
	output, errorMessages := readTerminalUntilClose(t, conn)

	assert.Contains(t, output, "made the sandbox dev\r\n")
	assert.Contains(t, output, "echo hi\r")
	assert.Contains(t, output, "Shell closed.")
	assert.Empty(t, errorMessages)
	receive(t, host.box.closed)
}

// receive returns the next value of ch, and fails the test when none comes
// in time.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	var v T
	select {
	case v = <-ch:
	case <-time.After(terminalTestTimeout(5 * time.Second)):
		t.Fatal("no value came in time")
	}
	return v
}

// A server that serves no sandboxes answers a session that names one as a
// path that it does not serve.
func TestTerminal_SandboxOff(t *testing.T) {
	server, token := setupTerminalServer(t, 1)

	conn, resp, err := dialTerminalWith(server, url.Values{"token": {token}, "sandbox": {"dev"}})
	if conn != nil {
		_ = conn.CloseNow()
	}
	require.Error(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}
