// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	localSocketUnavailable = "Local socket unavailable: "
	// socketOrigin is the origin of the requests on the local socket; the
	// server answers them whatever host they name.
	socketOrigin = "http://dagu"
)

// socketServerEnv makes a server a socket server.
var socketServerEnv = []string{"DAGU_SERVER_LOCAL_SOCKET=true"}

// TestLocalSocketServes shows start-all and dagu server with
// server.local_socket serving their API on <key>.sock in the private runtime
// folder, in place of a file that an earlier server left there, and removing
// the socket when they stop. The IP allowlist applies to TCP only.
func TestLocalSocketServes(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"start-all", "server"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			install := newDesktopInstall(t)
			p := install.writeServerProfile(t)
			install.launch(t)
			run := filepath.Join(install.folder, runtimeFolder)
			require.NoError(t, fileutil.MkdirPrivate(run))
			socket := filepath.Join(run, p.key(t)+".sock")
			require.NoError(t, os.WriteFile(socket, []byte("left over"), 0o600))
			port := harness.FreePort(t)

			server := install.startSocketServer(t, command, port, "DAGU_IP_ACCESS_ALLOWED_IPS=192.0.2.10")
			waitForOutput(t, server, serverListening)

			client := socketClient(socket)
			assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, socketOrigin+"/api/v1/health", "", nil, nil))
			assert.Equal(t, http.StatusForbidden, call(t, http.MethodGet, apiURL(port)+"/health", nil, nil))
			if runtime.GOOS == "windows" {
				return
			}
			info, err := os.Lstat(socket)
			require.NoError(t, err)
			assert.Equal(t, os.ModeSocket, info.Mode().Type())
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			server.Stop()
			assert.NoFileExists(t, socket)
		})
	}
}

// TestLocalSocketActsAsCredential shows a request on the local socket acting
// as the credential it carries, with the role of an API key, and as no one
// without one. Server-sent events and the terminal work on the socket too.
func TestLocalSocketActsAsCredential(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)
	server := install.startSocketServer(t, "start-all", port,
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD="+adminPassword,
		"DAGU_TERMINAL_ENABLED=true",
	)
	waitForOutput(t, server, serverListening)
	token := adminToken(t, port)
	var created struct {
		Key string `json:"key"`
	}
	require.Equal(t, http.StatusCreated, send(t, http.DefaultClient, http.MethodPost, apiURL(port)+"/api-keys", token, map[string]any{
		"name":             "viewer",
		"role":             "viewer",
		"allowedSurfaces":  []string{"rest_api"},
		"attributionClass": "service_account",
	}, &created))
	client := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	api := socketOrigin + "/api/v1"

	assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, api+"/health", "", nil, nil))
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, api+"/dags", "", nil, nil))
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, api+"/dags", "dagu_invalid", nil, nil))
	assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, api+"/dags", created.Key, nil, nil))
	assert.Equal(t, http.StatusForbidden, send(t, client, http.MethodPost, api+"/api-keys", created.Key, map[string]any{
		"name":             "other",
		"role":             "admin",
		"allowedSurfaces":  []string{"rest_api"},
		"attributionClass": "service_account",
	}, nil))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/events/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+created.Key)
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"), resp.Header.Get("Content-Type"))

	// The web terminal opens no shell on a Windows host.
	if runtime.GOOS == "windows" {
		return
	}
	conn, upgrade, err := websocket.Dial(ctx, "ws://dagu/api/v1/terminal/ws?token="+token, &websocket.DialOptions{HTTPClient: client})
	if upgrade != nil && upgrade.Body != nil {
		_ = upgrade.Body.Close()
	}
	require.NoError(t, err)
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// TestSocketServerTakesProfileLock shows dagu server with
// server.local_socket refused while a socket server serves its profile.
func TestSocketServerTakesProfileLock(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	install.launch(t)
	first := install.startSocketServer(t, "start-all", harness.FreePort(t))
	waitForOutput(t, first, serverListening)

	env := append(append([]string{}, startAllEnv...), socketServerEnv...)
	second := install.run(t, env, "server", "--port="+strconv.Itoa(harness.FreePort(t)))

	second.ExpectExitCode(1)
	second.ExpectStderrContains(fmt.Sprintf("Another Dagu serves this profile (process %d)", first.PID()))
}

// TestLocalSocketUnavailable shows a socket server whose socket path is
// longer than any OS allows serving TCP alone.
func TestLocalSocketUnavailable(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.useFolder(t, filepath.Join(shortTempDir(t), strings.Repeat("d", 110)))
	p := install.writeServerProfile(t)
	// Dagu Desktop does not run a profile whose socket path is too long, so
	// a process outside desktop mode migrates its data folder.
	harness.NewRunner(t).RunWithEnv([]string{"DAGU_DATA_DIR=" + p.dataDir}, "history").ExpectExitCode(0)
	port := harness.FreePort(t)

	server := install.startSocketServer(t, "start-all", port)

	waitForOutput(t, server, localSocketUnavailable, serverListening)
	assert.Equal(t, http.StatusOK, call(t, http.MethodGet, apiURL(port)+"/health", nil, nil))
}

// adminPassword is the password of the administrator that the servers of
// these tests create.
const adminPassword = "socket-test-password"

// adminToken logs in as the administrator over TCP and returns the token.
func adminToken(t *testing.T, port int) string {
	t.Helper()
	var login struct {
		Token string `json:"token"`
	}
	require.Equal(t, http.StatusOK, call(t, http.MethodPost, apiURL(port)+"/auth/login",
		map[string]string{"username": "admin", "password": adminPassword}, &login))
	require.NotEmpty(t, login.Token)
	return login.Token
}

// useFolder makes folder, private, the Desktop folder of the install.
func (d *desktopInstall) useFolder(t *testing.T, folder string) {
	t.Helper()
	require.NoError(t, fileutil.MkdirPrivate(folder))
	d.folder = folder
	d.env = []string{desktopFolderEnv + "=" + folder}
}

// shortTempDir returns a new folder with a short path, which the temporary
// folder of macOS is too deep to give a socket.
func shortTempDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "dagu")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// startSocketServer starts command, start-all or server, of the install as a
// socket server with its web server on port, adding env.
func (d *desktopInstall) startSocketServer(t *testing.T, command string, port int, env ...string) *harness.Process {
	t.Helper()
	env = append(append(append(append([]string{}, startAllEnv...), socketServerEnv...), env...), d.env...)
	process := d.dagu.StartWithEnv(env, command, "--port="+strconv.Itoa(port))
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("%s output:\n%s", command, process.FailureOutput())
		}
	})
	return process
}

// socketClient returns a client whose requests go to the socket at path.
// Its requests end with their context, as the WebSocket client requires.
func socketClient(path string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
		},
	}
}

func apiURL(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
}
