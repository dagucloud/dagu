// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/sandbox/wire"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	terminalpkg "github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellHost is a host whose sandboxes open with a box that runs a fake
// shell: it echoes its input, and exits at the input "exit".
type shellHost struct {
	// opened has "namespace/name image" of each OpenShell, and "sign-in
	// namespace/cli" of each OpenSignIn.
	opened chan string
	box    *shellBox
}

func (h *shellHost) OpenShell(_ context.Context, ns namespace.Namespace, name, image string, log io.Writer) (terminalpkg.Sandbox, error) {
	h.opened <- ns.Name + "/" + name + " " + image
	_, _ = fmt.Fprintf(log, "made the sandbox %s\n", name)
	return h.box, nil
}

func (h *shellHost) OpenSignIn(_ context.Context, ns namespace.Namespace, cli string, _ io.Writer) (terminalpkg.Sandbox, error) {
	h.opened <- "sign-in " + ns.Name + "/" + cli
	return h.box, nil
}

func (h *shellHost) ID() (string, error)                          { return "host", nil }
func (h *shellHost) List(context.Context) ([]storage.Info, error) { return nil, nil }
func (h *shellHost) Stop(context.Context, storage.Namespace, string) (client.Ending, error) {
	return nil, storage.ErrNotFound
}
func (h *shellHost) Delete(context.Context, storage.Namespace, string) (client.Ending, error) {
	return nil, storage.ErrNotFound
}
func (h *shellHost) Check(context.Context) error     { return nil }
func (h *shellHost) Unsupported() error              { return nil }
func (h *shellHost) Limits() (storage.Limits, error) { return storage.Limits{}, nil }

func (h *shellHost) Defaults() (storage.Defaults, error) { return storage.Defaults{}, nil }

func (h *shellHost) SignIns(context.Context, storage.Namespace) ([]storage.SignIn, error) {
	return nil, nil
}

func (h *shellHost) SignOut(context.Context, storage.Namespace, string) error { return nil }

func (h *shellHost) Settings(context.Context) (storage.SettingsReport, error) {
	return storage.SettingsReport{}, nil
}

func (h *shellHost) SetSettings(context.Context, storage.HostSettings) (storage.SettingsReport, error) {
	return storage.SettingsReport{}, nil
}

func (h *shellHost) ListCache(context.Context) ([]storage.CacheItem, error) { return nil, nil }

func (h *shellHost) DeleteCache(context.Context, string) (storage.CacheItem, error) {
	return storage.CacheItem{}, storage.ErrNotFound
}

func (h *shellHost) DeleteUnusedCache(context.Context) ([]storage.CacheItem, error) { return nil, nil }

type shellBox struct {
	started chan wire.Start
	resized chan wire.Resize
	closed  chan struct{}
}

func newShellBox() *shellBox {
	return &shellBox{started: make(chan wire.Start, 1), resized: make(chan wire.Resize, 1), closed: make(chan struct{})}
}

func (b *shellBox) StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (terminalpkg.Shell, error) {
	host, init := net.Pipe()
	go b.serve(init)
	cmd := guest.Command(ctx, host, "/bin/sh")
	cmd.Dir, cmd.Env = "/root", vars
	cmd.Terminal, cmd.Stdin, cmd.Stdout = &size, stdin, stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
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
		case wire.Resize:
			b.resized <- m
		case wire.Signal:
			_ = w.Write(wire.Exit{Signal: m.Number})
			return
		}
	}
}

// setupSandboxTerminalServer starts a server as setupTerminalServer does,
// whose web terminal also runs the shells of sandboxes on host.
func setupSandboxTerminalServer(t *testing.T, host frontend.SandboxHost, opts ...test.HelperOption) (test.Server, string) {
	t.Helper()
	return setupTerminalServer(t, 1, append([]test.HelperOption{
		test.WithServerOptions(frontend.WithSandboxHost(host)),
	}, opts...)...)
}

