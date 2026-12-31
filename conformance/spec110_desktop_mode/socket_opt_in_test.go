// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLocalSocketUser shows a socket server with server.local_socket_user:
// a request on the socket without a credential acts as that user, with the
// role it has at that moment and the generation of the server, also for
// server-sent events and the terminal, and gets 401 once the user is renamed
// or disabled. A request with a
// credential, and a request over TCP, never act as it.
func TestLocalSocketUser(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	userRecord{ID: "alice", Role: "viewer"}.write(t, p.usersDir)
	port := harness.FreePort(t)
	server := install.startSocketServer(t, "start-all", port,
		"DAGU_AUTH_MODE=builtin",
		"DAGU_SERVER_LOCAL_SOCKET_USER=alice",
		"DAGU_TERMINAL_ENABLED=true",
	)
	waitForOutput(t, server, serverListening)
	client := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	api := socketOrigin + "/api/v1"

	assert.Equal(t, userView{Username: "alice", Role: "viewer"}, socketViewer(t, client))
	assert.Equal(t, http.StatusForbidden, send(t, client, http.MethodPost, api+"/api-keys", "", map[string]any{
		"name":             "other",
		"role":             "admin",
		"allowedSurfaces":  []string{"rest_api"},
		"attributionClass": "service_account",
	}, nil))
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, api+"/auth/me", "dagu_invalid", nil, nil))
	assert.Equal(t, http.StatusUnauthorized, call(t, http.MethodGet, apiURL(port)+"/auth/me", nil, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/events/stream", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"), resp.Header.Get("Content-Type"))
	assert.NotEmpty(t, resp.Header.Get(generationHeader))
	status, body, _ := request(t, client, http.MethodGet, api+"/auth/me", http.Header{generationHeader: {"older"}}, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "auth.desktop_session_changed", body["code"])

	userRecord{ID: "alice", Role: "admin"}.write(t, p.usersDir)
	assert.Equal(t, userView{Username: "alice", Role: "admin"}, socketViewer(t, client), "a new role applies at once")
	// The web terminal opens no shell on a Windows host.
	if runtime.GOOS != "windows" {
		conn, upgrade, err := websocket.Dial(ctx, "ws://dagu/api/v1/terminal/ws", &websocket.DialOptions{HTTPClient: client})
		if upgrade != nil && upgrade.Body != nil {
			_ = upgrade.Body.Close()
		}
		require.NoError(t, err)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}

	// Another process sharing the users folder renames the user.
	userRecord{ID: "alice", Role: "admin", Username: "bob"}.write(t, p.usersDir)
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, api+"/auth/me", "", nil, nil))
	userRecord{ID: "alice", Role: "admin", IsDisabled: true}.write(t, p.usersDir)
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, api+"/auth/me", "", nil, nil))
	assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, api+"/health", "", nil, nil))
}

// socketViewer returns the user that a request on the socket of client
// without a credential acts as.
func socketViewer(t *testing.T, client *http.Client) userView {
	t.Helper()
	var me struct {
		User userView `json:"user"`
	}
	require.Equal(t, http.StatusOK, send(t, client, http.MethodGet, socketOrigin+"/api/v1/auth/me", "", nil, &me))
	return me.User
}

// userView is the part of a user that GET <api>/auth/me shows.
type userView struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}
