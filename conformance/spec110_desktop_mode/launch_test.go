// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// launchReport is the line of the report pipe.
type launchReport struct {
	InstanceID          string  `json:"instanceId"`
	URL                 *string `json:"url"`
	TCPError            string  `json:"tcpError"`
	SocketError         string  `json:"socketError"`
	StoreKeyFingerprint string  `json:"storeKeyFingerprint"`
}

// TestLaunchRecordAndReport shows the desktop service writing the launch
// record of its launch ID with its process ID, reporting its instance, URL,
// and store key fingerprint in one line on its report pipe, which it then
// closes, and removing the record when it stops.
func TestLaunchRecordAndReport(t *testing.T) {
	t.Parallel()
	skipWithoutExtraFiles(t)
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	port := harness.FreePort(t)

	service, lifeline, pipe := install.startReportingService(t, serverEnv(port), "--launch-id=launch-1")

	report := decodeLaunchReport(t, readPipe(t, pipe))
	require.NotNil(t, report.URL)
	assert.Equal(t, fmt.Sprintf("http://127.0.0.1:%d", port), *report.URL)
	assert.Empty(t, report.TCPError)
	assert.NotEmpty(t, report.StoreKeyFingerprint)
	// On a new data folder the service reports while it migrates, with
	// admission closed, and opens admission once healthy.
	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	health := pollHealth(t, service, socket, socketOrigin+"/api/v1",
		func(h migrationHealth) bool { return h.Status == "healthy" })
	assert.Equal(t, health.InstanceID, report.InstanceID)
	assert.Equal(t, "open", health.Admission)
	record := filepath.Join(install.folder, runtimeFolder, p.key(t)+".launch-1.launch.json")
	assert.Equal(t, map[string]any{"launchId": "launch-1", "pid": float64(service.PID())}, readJSON(t, record))

	require.NoError(t, lifeline.Close())

	requireExit(t, service, 0)
	assert.NoFileExists(t, record)
}

// TestReportTCPInUse shows the desktop service whose TCP port is taken
// reporting no URL and why, and serving on its local socket.
func TestReportTCPInUse(t *testing.T) {
	t.Parallel()
	skipWithoutExtraFiles(t)
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	port := harness.FreePort(t)
	taken, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = taken.Close() })

	service, lifeline, pipe := install.startReportingService(t, serverEnv(port))

	report := decodeLaunchReport(t, readPipe(t, pipe))
	assert.Nil(t, report.URL)
	assert.Contains(t, report.TCPError, "address already in use")
	assert.Empty(t, report.SocketError)
	select {
	case <-service.Done():
		t.Fatalf("the service stopped: %s", service.FailureOutput())
	case <-time.After(time.Second):
	}
	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
}

// TestLaunchRefusedByProfileLock shows a launch that another service of the
// profile keeps from starting closing its report pipe empty and leaving the
// launch record of that service in place.
func TestLaunchRefusedByProfileLock(t *testing.T) {
	t.Parallel()
	skipWithoutExtraFiles(t)
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	first, _, firstPipe := install.startReportingService(t, serverEnv(harness.FreePort(t)), "--launch-id=first")
	decodeLaunchReport(t, readPipe(t, firstPipe))

	second, _, secondPipe := install.startReportingService(t, serverEnv(harness.FreePort(t)), "--launch-id=second")

	assert.Empty(t, readPipe(t, secondPipe))
	requireExit(t, second, 1)
	assert.Contains(t, second.Output(), fmt.Sprintf("Another Dagu serves this profile (process %d)", first.PID()))
	run := filepath.Join(install.folder, runtimeFolder)
	assert.FileExists(t, filepath.Join(run, p.key(t)+".first.launch.json"))
	assert.NoFileExists(t, filepath.Join(run, p.key(t)+".second.launch.json"))
}

// TestLaunchFlagsRefused shows start-all exiting with code 1 at start for a
// launch flag without the lifeline, a launch ID of the wrong form, and a
// report pipe that names no open pipe.
func TestLaunchFlagsRefused(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)

	result := install.run(t, startAllEnv, startAllArgs(harness.FreePort(t), "--launch-id=launch-1")...)
	result.ExpectExitCode(1)
	result.ExpectStderrContains("--launch-id needs --lifeline=stdin")

	result = install.runDesktopService(t, serverEnv(harness.FreePort(t)), "--launch-id=not_valid")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("must be 1 to 64 letters, digits, and hyphens")

	result = install.runDesktopService(t, serverEnv(harness.FreePort(t)), "--report-pipe=99")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("--report-pipe 99: names no open pipe")
}

// startReportingService starts the desktop service of the install with
// env and args and a report pipe. It returns the service, the write end of
// its lifeline, and the read end of its report pipe.
func (d *desktopInstall) startReportingService(t *testing.T, env []string, args ...string) (*harness.Process, *os.File, *os.File) {
	t.Helper()
	lifelineReader, lifeline, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = lifeline.Close() })
	pipe, pipeWriter, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pipe.Close() })
	args = append([]string{"start-all", "--lifeline=stdin", "--report-pipe=3"}, args...)
	service := d.dagu.StartWithFiles(d.serviceEnv(env), lifelineReader, []*os.File{pipeWriter}, args...)
	// The service holds its own ends.
	require.NoError(t, lifelineReader.Close())
	require.NoError(t, pipeWriter.Close())
	return service, lifeline, pipe
}

// readPipe reads pipe until the service closes it.
func readPipe(t *testing.T, pipe *os.File) string {
	t.Helper()
	read := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(pipe)
		read <- string(data)
	}()
	select {
	case data := <-read:
		return data
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatal("the report pipe stayed open")
		return ""
	}
}

// decodeLaunchReport decodes data, which must be one line of JSON.
func decodeLaunchReport(t *testing.T, data string) launchReport {
	t.Helper()
	require.True(t, strings.HasSuffix(data, "\n"), "report %q", data)
	require.Equal(t, 1, strings.Count(data, "\n"), "report %q", data)
	var report launchReport
	require.NoError(t, json.Unmarshal([]byte(data), &report))
	require.NotEmpty(t, report.InstanceID)
	return report
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test-owned file
	require.NoError(t, err)
	var value map[string]any
	require.NoError(t, json.Unmarshal(data, &value))
	return value
}

// skipWithoutExtraFiles skips a test that passes a pipe as a file
// descriptor, which os/exec does not do on Windows.
func skipWithoutExtraFiles(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("os/exec passes no extra files on Windows")
	}
}
