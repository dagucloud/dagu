// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// webServersFolder holds the discovery records in the data folder and in the
// runtime folder.
const webServersFolder = "web-servers"

// health is what Spec 110 adds to the health answer on the local socket.
type health struct {
	InstanceID      string `json:"instanceId"`
	ProfileID       string `json:"profileId"`
	Scheduler       string `json:"scheduler"`
	ActiveScheduler string `json:"activeScheduler"`
}

// record is a discovery record.
type record struct {
	InstanceID  string    `json:"instanceId"`
	ProfileID   string    `json:"profileId"`
	Version     string    `json:"version"`
	Host        string    `json:"host"`
	PID         int       `json:"pid"`
	StartedAt   time.Time `json:"startedAt"`
	URL         *string   `json:"url"`
	BasePath    string    `json:"basePath"`
	APIPath     string    `json:"apiPath"`
	LocalSocket bool      `json:"localSocket"`
	Coordinator string    `json:"coordinator"`
}

// TestDiscoveryRecords shows a server reporting its instance, its profile,
// and its scheduler on health over its local socket, and none of them over
// TCP, which may face a network. It writes a record of that instance in the
// data folder and a private one in the runtime folder, which it removes when
// it stops.
func TestDiscoveryRecords(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)
	server := install.startSocketServer(t, "start-all", port)

	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	h := waitForHealth(t, socket, socketOrigin+"/api/v1", func(h health) bool { return h.Scheduler == "active" })

	assert.Equal(t, p.id(t), h.ProfileID)
	require.NotEmpty(t, h.InstanceID)
	assert.Equal(t, health{}, waitForHealth(t, http.DefaultClient, apiURL(port), func(health) bool { return true }))
	hostname, err := os.Hostname()
	require.NoError(t, err)
	shared := filepath.Join(p.dataDir, webServersFolder, h.InstanceID+".json")
	private := filepath.Join(install.folder, runtimeFolder, webServersFolder, h.InstanceID+".json")
	for _, path := range []string{shared, private} {
		r := readRecord(t, path)
		assert.Equal(t, h.InstanceID, r.InstanceID, path)
		assert.Equal(t, h.ProfileID, r.ProfileID, path)
		assert.NotEmpty(t, r.Version, path)
		assert.Equal(t, hostname, r.Host, path)
		assert.Equal(t, server.PID(), r.PID, path)
		assert.False(t, r.StartedAt.IsZero(), path)
		assert.Equal(t, new(fmt.Sprintf("http://127.0.0.1:%d", port)), r.URL, path)
		assert.Empty(t, r.BasePath, path)
		assert.Equal(t, "/api/v1", r.APIPath, path)
		assert.True(t, r.LocalSocket, path)
		// The fields are those of the spec, so the record holds no secret,
		// and no coordinator runs.
		assert.Equal(t, []string{
			"apiPath", "basePath", "host", "instanceId", "localSocket", "pid",
			"profileId", "startedAt", "url", "version",
		}, recordFields(t, path), path)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(private)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	if runtime.GOOS == "windows" {
		return // The harness cannot ask a Windows process to stop gracefully.
	}
	server.Stop()
	assert.NoFileExists(t, shared)
	assert.NoFileExists(t, private)
}

// TestSchedulerStandby shows the second server on one data folder reporting
// its scheduler on standby and naming the host of the active one.
func TestSchedulerStandby(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	// Both servers serve the local socket, where health tells the scheduler.
	writeFile(t, p.configFile, "server:\n  local_socket: true\n")
	install.launch(t)
	install.startServer(t, harness.FreePort(t))
	waitForHealth(t, socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock")), socketOrigin+"/api/v1",
		func(h health) bool { return h.Scheduler == "active" })
	second := p
	second.dagsDir = filepath.Join(t.TempDir(), "other-dags")

	install.startServer(t, harness.FreePort(t), "--dags="+second.dagsDir)

	h := waitForHealth(t, socketClient(filepath.Join(install.folder, runtimeFolder, second.key(t)+".sock")), socketOrigin+"/api/v1",
		func(h health) bool { return h.Scheduler == "standby" && h.ActiveScheduler != "" })
	hostname, err := os.Hostname()
	require.NoError(t, err)
	assert.Equal(t, hostname, h.ActiveScheduler)
}

