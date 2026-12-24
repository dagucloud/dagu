// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package clicache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

const program = "#!/bin/sh\necho agent\n"

// server serves files by path over HTTPS, counts the requests, and makes
// the cache trust it.
func server(t *testing.T, files map[string][]byte) (url string, requests *atomic.Int32) {
	t.Helper()
	requests = &atomic.Int32{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	trusted := srv.Client()
	trusted.CheckRedirect = httpsRedirect
	saved := client
	client = trusted
	t.Cleanup(func() { client = saved })
	return srv.URL, requests
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func archive(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: "README", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg}))
	_, err := w.Write([]byte("hi"))
	require.NoError(t, err)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}))
	_, err = io.WriteString(w, content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, z.Close())
	return buf.Bytes()
}

// oversized returns an archive with an entry name whose header says that
// it is larger than a build can be. The content is left out: unpack fails
// before it.
func oversized(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	w := tar.NewWriter(z)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: maxBuild + 1, Typeflag: tar.TypeReg}))
	require.NoError(t, z.Close())
	return buf.Bytes()
}

// A build is downloaded once, and its program is executable. A download
// that an ended process left is removed.
func TestFetch(t *testing.T) {
	packed := archive(t, "dist/agent-linux", program)
	url, requests := server(t, map[string][]byte{"/agent": []byte(program), "/agent.tar.gz": packed})
	dir := t.TempDir()
	left := filepath.Join(dir, digest([]byte(program))+".tmp-1")
	require.NoError(t, os.MkdirAll(filepath.Join(left, "build"), 0o700))

	for _, b := range []agentcli.Build{
		{URL: url + "/agent", SHA256: digest([]byte(program))},
		{URL: url + "/agent.tar.gz", SHA256: digest(packed), Program: "dist/agent-linux"},
	} {
		requests.Store(0)
		var log bytes.Buffer
		for range 2 {
			path, err := Fetch(context.Background(), dir, "agent", "1.0", b, &log)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(dir, b.SHA256, "agent"), path)
			data, err := os.ReadFile(path) //nolint:gosec // a file of the test
			require.NoError(t, err)
			require.Equal(t, program, string(data))
			// Windows has no mode bits of a program.
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				require.NoError(t, err)
				require.Equal(t, os.FileMode(programMode), info.Mode().Perm())
			}
		}
		require.Equal(t, int32(1), requests.Load())
		require.Equal(t, "Dagu downloads agent 1.0 for the sandbox, once for this host: "+b.URL+"\n", log.String())
	}
	require.NoDirExists(t, left)
}

// Find gives the program of a build once it is in place, and downloads
// nothing.
func TestFind(t *testing.T) {
	url, requests := server(t, map[string][]byte{"/agent": []byte(program)})
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}

	path, err := Find(dir, "agent", b)
	require.NoError(t, err)
	require.Empty(t, path)
	require.Zero(t, requests.Load())

	fetched, err := Fetch(context.Background(), dir, "agent", "1.0", b, io.Discard)
	require.NoError(t, err)
	path, err = Find(dir, "agent", b)
	require.NoError(t, err)
	require.Equal(t, fetched, path)
}

// A build that fails its check leaves nothing in the cache.
func TestFetchRefuses(t *testing.T) {
	big := oversized(t, "agent")
	url, _ := server(t, map[string][]byte{"/agent": []byte(program), "/agent.tar.gz": archive(t, "other", program), "/big.tar.gz": big})
	for _, tc := range []struct {
		name  string
		build agentcli.Build
		err   string
	}{
		{"another digest", agentcli.Build{URL: url + "/agent", SHA256: digest([]byte("other"))}, "its SHA-256 is " + digest([]byte(program))},
		{"no such file", agentcli.Build{URL: url + "/missing", SHA256: digest(nil)}, "404 Not Found"},
		{"no program in the archive", agentcli.Build{URL: url + "/agent.tar.gz", SHA256: digest(archive(t, "other", program)), Program: "agent"}, "the archive has no agent"},
		{"a program over the limit", agentcli.Build{URL: url + "/big.tar.gz", SHA256: digest(big), Program: "agent"}, "agent in the archive is larger than"},
		{"not HTTPS", agentcli.Build{URL: "http://example.com/agent", SHA256: digest(nil)}, "is not an HTTPS address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_, err := Fetch(context.Background(), dir, "agent", "1.0", tc.build, io.Discard)
			require.ErrorContains(t, err, tc.err)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			for _, e := range entries {
				require.Equal(t, tc.build.SHA256+".lock", e.Name())
			}
		})
	}
}
