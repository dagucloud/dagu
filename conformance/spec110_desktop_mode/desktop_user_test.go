// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// generationHeader carries the generation of the desktop user.
const generationHeader = "Dagu-Desktop-Generation"

// desktopService is a desktop service whose web server also serves the
// local socket, under builtin authentication.
type desktopService struct {
	process  *harness.Process
	lifeline *os.File
	// api is the API on TCP, and socketAPI the API on the local socket.
	api       string
	socketAPI string
	socket    *http.Client
}

// TestDesktopSetup shows first setup on the local socket of the desktop
// service: it creates the administrator and binds it, issuing no token, and
// a socket request without a credential then acts as it. Neither setup runs
// over TCP, and the service logs no password.
func TestDesktopSetup(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	service := install.startUserService(t, p)
	alice := map[string]string{"username": "alice", "password": userPassword}

	status, _, _ := request(t, http.DefaultClient, http.MethodPost, service.api+"/desktop/setup", nil, alice)
	assert.Equal(t, http.StatusNotFound, status)
	status, _, _ = request(t, http.DefaultClient, http.MethodPost, service.api+"/desktop/setup", nil, nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, body, _ := request(t, http.DefaultClient, http.MethodPost, service.api+"/auth/setup", nil, alice)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "Set up Dagu in Dagu Desktop", body["message"])
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _, _ = request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/setup", nil,
		map[string]string{"username": "alice", "password": "short"})
	assert.Equal(t, http.StatusBadRequest, status)

	status, body, header := request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/setup", nil, alice)
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, header.Values("Set-Cookie"))
	binding := body
	assert.Equal(t, map[string]any{"storeId": readStoreID(t, p), "userId": body["userId"], "username": "alice"}, binding)

	status, body, header = request(t, service.socket, http.MethodGet, service.socketAPI+"/auth/me", nil, nil)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "alice", body["user"].(map[string]any)["username"])
	generation := header.Get(generationHeader)
	assert.NotEmpty(t, generation)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", http.Header{generationHeader: {generation}}, nil)
	assert.Equal(t, http.StatusOK, status)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", http.Header{"Authorization": {"Bearer dagu_invalid"}}, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, body, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", http.Header{generationHeader: {"older"}}, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "auth.desktop_session_changed", body["code"])
	assert.Equal(t, "Dagu restarted. Reload to continue.", body["message"])

	status, body, _ = request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/setup", nil, alice)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "Setup is complete", body["message"])
	// A bind completes a setup whose answer was lost.
	status, body, _ = request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/bind", nil, alice)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, binding, body)
	service.stop(t)
	assert.NotContains(t, service.process.Output(), userPassword)
}

// TestDesktopUserBinding shows bind accepting only an enabled administrator
// of the users folder, whom the socket names, giving the folder its
// identity, and the binding that Dagu Desktop records applying at the next
// start, with a new generation, only to the users folder it names.
func TestDesktopUserBinding(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	userRecord{ID: "alice", Role: "admin"}.write(t, p.usersDir)
	userRecord{ID: "bob", Role: "viewer"}.write(t, p.usersDir)
	userRecord{ID: "carol", Role: "admin", IsDisabled: true}.write(t, p.usersDir)
	service := install.startUserService(t, p)
	alice := map[string]string{"username": "alice", "password": userPassword}

	status, _, _ := request(t, http.DefaultClient, http.MethodPost, service.api+"/desktop/bind", nil, alice)
	assert.Equal(t, http.StatusNotFound, status)
	status, _, _ = request(t, http.DefaultClient, http.MethodGet, service.api+"/desktop/administrators", nil, nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, administrators, _ := request(t, service.socket, http.MethodGet, service.socketAPI+"/desktop/administrators", nil, nil)
	require.Equal(t, http.StatusOK, status, administrators)
	assert.Equal(t, map[string]any{"usernames": []any{"alice"}}, administrators)
	status, _, _ = request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/bind", nil,
		map[string]string{"username": "alice", "password": "wrong-password"})
	assert.Equal(t, http.StatusUnauthorized, status)
	for _, name := range []string{"bob", "carol"} {
		status, body, _ := request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/bind", nil,
			map[string]string{"username": name, "password": userPassword})
		assert.Equal(t, http.StatusForbidden, status)
		assert.Equal(t, name+" is not an enabled administrator", body["message"])
	}
	status, binding, _ := request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/bind", nil, alice)
	require.Equal(t, http.StatusOK, status, binding)
	assert.Equal(t, map[string]any{"storeId": readStoreID(t, p), "userId": "alice", "username": "alice"}, binding)
	_, _, header := request(t, service.socket, http.MethodGet, service.socketAPI+"/auth/me", nil, nil)
	generation := header.Get(generationHeader)
	service.stop(t)

	install.recordDesktopUser(t, binding)
	service = install.startUserService(t, p)
	status, body, header := request(t, service.socket, http.MethodGet, service.socketAPI+"/auth/me", nil, nil)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "alice", body["user"].(map[string]any)["username"])
	assert.NotEqual(t, generation, header.Get(generationHeader))
	service.stop(t)

	install.recordDesktopUser(t, map[string]any{"storeId": "another-users-folder", "userId": "alice"})
	service = install.startUserService(t, p)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/auth/me", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
}

