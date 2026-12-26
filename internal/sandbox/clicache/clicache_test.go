// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package clicache

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

const program = "#!/bin/sh\necho agent\n"

// server serves files by path over HTTPS, counts the requests, and makes
// the cache trust it.
func server(t *testing.T, files map[string][]byte) (url string, requests *atomic.Int32) {
	t.Helper()
	requests = &atomic.Int32{}
	url = serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	return url, requests
}

// serve serves h over HTTPS, and makes the cache trust it.
func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	saved := transport
	transport = srv.Client().Transport.(*http.Transport)
	t.Cleanup(func() { transport = saved })
	return srv.URL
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

// noRoom is the room of a fetch that needs no space made.
func noRoom(context.Context) error { return nil }

// A build is downloaded once, and its program is executable. room runs
// before the download, and again while the build is in place and held. A
// download that an ended process left is removed, and the lock of the
// download goes with the download.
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
		rooms := 0
		room := func(context.Context) error {
			rooms++
			if rooms == 1 {
				require.Zero(t, requests.Load(), "room runs before the download")
				return nil
			}
			require.FileExists(t, filepath.Join(dir, b.SHA256, "agent"))
			gone, err := remove(filepath.Join(dir, b.SHA256), time.Now())
			require.NoError(t, err)
			require.False(t, gone, "the build is held while room runs again")
			return nil
		}
		for range 2 {
			held, err := Fetch(context.Background(), dir, "agent", "1.0", b, room, &log)
			require.NoError(t, err)
			require.Equal(t, filepath.Join(dir, b.SHA256, "agent"), held.Program)
			data, err := os.ReadFile(held.Program) //nolint:gosec // a file of the test
			require.NoError(t, err)
			require.Equal(t, program, string(data))
			info, err := os.Stat(held.Program)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(programMode), info.Mode().Perm())
			require.NoError(t, held.Release())
		}
		require.Equal(t, int32(1), requests.Load())
		require.Equal(t, 2, rooms)
		require.Equal(t, "Dagu downloads agent 1.0 for the sandbox, once for this host: "+b.URL+"\n", log.String())
		require.NoFileExists(t, filepath.Join(dir, b.SHA256+lockSuffix))
	}
	require.NoDirExists(t, left)
}

// A fetch that waits for the download of another one says so, and then takes
// the build that the other put in place.
func TestFetchWaits(t *testing.T) {
	url, requests := server(t, map[string][]byte{"/agent": []byte(program)})
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}
	logged, log := io.Pipe()
	waited := make(chan error, 1)
	room := func(context.Context) error {
		if requests.Load() > 0 {
			return nil
		}
		go func() {
			held, err := Fetch(context.Background(), dir, "agent", "1.0", b, noRoom, log)
			waited <- errors.Join(err, held.Release())
		}()
		line, err := bufio.NewReader(logged).ReadString('\n')
		require.Equal(t, "Dagu already downloads agent 1.0 for another step or shell. This one waits.\n", line)
		return err
	}
	held, err := Fetch(context.Background(), dir, "agent", "1.0", b, room, io.Discard)
	require.NoError(t, err)
	require.NoError(t, <-waited)
	require.NoError(t, held.Release())
	require.Equal(t, int32(1), requests.Load())
}

// A server that sends nothing for maxSilence within a build fails its
// download, and the error names the server. Nothing stays in the cache.
func TestFetchSilent(t *testing.T) {
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, program[:4])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	saved := maxSilence
	maxSilence = 100 * time.Millisecond
	t.Cleanup(func() { maxSilence = saved })
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}

	_, err := Fetch(context.Background(), dir, "agent", "1.0", b, noRoom, io.Discard)
	require.ErrorContains(t, err, strings.TrimPrefix(url, "https://")+" sent nothing for 100ms")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// Find gives the program of a build once it is in place, and downloads
// nothing.
func TestFind(t *testing.T) {
	url, requests := server(t, map[string][]byte{"/agent": []byte(program)})
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}

	held, err := Find(dir, "agent", b)
	require.NoError(t, err)
	require.Nil(t, held)
	require.Zero(t, requests.Load())

	fetched, err := Fetch(context.Background(), dir, "agent", "1.0", b, noRoom, io.Discard)
	require.NoError(t, err)
	require.NoError(t, fetched.Release())
	held, err = Find(dir, "agent", b)
	require.NoError(t, err)
	require.Equal(t, fetched.Program, held.Program)
	require.NoError(t, held.Release())
}

