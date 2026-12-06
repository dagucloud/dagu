// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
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
		// env is added to that of a desktop service under basic
		// authentication.
		env  []string
		want string
	}{
		{"NoAuth", []string{"DAGU_AUTH_MODE=none", "DAGU_AUTH_BASIC_USERNAME=", "DAGU_AUTH_BASIC_PASSWORD="},
			"This profile cannot run in Dagu Desktop: This profile has no sign-in (auth.mode: none)"},
		{"PublicURL", []string{"DAGU_PUBLIC_URL=https://dagu.example.com"},
			"This profile cannot run in Dagu Desktop: This profile is served at a fixed address (public_url)"},
		{"AllAddresses", []string{"DAGU_HOST=0.0.0.0"},
			"Dagu Desktop serves only on this computer: host is 0.0.0.0"},
		{"Tunnel", []string{"DAGU_TUNNEL_ENABLED=true"},
			"Dagu Desktop serves only on this computer: tunnel.enabled is true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			install := newDesktopInstall(t)
			p := install.writeServerProfile(t)

			result := install.runDesktopService(t, append(serverEnv(harness.FreePort(t)), tt.env...))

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
// off, and serving the local socket without server.local_socket.
func TestDesktopServiceOverrides(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	port := harness.FreePort(t)
	service, lifeline := install.startDesktopService(t, append(serverEnv(port),
		"DAGU_HOST=localhost",
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BASIC_USERNAME=",
		"DAGU_AUTH_BASIC_PASSWORD=",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD="+adminPassword,
		"DAGU_AUTH_PROXY_ENABLED=true",
		"DAGU_AUTH_PROXY_HEADERS_USER=X-Auth-User",
	))
	api := awaitAPI(t, service, port)

	waitForOutput(t, service, initialAdminIgnored, fmt.Sprintf("addr=127.0.0.1:%d", port))
	assert.Equal(t, http.StatusUnauthorized, call(t, http.MethodPost, api+"/auth/login",
		map[string]string{"username": "admin", "password": adminPassword}, nil), "no administrator was created")
	assert.Equal(t, http.StatusNotFound, proxyLogin(t, port), "trusted-proxy login is off")
	client := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	assert.Equal(t, http.StatusOK, send(t, client, http.MethodGet, socketOrigin+"/api/v1/health", "", nil, nil))

	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
	assert.NotContains(t, service.Output(), adminPassword)
}

// TestDesktopServiceHostFlag shows the --host=127.0.0.1 that the host passes
// winning over a config file with host: 0.0.0.0, which the service would
// otherwise refuse (TestDesktopServiceRefuses).
func TestDesktopServiceHostFlag(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	writeFile(t, p.configFile, "host: 0.0.0.0\n")
	port := harness.FreePort(t)
	// An empty DAGU_HOST leaves host to the config file.
	service, _ := install.startDesktopService(t, append(serverEnv(port), "DAGU_HOST="), "--host=127.0.0.1")

	awaitAPI(t, service, port)
	waitForOutput(t, service, fmt.Sprintf("addr=127.0.0.1:%d", port))
}

// TestDesktopServiceIgnoresSocketUser shows server.local_socket_user binding
// no one in the desktop service: a socket request without a credential gets
// 401, where a socket server that opts in acts as the user
// (TestLocalSocketUser).
func TestDesktopServiceIgnoresSocketUser(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	userRecord{ID: "alice", Role: "admin"}.write(t, p.usersDir)
	port := harness.FreePort(t)
	service, _ := install.startDesktopService(t, append(serverEnv(port),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BASIC_USERNAME=",
		"DAGU_AUTH_BASIC_PASSWORD=",
		"DAGU_SERVER_LOCAL_SOCKET_USER=alice",
	))
	awaitAPI(t, service, port)
	client := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))

	assert.Equal(t, http.StatusUnauthorized, send(t, client, http.MethodGet, socketOrigin+"/api/v1/auth/me", "", nil, nil))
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
