// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namespacesEnv turns namespaces on. The first start with namespaces on
// migrates the state of the data folder.
var namespacesEnv = []string{"DAGU_HOME=", "DAGU_EXPERIMENTAL_NAMESPACES=true"}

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
	// With namespaces off, the run keeps its state where the migration finds
	// it.
	run := install.dagu.StartWithEnv(append([]string{"DAGU_HOME="}, install.env...), "start", "--run-id=run-1", "long")
	require.Eventually(t, func() bool { return fileutil.FileExists(started) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the step did not start: %s", run.Output())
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
	result := install.run(t, namespacesEnv, "status", "--run-id=run-1", "long")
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
	install.run(t, namespacesEnv, "status", "--run-id=run-1", "long").ExpectStderrContains(refused)

	service, lifeline, pipe = install.startReportingService(t, migrationEnv(0))
	report = decodeLaunchReport(t, readPipe(t, pipe))
	require.NotNil(t, report.URL)
	api := *report.URL + "/api/v1"
	pollHealth(t, service, http.DefaultClient, api, waiting)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	requireExit(t, run, 0)
	pollHealth(t, service, http.DefaultClient, api, func(h migrationHealth) bool { return h.Status == "healthy" })
	private = filepath.Join(install.folder, runtimeFolder, webServersFolder, report.InstanceID+".json")
	require.Eventually(t, func() bool { return fileutil.FileExists(private) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the service wrote no record once it migrated")
	result = install.run(t, namespacesEnv, "status", "--run-id=run-1", "long")
	result.ExpectExitCode(0)
	assert.Contains(t, result.Stdout(), "Succeeded")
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

	result := install.run(t, namespacesEnv, "history")

	result.ExpectExitCode(0)
	result.ExpectStderrNotContains("needs an update that Dagu Desktop runs")
	assert.DirExists(t, filepath.Join(p.dataDir, "namespaces"))
}

// migrationEnv is the environment of a desktop service with namespaces on,
// whose web server listens on port of 127.0.0.1.
func migrationEnv(port int) []string {
	return append(serverEnv(port), namespacesEnv...)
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
