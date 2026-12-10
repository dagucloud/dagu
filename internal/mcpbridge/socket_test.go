// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpbridge

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testProfile = desktop.ProfileID("3c9e0000000000000000000000000000000000000000000000000000000000a4")

// The bridge reaches the server of the profile on the local socket, at the
// paths of its discovery record. When the server restarts with other paths,
// the bridge follows the new record.
func TestSocketFollowsRecord(t *testing.T) {
	t.Parallel()
	mcp := newTestServer(t)
	socket := newSocketServer(t, mcp)
	socket.serve(t, "first", "/dagu")
	relay := startRelay(t, socket.locator())
	lines := relay.lines(t)
	relay.send(t, initializeRequest(1))
	require.Contains(t, lines.next(t), `"result"`)
	relay.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	socket.serve(t, "second", "/other")
	relay.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	reply := lines.next(t)
	require.Contains(t, reply, `"id":2`)
	require.Contains(t, reply, `"echo"`)
	require.NoError(t, relay.close(t))
	assert.Equal(t, []string{"/dagu/api/v1/health", "/dagu/mcp", "/other/api/v1/health", "/other/mcp"}, socket.paths())
	assert.False(t, socket.healthGotKey.Load())
}

// The bridge sends nothing but the health request to a server that serves
// another profile, and needs a record that names the local socket.
func TestSocketRefusesServer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		profile     desktop.ProfileID
		localSocket bool
		want        func(path string) string
	}{
		"another profile": {
			profile:     desktop.ProfileID(strings.Repeat("b", 64)),
			localSocket: true,
			want:        func(path string) string { return "The local socket " + path + " belongs to another profile" },
		},
		"no socket record": {
			profile: testProfile,
			want:    func(string) string { return notRunningMessage },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socket := newSocketServer(t, newTestServer(t))
			socket.profile = tc.profile
			socket.localSocket = tc.localSocket
			socket.serve(t, "first", "")
			relay := startRelay(t, socket.locator())
			lines := relay.lines(t)

			relay.send(t, initializeRequest(1))

			var reply struct {
				Error struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal([]byte(lines.next(t)), &reply))
			require.Equal(t, undeliveredCode, reply.Error.Code)
			require.Equal(t, tc.want(socket.path), reply.Error.Message)
			require.NoError(t, relay.close(t))
			for _, path := range socket.paths() {
				require.True(t, strings.HasSuffix(path, "/health"), path)
			}
		})
	}
}

// socketServer serves mcp on a local socket, with a discovery record and
// the health endpoint of a Dagu server.
type socketServer struct {
	mcp     *testServer
	path    string
	records discovery.Folder
	// profile is the profile that health reports, and localSocket what the
	// record says of the socket.
	profile     desktop.ProfileID
	localSocket bool

	server       *http.Server
	instance     string
	healthGotKey atomic.Bool
	requests     chan string
}

func newSocketServer(t *testing.T, mcp *testServer) *socketServer {
	t.Helper()
	dir := shortTempDir(t)
	return &socketServer{
		mcp:         mcp,
		path:        filepath.Join(dir, "p.sock"),
		records:     discovery.Private(dir),
		profile:     testProfile,
		localSocket: true,
		requests:    make(chan string, 64),
	}
}

func (s *socketServer) locator() Socket {
	return Socket{Path: s.path, Records: s.records, Profile: testProfile}
}

// serve starts the server of instance under basePath on the socket, in
// place of the one before, whose record and connections it ends.
func (s *socketServer) serve(t *testing.T, instance, basePath string) {
	t.Helper()
	if s.server != nil {
		require.NoError(t, s.server.Close())
		require.NoError(t, s.records.Remove(s.instance))
	}
	s.instance = instance
	_ = os.Remove(s.path)
	listener, err := net.Listen("unix", s.path)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc(basePath+"/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		s.requests <- r.URL.Path
		if r.Header.Get("Authorization") != "" {
			s.healthGotKey.Store(true)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "healthy", "instanceId": instance, "profileId": string(s.profile)})
	})
	mux.HandleFunc(basePath+"/mcp", func(w http.ResponseWriter, r *http.Request) {
		s.requests <- r.URL.Path
		s.mcp.serveHTTP(w, r)
	})
	s.server = &http.Server{Handler: mux}
	go func() { _ = s.server.Serve(listener) }()
	t.Cleanup(func() { _ = s.server.Close() })
	require.NoError(t, s.records.Write(discovery.Record{
		InstanceID:  instance,
		ProfileID:   string(testProfile),
		PID:         os.Getpid(),
		BasePath:    basePath,
		APIPath:     basePath + "/api/v1",
		LocalSocket: s.localSocket,
	}))
}

// paths returns the paths of the requests the server got, each path once,
// sorted.
func (s *socketServer) paths() []string {
	var paths []string
	for {
		select {
		case path := <-s.requests:
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		default:
			slices.Sort(paths)
			return paths
		}
	}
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