// A session that names a sandbox opens it, says what the opening does, runs
// the shell of the sandbox with the terminal of the UI at the size that the
// client asks for, and ends the use of the sandbox when the shell exits.
func TestTerminal_SandboxShell(t *testing.T) {
	host := &shellHost{opened: make(chan string, 1), box: newShellBox()}
	server, token := setupSandboxTerminalServer(t, host)

	conn, resp, err := dialTerminalWith(server, url.Values{"token": {token}, "sandbox": {"dev"}, "image": {"alpine"}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	want := wire.TerminalSize{Rows: 40, Cols: 120}
	sendResize(t, conn, want)
	assert.Equal(t, "default/dev alpine", receive(t, host.opened))
	start := receive(t, host.box.started)
	assert.Equal(t, []string{"TERM=xterm-256color"}, start.Env)
	require.NotNil(t, start.Terminal)
	// The shell starts at the size, or gets it in a resize when it started
	// before the session read the size.
	if size := *start.Terminal; size != want {
		assert.Equal(t, want, wire.TerminalSize(receive(t, host.box.resized)))
	}

	sendInput(t, conn, "echo hi\r")
	sendInput(t, conn, "exit\r")
	output, errorMessages := readTerminalUntilClose(t, conn)

	assert.Contains(t, output, "made the sandbox dev\r\n")
	assert.Contains(t, output, "echo hi\r")
	assert.Contains(t, output, "Shell closed.")
	assert.Empty(t, errorMessages)
	receive(t, host.box.closed)
}

// A session that names an agent CLI runs its sign-in in a sandbox of its
// own, which ends with the session. The audit log records the session and
// the CLI.
func TestTerminal_SandboxSignIn(t *testing.T) {
	host := &shellHost{opened: make(chan string, 1), box: newShellBox()}
	server, token := setupSandboxTerminalServer(t, host,
		test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }),
		test.WithServerOptions(frontend.WithLicenseManager(license.NewTestManager(license.FeatureAudit))))

	conn := mustDialTerminalWith(t, server, url.Values{"token": {token}, "signIn": {"claude"}})
	sendResize(t, conn, wire.TerminalSize{Rows: 24, Cols: 80})
	assert.Equal(t, "sign-in default/claude", receive(t, host.opened))
	receive(t, host.box.started)
	sendInput(t, conn, "secret-code\r")
	sendInput(t, conn, "exit\r")
	output, errorMessages := readTerminalUntilClose(t, conn)
	assert.Contains(t, output, "secret-code\r")
	assert.Empty(t, errorMessages)
	receive(t, host.box.closed)

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=terminal").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	var actions []string
	for _, entry := range logs.Entries {
		actions = append(actions, entry.Action)
		if entry.Action == "connection_start" {
			require.NotNil(t, entry.Details)
			assert.Contains(t, *entry.Details, `"sign_in":"claude"`)
		}
	}
	assert.Contains(t, actions, "connection_start")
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

// openingHost is a host whose sandboxes open only when the open ends, as
// one that pulls a large image.
type openingHost struct {
	*shellHost
	// ended is closed when the open ends.
	ended chan struct{}
}

func (h *openingHost) OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, _ io.Writer) (terminalpkg.Sandbox, error) {
	h.opened <- ns.Name + "/" + name + " " + image
	<-ctx.Done()
	close(h.ended)
	return nil, ctx.Err()
}

// A client that leaves while its sandbox opens ends the open, and frees its
// session at once. Input that it sends meanwhile, which no shell reads, does
// not hold the session up.
func TestTerminal_SandboxOpenEndsWithClient(t *testing.T) {
	host := &openingHost{shellHost: &shellHost{opened: make(chan string, 1)}, ended: make(chan struct{})}
	server, token := setupSandboxTerminalServer(t, host)

	conn, resp, err := dialTerminalWith(server, url.Values{"token": {token}, "sandbox": {"dev"}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	receive(t, host.opened)
	sendInput(t, conn, "ls\r")
	// The session reads the input before it sees the client leave.
	require.NoError(t, conn.CloseNow())

	receive(t, host.ended)
	waitForTerminalSlot(t, server, token)
}

// refusedDialStatus returns the status with which the server refuses a
// session of query.
func refusedDialStatus(t *testing.T, server test.Server, query url.Values) int {
	t.Helper()
	return refusedDialStatusWithHeader(t, server, query, nil)
}

// refusedDialStatusWithHeader returns the status with which the server
// refuses a session of query whose handshake also carries header.
func refusedDialStatusWithHeader(t *testing.T, server test.Server, query url.Values, header http.Header) int {
	t.Helper()
	conn, resp, err := dialTerminalWithHeader(server, query, header)
	if conn != nil {
		_ = conn.CloseNow()
	}
	require.Error(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// A server without a sandbox host answers a session that names a sandbox as
// a path that it does not serve.
func TestTerminal_NoSandboxHost(t *testing.T) {
	server, token := setupTerminalServer(t, 1)

	assert.Equal(t, http.StatusNotFound, refusedDialStatus(t, server, url.Values{"token": {token}, "sandbox": {"dev"}}))
}

// terminal.enabled governs only the shell of the host: an admin opens a
// sandbox also while it is off, and an operator opens neither.
func TestTerminal_HostShellSetting(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			host := &shellHost{opened: make(chan string, 1), box: newShellBox()}
			server, admin := setupTerminalServer(t, 2,
				test.WithServerOptions(frontend.WithSandboxHost(host), frontend.WithLicenseManager(license.NewTestManager(license.FeatureRBAC))),
				test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Terminal.Enabled = enabled }))
			operator := operatorToken(t, server, admin)

			if enabled {
				require.NoError(t, mustDialTerminalWith(t, server, url.Values{"token": {admin}}).CloseNow())
			} else {
				assert.Equal(t, http.StatusNotFound, refusedDialStatus(t, server, url.Values{"token": {admin}}))
			}
			require.NoError(t, mustDialTerminalWith(t, server, url.Values{"token": {admin}, "sandbox": {"dev"}}).CloseNow())
			assert.Equal(t, "default/dev ", receive(t, host.opened))

			assert.Equal(t, http.StatusForbidden, refusedDialStatus(t, server, url.Values{"token": {operator}}))
			assert.Equal(t, http.StatusForbidden, refusedDialStatus(t, server, url.Values{"token": {operator}, "sandbox": {"dev"}}))
		})
	}
}

