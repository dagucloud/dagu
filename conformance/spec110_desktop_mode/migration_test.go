// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3"
	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cliEnv is the environment of a desktop CLI command, which reads the
// desktop profile.
var cliEnv = []string{"DAGU_HOME="}

// migrationHealth is the health answer while a migration waits.
type migrationHealth struct {
	Status          string `json:"status"`
	InstanceID      string `json:"instanceId"`
	ProfileID       string `json:"profileId"`
	Admission       string `json:"admission"`
	AdmissionReason string `json:"admissionReason"`
	Migration       struct {
		Phase      string   `json:"phase"`
		WaitingFor []string `json:"waitingFor"`
	} `json:"migration"`
}

// TestMigrationWaitsForRuns shows the desktop service that finds state to
// migrate while a run runs. It cancels no run: it reports on its report pipe
// and answers health on TCP and on the socket with the run it waits for,
// naming itself and its admission on the socket only, and every other
// request with 503, while the desktop CLI refuses to migrate. Meanwhile its
// private discovery record names it, and the start lock is free. Closing
// the lifeline ends the wait with nothing migrated and removes the record.
// The next service, on port 0, migrates once the run finishes and serves at
// the URL it reported while it waited, with its record, and the run has
// succeeded.
func TestMigrationWaitsForRuns(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step is a POSIX command")
	}
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	root := t.TempDir()
	started, release := filepath.Join(root, "started"), filepath.Join(root, "release")
	writeFile(t, filepath.Join(p.dagsDir, "long.yaml"), fmt.Sprintf(`steps:
  - id: work
    run: touch %[1]q && until [ -e %[2]q ]; do sleep 0.05; done
`, started, release))
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	// No dagu command runs before the data folder is migrated, so the
	// embedded engine, which keeps its runs where v2 does, runs the run.
	engine, err := dagu.New(t.Context(), dagu.Options{
		HomeDir: t.TempDir(),
		DAGsDir: p.dagsDir,
		DataDir: p.dataDir,
		LogDir:  filepath.Join(install.folder, "store", "log_dir"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	run, err := engine.RunFile(t.Context(), filepath.Join(p.dagsDir, "long.yaml"), dagu.WithRunID("run-1"))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return fileutil.FileExists(started) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the step did not start")
	refused := "The data in " + p.dataDir + " needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again."
	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))

	port := harness.FreePort(t)
	service, lifeline, pipe := install.startReportingService(t, migrationEnv(port))
	report := decodeLaunchReport(t, readPipe(t, pipe))
	require.NotNil(t, report.URL)
	assert.Equal(t, fmt.Sprintf("http://127.0.0.1:%d", port), *report.URL)
	assert.NotEmpty(t, report.StoreKeyFingerprint)
	waiting := func(h migrationHealth) bool { return h.Migration.Phase == "waiting-for-runs" }
	overSocket := pollHealth(t, service, socket, socketOrigin+"/api/v1", waiting)
	assert.Equal(t, "migrating", overSocket.Status)
	assert.Equal(t, report.InstanceID, overSocket.InstanceID)
	assert.Equal(t, p.id(t), overSocket.ProfileID)
	assert.Equal(t, "closed", overSocket.Admission)
	assert.NotEmpty(t, overSocket.AdmissionReason)
	assert.Equal(t, []string{"long:run-1"}, overSocket.Migration.WaitingFor)
	// TCP, which may face a network, tells only the progress.
	overTCP := pollHealth(t, service, http.DefaultClient, apiURL(port), waiting)
	assert.Equal(t, migrationHealth{Status: overSocket.Status, Migration: overSocket.Migration}, overTCP)
	assert.Equal(t, http.StatusServiceUnavailable, call(t, http.MethodGet, apiURL(port)+"/dags", nil, nil))
	result := install.run(t, cliEnv, "status", "--run-id=run-1", "long")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(refused)
	private := filepath.Join(install.folder, runtimeFolder, webServersFolder, report.InstanceID+".json")
	r := readRecord(t, private)
	assert.Equal(t, report.URL, r.URL)
	assert.True(t, r.LocalSocket)
	startLock, err := fileutil.TryLockFile(t.Context(), filepath.Join(install.folder, runtimeFolder, p.key(t)+".start.lock"), 0o600)
	require.NoError(t, err, "the start lock is held while the migration waits")
	require.NoError(t, startLock.Unlock())

	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
	assert.NoFileExists(t, private)
	install.run(t, cliEnv, "status", "--run-id=run-1", "long").ExpectStderrContains(refused)

	service, lifeline, pipe = install.startReportingService(t, migrationEnv(0))
	report = decodeLaunchReport(t, readPipe(t, pipe))
	require.NotNil(t, report.URL)
	api := *report.URL + "/api/v1"
	pollHealth(t, service, http.DefaultClient, api, waiting)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	status, err := run.Wait(t.Context())
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	pollHealth(t, service, http.DefaultClient, api, func(h migrationHealth) bool { return h.Status == "healthy" })
	private = filepath.Join(install.folder, runtimeFolder, webServersFolder, report.InstanceID+".json")
	require.Eventually(t, func() bool { return fileutil.FileExists(private) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the service wrote no record once it migrated")
	result = install.run(t, cliEnv, "status", "--run-id=run-1", "long")
	result.ExpectExitCode(0)
	assert.Contains(t, result.Stdout(), "Succeeded")
	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
}

// TestMigrationStopsRunsOnRequest shows the desktop service whose migration
// waits for two runs. Only its local socket takes the request to stop them,
// and only by POST: over TCP the request gets 503, as any other. Once asked,
// the service cancels both runs, and it migrates once their processes end.
// The report lists the runs as cancelled, and the socket of the migrated
// service has no such route.
func TestMigrationStopsRunsOnRequest(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step is a POSIX command")
	}
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	dag := filepath.Join(p.dagsDir, "long.yaml")
	writeFile(t, dag, "steps:\n  - id: work\n    run: sleep 120\n")
	// No dagu command runs before the data folder is migrated, so the
	// embedded engine, which keeps its runs where v2 does, runs the runs.
	engine, err := dagu.New(t.Context(), dagu.Options{
		HomeDir: t.TempDir(),
		DAGsDir: p.dagsDir,
		DataDir: p.dataDir,
		LogDir:  filepath.Join(install.folder, "store", "log_dir"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	var runs []*dagu.Run
	for _, id := range []string{"run-1", "run-2"} {
		run, err := engine.RunFile(t.Context(), dag, dagu.WithRunID(id))
		require.NoError(t, err)
		runs = append(runs, run)
	}
	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	stopRuns := socketOrigin + "/api/v1/desktop/migration/stop-runs"

	port := harness.FreePort(t)
	service, lifeline := install.startDesktopService(t, append(migrationEnv(port),
		"DAGU_AUTH_MODE=builtin", "DAGU_AUTH_BASIC_USERNAME=", "DAGU_AUTH_BASIC_PASSWORD="))
	pollHealth(t, service, socket, socketOrigin+"/api/v1", func(h migrationHealth) bool {
		return h.Migration.Phase == "waiting-for-runs" && len(h.Migration.WaitingFor) == 2
	})
	assert.Equal(t, http.StatusServiceUnavailable, call(t, http.MethodPost, apiURL(port)+"/desktop/migration/stop-runs", nil, nil))
	code, _, header := request(t, socket, http.MethodGet, stopRuns, nil, nil)
	assert.Equal(t, http.StatusMethodNotAllowed, code)
	assert.Equal(t, http.MethodPost, header.Get("Allow"))

	assert.Equal(t, http.StatusNoContent, send(t, socket, http.MethodPost, stopRuns, "", nil, nil))
	for _, run := range runs {
		status, _ := run.Wait(t.Context())
		require.NotNil(t, status)
		assert.Equal(t, "aborted", status.Status)
	}
	pollHealth(t, service, socket, socketOrigin+"/api/v1", func(h migrationHealth) bool { return h.Status == "healthy" })
	// The desktop user may call every route that exists.
	status, body, _ := request(t, socket, http.MethodPost, socketOrigin+"/api/v1/desktop/setup", nil,
		map[string]string{"username": "alice", "password": userPassword})
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, http.StatusNotFound, send(t, socket, http.MethodPost, stopRuns, "", nil, nil))
	result := install.run(t, cliEnv, "migrate", "workspaces")
	result.ExpectExitCode(0)
	assert.Contains(t, result.Stdout(), "long:run-1")
	assert.Contains(t, result.Stdout(), "long:run-2")
	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
}

// launch runs the desktop service of the install until it is healthy, then
// closes its lifeline, as Dagu Desktop does when it opens a profile. The
// service migrates the data folder of the profile; in desktop mode no other
// process does, and each refuses a data folder that needs a migration.
func (d *desktopInstall) launch(t *testing.T) {
	t.Helper()
	port := harness.FreePort(t)
	service, lifeline := d.startDesktopService(t, serverEnv(port))
	pollHealth(t, service, http.DefaultClient, apiURL(port), func(h migrationHealth) bool { return h.Status == "healthy" })
	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
}

// TestDesktopCLIMigratesWhereDesktopCannotRun shows the desktop CLI on a
// Desktop folder whose socket path is longer than any OS allows. Dagu
// Desktop runs no profile there, so the CLI migrates the profile's state
// itself rather than waiting for a desktop service.
func TestDesktopCLIMigratesWhereDesktopCannotRun(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.useFolder(t, filepath.Join(shortTempDir(t), strings.Repeat("d", 110)))
	p := install.writeServerProfile(t)

	result := install.run(t, cliEnv, "history")

	result.ExpectExitCode(0)
	result.ExpectStderrNotContains("needs an update that Dagu Desktop runs")
	assert.DirExists(t, filepath.Join(p.dataDir, "namespaces"))
}

// migrationEnv is the environment of a desktop service whose web server
// listens on port of 127.0.0.1.
func migrationEnv(port int) []string {
	return append(serverEnv(port), cliEnv...)
}

// pollHealth waits until the health of api, which client reaches, answers
// 200 with a body that ok accepts, and returns that body. It fails when
// service exits first.
func pollHealth(t *testing.T, service *harness.Process, client *http.Client, api string, ok func(migrationHealth) bool) migrationHealth {
	t.Helper()
	var last migrationHealth
	lastCode := 0
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		select {
		case <-service.Done():
			require.FailNowf(t, "the service exited", "%s", service.FailureOutput())
		default:
		}
		var h migrationHealth
		if lastCode = send(t, client, http.MethodGet, api+"/health", "", nil, &h); lastCode == http.StatusOK {
			last = h
			if ok(h) {
				return h
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	data, _ := json.Marshal(last)
	require.FailNowf(t, "health did not answer as expected", "last answer: %d %s\n%s",
		lastCode, data, service.Output())
	return last
}

// TestServiceLeavesReturnedDataAlone shows the desktop service on a data
// folder that dagu migrate undo gave back to v2. In place of a report, it
// writes why on its report pipe, for the window of Dagu Desktop, and exits
// with code 1. The desktop CLI refuses with the same words, and the data
// folder keeps each of its files as it was.
func TestServiceLeavesReturnedDataAlone(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	// Each command of v2 and v3 makes the store key and the folder of CLI
	// contexts before it reads the data, so data that went back to v2 has
	// both.
	_, err := crypto.ResolveKey(p.dataDir)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(p.dataDir, "contexts"), 0o750))
	status := filepath.Join(p.dataDir, "migration", "status.json")
	writeFile(t, status, `{"phase": "undone"}`)
	undone := time.Date(2027, time.January, 12, 15, 0, 0, 0, time.Local)
	require.NoError(t, os.Chtimes(status, undone, undone))
	refused := "The data in " + p.dataDir + " went back to Dagu v2 on 2027-01-12, so this version leaves it alone.\n" +
		"Install the latest v2 release to use it. To update it to v3 again, run: dagu migrate redo"
	before := modTimes(t, p.dataDir)

	service, _, pipe := install.startReportingService(t, migrationEnv(harness.FreePort(t)))

	line := readPipe(t, pipe)
	var failure struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(line), &failure), line)
	assert.Equal(t, refused, failure.Error)
	requireExit(t, service, 1)
	result := install.run(t, cliEnv, "history")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(refused)
	assert.Equal(t, before, modTimes(t, p.dataDir))
}

// modTimes returns the modification time of each file and directory below
// root, by its path.
func modTimes(t *testing.T, root string) map[string]time.Time {
	t.Helper()
	times := make(map[string]time.Time)
	require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		times[path] = info.ModTime()
		return nil
	}))
	return times
}