// A build that fails its check, or for which room makes no space, before
// the download or with the build in place, leaves nothing in the cache.
func TestFetchRefuses(t *testing.T) {
	big := oversized(t, "agent")
	url, requests := server(t, map[string][]byte{"/agent": []byte(program), "/agent.tar.gz": archive(t, "other", program), "/big.tar.gz": big})
	full := errors.New("the disk is full")
	// noRoomForBuild makes space before the download, but none for the
	// build in place.
	rooms := 0
	noRoomForBuild := func(context.Context) error {
		rooms++
		if rooms > 1 {
			return full
		}
		return nil
	}
	for _, tc := range []struct {
		name  string
		build agentcli.Build
		room  func(context.Context) error
		err   string
		// requests counts the requests of the fetch.
		requests int32
	}{
		{"another digest", agentcli.Build{URL: url + "/agent", SHA256: digest([]byte("other"))}, noRoom, "its SHA-256 is " + digest([]byte(program)), 1},
		{"no such file", agentcli.Build{URL: url + "/missing", SHA256: digest(nil)}, noRoom, "404 Not Found", 1},
		{"no program in the archive", agentcli.Build{URL: url + "/agent.tar.gz", SHA256: digest(archive(t, "other", program)), Program: "agent"}, noRoom, "the archive has no agent", 1},
		{"a program over the limit", agentcli.Build{URL: url + "/big.tar.gz", SHA256: digest(big), Program: "agent"}, noRoom, "agent in the archive is larger than", 1},
		{"not HTTPS", agentcli.Build{URL: "http://example.com/agent", SHA256: digest(nil)}, noRoom, "is not an HTTPS address", 0},
		{"no room", agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}, func(context.Context) error { return full }, full.Error(), 0},
		{"no room for the build", agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}, noRoomForBuild, full.Error(), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			dir := t.TempDir()
			_, err := Fetch(context.Background(), dir, "agent", "1.0", tc.build, tc.room, io.Discard)
			require.ErrorContains(t, err, tc.err)
			require.Equal(t, tc.requests, requests.Load())
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

// Remove leaves a build that a step or a shell holds, or used since List
// returned it, and deletes it once none does. Find then finds nothing.
func TestRemove(t *testing.T) {
	url, _ := server(t, map[string][]byte{"/agent": []byte(program)})
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}
	fetched, err := Fetch(context.Background(), dir, "agent", "1.0", b, noRoom, io.Discard)
	require.NoError(t, err)
	found, err := Find(dir, "agent", b)
	require.NoError(t, err)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Dir(found.Program), old, old))
	listed := listOne(t, dir)

	for _, held := range []*Held{fetched, found} {
		gone, err := Remove(dir, listed)
		require.NoError(t, err)
		require.False(t, gone)
		require.FileExists(t, held.Program)
		require.NoError(t, held.Release())
	}
	gone, err := Remove(dir, listed)
	require.NoError(t, err)
	require.False(t, gone, "the releases marked the build used since it was listed")
	gone, err = Remove(dir, listOne(t, dir))
	require.NoError(t, err)
	require.True(t, gone)
	held, err := Find(dir, "agent", b)
	require.NoError(t, err)
	require.Nil(t, held)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// listOne returns the one build in dir.
func listOne(t *testing.T, dir string) Stored {
	t.Helper()
	builds, err := List(dir)
	require.NoError(t, err)
	require.Len(t, builds, 1)
	return builds[0]
}

// List gives each build with its size and its last use, which a release
// sets. It removes what an ended download or removal left, but not the
// work of a download that runs.
func TestList(t *testing.T) {
	url, _ := server(t, map[string][]byte{"/agent": []byte(program)})
	dir := t.TempDir()
	b := agentcli.Build{URL: url + "/agent", SHA256: digest([]byte(program))}
	held, err := Fetch(context.Background(), dir, "agent", "1.0", b, noRoom, io.Discard)
	require.NoError(t, err)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Dir(held.Program), old, old))
	ended := filepath.Join(dir, digest([]byte("ended"))+tmpSuffix+"1")
	require.NoError(t, os.MkdirAll(ended, 0o700))
	running := filepath.Join(dir, digest([]byte("running")))
	unlock, ok, err := tryLockDownload(running)
	require.NoError(t, err)
	require.True(t, ok)
	defer func() { require.NoError(t, unlock()) }()
	require.NoError(t, os.MkdirAll(running+tmpSuffix+"1", 0o700))

	builds, err := List(dir)
	require.NoError(t, err)
	require.Len(t, builds, 1)
	require.Equal(t, b.SHA256, builds[0].SHA256)
	require.Positive(t, builds[0].Size)
	require.WithinDuration(t, old, builds[0].LastUsed, time.Second)
	require.NoDirExists(t, ended)
	require.DirExists(t, running+tmpSuffix+"1")

	require.NoError(t, held.Release())
	builds, err = List(dir)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now(), builds[0].LastUsed, time.Minute)
}