// A shell in a sandbox runs commands where DAG steps run, so a server that
// lets nobody write or run DAGs opens none, also for an admin, and makes no
// sandbox. The shell of the host has its own setting.
func TestTerminal_SandboxNeedsDAGPermissions(t *testing.T) {
	for _, off := range []config.Permission{config.PermissionWriteDAGs, config.PermissionRunDAGs} {
		t.Run(string(off), func(t *testing.T) {
			host := &shellHost{opened: make(chan string, 1), box: newShellBox()}
			server, token := setupSandboxTerminalServer(t, host,
				test.WithConfigMutator(func(cfg *config.Config) { cfg.Server.Permissions[off] = false }))

			assert.Equal(t, http.StatusForbidden, refusedDialStatus(t, server, url.Values{"token": {token}, "sandbox": {"dev"}}))
			assert.Equal(t, http.StatusForbidden, refusedDialStatus(t, server, url.Values{"token": {token}, "signIn": {"claude"}}))
			assert.Empty(t, host.opened)
			require.NoError(t, mustDialTerminalWith(t, server, url.Values{"token": {token}}).CloseNow())
		})
	}
}

// operatorToken returns the token of an operator that the admin of server,
// whose token is admin, adds.
func operatorToken(t *testing.T, server test.Server, admin string) string {
	t.Helper()
	server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username: "operator",
		Password: "operatorpass",
		Role:     new(api.UserRoleOperator),
	}).WithBearerToken(admin).ExpectStatus(http.StatusCreated).Send(t)

	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "operator",
		Password: "operatorpass",
	}).ExpectStatus(http.StatusOK).Send(t)
	var result api.LoginResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.Token)
	return result.Token
}

// A shell in a sandbox needs built-in authentication, which tells people
// apart: a server with a sandbox host and another mode serves no terminal,
// also to a person who signs in, and opens no sandbox.
func TestTerminal_SandboxNeedsBuiltinAuth(t *testing.T) {
	signIn := http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("admin:secret"))}}
	for _, mode := range []config.AuthMode{config.AuthModeNone, config.AuthModeBasic} {
		t.Run(string(mode), func(t *testing.T) {
			host := &shellHost{opened: make(chan string, 1)}
			server := test.SetupServer(t,
				test.WithServerOptions(frontend.WithSandboxHost(host)),
				test.WithConfigMutator(func(cfg *config.Config) {
					cfg.Server.Auth.Mode = mode
					cfg.Server.Auth.Basic = config.AuthBasic{Username: "admin", Password: "secret"}
				}))

			assert.Equal(t, http.StatusNotFound, refusedDialStatusWithHeader(t, server, url.Values{"sandbox": {"dev"}}, signIn))
			assert.Empty(t, host.opened)
		})
	}
}

// A session that asks for a sandbox without a name, for both a named
// sandbox and a sign-in, or for a sign-in in another image than the default
// one gets no shell, and none of the host instead.
func TestTerminal_SandboxWithoutName(t *testing.T) {
	server, token := setupSandboxTerminalServer(t, &shellHost{})

	assert.Equal(t, http.StatusBadRequest, refusedDialStatus(t, server, url.Values{"token": {token}, "sandbox": {""}}))
	assert.Equal(t, http.StatusBadRequest, refusedDialStatus(t, server, url.Values{"token": {token}, "signIn": {""}}))
	assert.Equal(t, http.StatusBadRequest, refusedDialStatus(t, server, url.Values{"token": {token}, "sandbox": {"dev"}, "signIn": {"claude"}}))
	assert.Equal(t, http.StatusBadRequest, refusedDialStatus(t, server, url.Values{"token": {token}, "signIn": {"claude"}, "image": {"alpine"}}))
}

func sendResize(t *testing.T, conn *websocket.Conn, size wire.TerminalSize) {
	t.Helper()
	payload, err := json.Marshal(terminalpkg.Message{Type: terminalpkg.MessageTypeResize, Rows: int(size.Rows), Cols: int(size.Cols)})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, websocket.MessageText, payload))
}
