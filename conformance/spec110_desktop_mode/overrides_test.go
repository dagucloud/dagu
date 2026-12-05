// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// initialAdminIgnored is what the desktop service logs for
// auth.builtin.initial_admin.
const initialAdminIgnored = "auth.builtin.initial_admin is ignored: set up the administrator in Dagu Desktop"

// TestDesktopServiceRefuses shows the desktop service exiting with code 1,
// having created nothing, for a profile that Dagu Desktop cannot run and for
// a listener that would serve beyond this computer.
func TestDesktopServiceRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// env is added to that of serverEnv, whose profile has no sign-in.
		env  []string
		want string
	}{
		{"NoAuth", nil,
			"This profile cannot run in Dagu Desktop: This profile has no sign-in (auth.mode: none)"},
		{"PublicURL", append([]string{"DAGU_PUBLIC_URL=https://dagu.example.com"}, basicAuthEnv...),
			"This profile cannot run in Dagu Desktop: This profile is served at a fixed address (public_url)"},
		{"AllAddresses", append([]string{"DAGU_HOST=0.0.0.0"}, basicAuthEnv...),
			"Dagu Desktop serves only on this computer: host is 0.0.0.0"},
		{"Tunnel", append([]string{"DAGU_TUNNEL_ENABLED=true"}, basicAuthEnv...),
			"Dagu Desktop serves only on this computer: tunnel.enabled is true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			install := newDesktopInstall(t)
			p := install.writeServerProfile(t)
			env := append(install.serverEnv(harness.FreePort(t)), tt.env...)

			result := install.dagu.RunWithStdin(env, strings.NewReader(""), "start-all", "--lifeline=stdin")

			result.ExpectExitCode(1)
			result.ExpectStderrContains(tt.want)
			assert.NoDirExists(t, filepath.Join(install.folder, runtimeFolder))
			assert.NoDirExists(t, p.dataDir)
		})
	}
}

// TestDesktopServiceOverrides shows the desktop service, under builtin
// authentication with an empty users folder, binding host localhost as
// 127.0.0.1, ignoring auth.builtin.initial_admin, with trusted-proxy login
// off, and serving the local socket without server.local_socket, where
// server.local_socket_user binds no one.
func TestDesktopServiceOverrides(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	port := harness.FreePort(t)
	env := append(install.serverEnv(port),
		"DAGU_HOST=localhost",
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD="+adminPassword,
		"DAGU_AUTH_PROXY_ENABLED=true",
		"DAGU_AUTH_PROXY_HEADERS_USER=X-Auth-User",
		"DAGU_SERVER_LOCAL_SOCKET_USER=admin",
	)
	reader, lifeline, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = lifeline.Close() })
	service := install.dagu.StartWithStdin(env, reader, "start-all", "--lifeline=stdin")
	require.NoError(t, reader.Close())
	api := awaitAPI(t, service, port)

	waitForOutput(t, service, initialAdminIgnored, fmt.Sprintf("addr=127.0.0.1:%d", port))
	assert.Equal(t, http.StatusUnauthorized, call(t, http.MethodPost, api+"/auth/login",
		map[string]string{"username": "admin", "password": adminPassword}, nil), "no administrator was created")
	assert.Equal(t, http.StatusNotFound, proxyLogin(t, port), "trusted-proxy login is off")
	client := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, socketOrigin+"/api/v1/health", "", nil, nil))
	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, socketOrigin+"/api/v1/auth/me", "", nil, nil))

	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
	assert.NotContains(t, service.Output(), adminPassword)
}

// proxyLogin asks the server on port to sign in the user that the
// trusted-proxy header names, from this host, and returns the status code.
func proxyLogin(t *testing.T, port int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/proxy-login", port), nil)
	require.NoError(t, err)
	req.Header.Set("X-Auth-User", "alice")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}