// TestDesktopUserRevoked shows each socket request reading the desktop user:
// a demoted user acts with its new role at once, an open stream and terminal
// close at their next check, within 30 seconds, and a disabled user gets
// 401, while health still answers.
func TestDesktopUserRevoked(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	userRecord{ID: "alice", Role: "admin"}.write(t, p.usersDir)
	service := install.startUserService(t, p)
	status, body, _ := request(t, service.socket, http.MethodPost, service.socketAPI+"/desktop/bind", nil,
		map[string]string{"username": "alice", "password": userPassword})
	require.Equal(t, http.StatusOK, status, body)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/api-keys", nil, nil)
	require.Equal(t, http.StatusOK, status)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	stream, err := http.NewRequestWithContext(ctx, http.MethodGet, service.socketAPI+"/events/stream", nil)
	require.NoError(t, err)
	resp, err := service.socket.Do(stream)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get(generationHeader))
	streamClosed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		close(streamClosed)
	}()
	open := []chan struct{}{streamClosed}
	// The web terminal starts no shell on Windows.
	if runtime.GOOS != "windows" {
		open = append(open, holdTerminal(ctx, t, service))
	}
	for _, closed := range open {
		select {
		case <-closed:
			t.Fatal("a stream closed before the demotion")
		default:
		}
	}

	userRecord{ID: "alice", Role: "viewer"}.write(t, p.usersDir)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/api-keys", nil, nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, http.StatusForbidden, openTerminal(ctx, t, service))
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", nil, nil)
	assert.Equal(t, http.StatusOK, status)
	// Each closes at its next check, 30 seconds after it opened at most.
	revoked := time.After(40 * time.Second)
	for _, closed := range open {
		select {
		case <-closed:
		case <-revoked:
			t.Fatal("a stream opened before the demotion stayed open")
		}
	}

	userRecord{ID: "alice", Role: "viewer", IsDisabled: true}.write(t, p.usersDir)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/dags", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _, _ = request(t, service.socket, http.MethodGet, service.socketAPI+"/health", nil, nil)
	assert.Equal(t, http.StatusOK, status)
}

// startUserService starts the desktop service of the install for p, a
// socket server under builtin authentication, once its API answers.
func (d *desktopInstall) startUserService(t *testing.T, p serverProfile) *desktopService {
	t.Helper()
	port := harness.FreePort(t)
	process, lifeline := d.startDesktopService(t, append(serverEnv(port),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BASIC_USERNAME=",
		"DAGU_AUTH_BASIC_PASSWORD=",
		"DAGU_TERMINAL_ENABLED=true",
	))
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("desktop service output:\n%s", process.FailureOutput())
		}
	})
	return &desktopService{
		process:   process,
		lifeline:  lifeline,
		api:       awaitAPI(t, process, port),
		socketAPI: socketOrigin + "/api/v1",
		socket:    socketClient(filepath.Join(d.folder, runtimeFolder, p.key(t)+".sock")),
	}
}

// holdTerminal opens the terminal of the service on the local socket without
// a token and returns a channel that closes once the server closes it.
func holdTerminal(ctx context.Context, t *testing.T, service *desktopService) chan struct{} {
	t.Helper()
	terminal, upgrade, err := websocket.Dial(ctx, "ws://dagu/api/v1/terminal/ws", &websocket.DialOptions{HTTPClient: service.socket})
	if upgrade != nil && upgrade.Body != nil {
		_ = upgrade.Body.Close()
	}
	require.NoError(t, err)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := terminal.Read(ctx); err != nil {
				return
			}
		}
	}()
	return closed
}

// openTerminal opens the terminal of the service on the local socket without
// a token, closes it, and returns the status of the answer.
func openTerminal(ctx context.Context, t *testing.T, service *desktopService) int {
	t.Helper()
	conn, resp, err := websocket.Dial(ctx, "ws://dagu/api/v1/terminal/ws", &websocket.DialOptions{HTTPClient: service.socket})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	require.NotNil(t, resp, err)
	return resp.StatusCode
}

// stop closes the lifeline of the service and waits for it to exit.
func (s *desktopService) stop(t *testing.T) {
	t.Helper()
	require.NoError(t, s.lifeline.Close())
	requireExit(t, s.process, 0)
}

// recordDesktopUser records binding as the desktop user in the settings
// file, as Dagu Desktop records it.
func (d *desktopInstall) recordDesktopUser(t *testing.T, binding map[string]any) {
	t.Helper()
	var settings map[string]any
	data, err := os.ReadFile(d.settingsFile())
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &settings))
	settings["desktopUser"] = map[string]any{"storeId": binding["storeId"], "userId": binding["userId"]}
	data, err = json.Marshal(settings)
	require.NoError(t, err)
	d.writeSettings(t, string(data))
}

// readStoreID returns the identity of the users folder of p.
func readStoreID(t *testing.T, p serverProfile) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.usersDir, "store-id"))
	require.NoError(t, err)
	return strings.TrimSpace(string(data))
}

// request sends body as JSON with client and header, and returns the status
// and the header of the answer, with its body decoded when it is a JSON
// object.
func request(t *testing.T, client *http.Client, method, url string, header http.Header, body any) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	maps.Copy(req.Header, header)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var decoded map[string]any
	_ = json.Unmarshal(data, &decoded)
	return resp.StatusCode, decoded, resp.Header
}