// TestPrivateRecordRefusesServer shows a start-all in desktop mode refusing a
// profile whose private discovery record names a process that runs, such as
// a server outside desktop mode that started after Dagu Desktop decided to
// start its own.
func TestPrivateRecordRefusesServer(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	run := filepath.Join(install.folder, runtimeFolder)
	require.NoError(t, fileutil.MkdirPrivate(run))
	startedAt, ok := procutil.StartTime(os.Getpid())
	require.True(t, ok)
	data, err := json.Marshal(record{
		InstanceID: "other",
		ProfileID:  p.id(t),
		PID:        os.Getpid(),
		StartedAt:  time.UnixMilli(startedAt).UTC(),
	})
	require.NoError(t, err)
	writeFile(t, filepath.Join(run, webServersFolder, "other.json"), string(data))

	result := install.run(t, startAllEnv, startAllArgs(harness.FreePort(t))...)

	result.ExpectExitCode(1)
	result.ExpectStderrContains(fmt.Sprintf("Another Dagu serves this profile (process %d)", os.Getpid()))
	assert.NotContains(t, result.Stdout()+result.Stderr(), serverListening)
}

// TestServerOutsideDesktopMode shows a server of a binary without the marker
// writing a private record when the runtime folder exists, taking no
// profile lock, and removing its records when it stops.
func TestServerOutsideDesktopMode(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	run := filepath.Join(install.folder, runtimeFolder)
	require.NoError(t, fileutil.MkdirPrivate(run))
	home := t.TempDir()
	port := harness.FreePort(t)
	env := append([]string{"DAGU_HOME=" + home}, install.env...)

	server := install.dagu.StartWithEnv(env, "server", "--port="+strconv.Itoa(port))
	// The first start migrates the new data folder before the server
	// listens, and the test stops a server that listens.
	waitForOutput(t, server, serverListening)

	shared := recordIn(t, filepath.Join(home, "data", webServersFolder))
	instance := readRecord(t, shared)
	assert.NotEmpty(t, instance.ProfileID)
	private := filepath.Join(run, webServersFolder, instance.InstanceID+".json")
	for _, path := range []string{shared, private} {
		r := readRecord(t, path)
		assert.Equal(t, instance.ProfileID, r.ProfileID, path)
		assert.Equal(t, server.PID(), r.PID, path)
	}
	locks, err := filepath.Glob(filepath.Join(run, "*.lock"))
	require.NoError(t, err)
	for _, lock := range locks {
		assert.True(t, strings.HasSuffix(lock, ".start.lock"), "a profile lock: %s", lock)
	}

	if runtime.GOOS == "windows" {
		return // The harness cannot ask a Windows process to stop gracefully.
	}
	server.Stop()
	assert.NoFileExists(t, shared)
	assert.NoFileExists(t, private)
}

// TestSocketServerRecord shows the records of a socket server saying that it
// serves the local socket.
func TestSocketServerRecord(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)

	install.startSocketServer(t, "server", port)

	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	h := waitForHealth(t, socket, socketOrigin+"/api/v1", func(h health) bool { return h.InstanceID != "" })
	for _, path := range []string{
		filepath.Join(p.dataDir, webServersFolder, h.InstanceID+".json"),
		filepath.Join(install.folder, runtimeFolder, webServersFolder, h.InstanceID+".json"),
	} {
		assert.True(t, readRecord(t, path).LocalSocket, path)
	}
}

// waitForHealth waits until the health of the API at api, which client
// reaches, answers and satisfies ok, and returns that answer.
func waitForHealth(t *testing.T, client *http.Client, api string, ok func(health) bool) health {
	t.Helper()
	var last health
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/health", nil)
		if err != nil {
			return false
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var h health
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&h) != nil {
			return false
		}
		last = h
		return ok(h)
	}, harness.WaitTimeout(t), 100*time.Millisecond, "health of %s", api)
	return last
}

// recordIn waits for the discovery record that a server writes in dir once
// it listens, and returns its path. dir holds no other record.
func recordIn(t *testing.T, dir string) string {
	t.Helper()
	var path string
	require.Eventually(t, func() bool {
		paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
		if err != nil || len(paths) != 1 {
			return false
		}
		path = paths[0]
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond, "no discovery record in %s", dir)
	return path
}

// readRecord waits for the discovery record at path, which a server writes
// just after it listens, and returns it.
func readRecord(t *testing.T, path string) record {
	t.Helper()
	var r record
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(path)
		return err == nil && json.Unmarshal(data, &r) == nil
	}, harness.WaitTimeout(t), 50*time.Millisecond, "no discovery record %s", path)
	return r
}

// recordFields returns the sorted names of the fields of the record at path.
func recordFields(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	return slices.Sorted(maps.Keys(fields))
}
