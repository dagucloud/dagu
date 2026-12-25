// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClosingLifeline shows the desktop service exiting with code 0 when
// its standard input closes, while a run it started keeps running, with no
// signal, and succeeds.
func TestClosingLifeline(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step is a POSIX command")
	}
	install := newDesktopInstall(t)
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	started, release := filepath.Join(root, "started"), filepath.Join(root, "release")
	writeFile(t, filepath.Join(dags, "long.yaml"), fmt.Sprintf(`steps:
  - id: work
    run: touch %[1]q && until [ -e %[2]q ]; do sleep 0.05; done
`, started, release))
	install.writeProfile(t, profile{ConfigFile: filepath.Join(root, "config.yaml"), Paths: map[string]string{
		"paths.dags_dir": dags,
		"paths.data_dir": filepath.Join(root, "data"),
	}})
	service, api, lifeline := install.startService(t)
	// The run writes to the output of the service, so the harness sees the
	// service end only once the run ends. This cleanup, which runs before
	// the harness stops the service, ends the run of a failed test.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	var run struct {
		DagRunID string `json:"dagRunId"`
	}
	require.Equal(t, http.StatusOK, send(t, serviceClient, http.MethodPost, api+"/dags/long/start", "", map[string]any{}, &run))
	require.Eventually(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	}, harness.WaitTimeout(t), 50*time.Millisecond, "the step did not start")

	require.NoError(t, lifeline.Close())

	require.Eventually(t, func() bool { return !procutil.IsAlive(service.PID()) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the service did not stop while the run waited")
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	requireExit(t, service, 0)
	require.Eventually(t, func() bool {
		result := install.run(t, []string{"DAGU_HOME="}, "status", "--run-id="+run.DagRunID, "long")
		return result.ExitCode() == 0 && strings.Contains(result.Stdout(), "Succeeded")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the run did not succeed after the service stopped")
}

// TestDesktopServiceWithoutMarker shows start-all with a lifeline in desktop
// mode on a binary without the marker: it holds the profile lock in the
// runtime folder, and stops with code 0 when its lifeline closes.
func TestDesktopServiceWithoutMarker(t *testing.T) {
	t.Parallel()
	// The binary must not reach the Desktop folder of the user.
	require.NoError(t, harness.RequireTestHooks(harness.Binary(t)))
	install := newInstall(t, harness.Binary(t))

	service, _, lifeline := install.startService(t)

	locks, err := filepath.Glob(filepath.Join(install.folder, runtimeFolder, "*.lock"))
	require.NoError(t, err)
	assert.NotEmpty(t, locks)
	require.NoError(t, lifeline.Close())
	requireExit(t, service, 0)
}

// TestStopEndsStartLockWait shows the desktop service that waits for the
// start lock of its profile exiting with code 0, having opened nothing, when
// its lifeline closes or a stopping signal arrives.
func TestStopEndsStartLockWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, service *harness.Process, lifeline *os.File)
	}{
		{name: "LifelineCloses", stop: func(t *testing.T, _ *harness.Process, lifeline *os.File) {
			require.NoError(t, lifeline.Close())
		}},
		{name: "SignalArrives", stop: func(t *testing.T, service *harness.Process, _ *os.File) {
			if runtime.GOOS == "windows" {
				t.Skip("the test stops the service with SIGTERM")
			}
			process, err := os.FindProcess(service.PID())
			require.NoError(t, err)
			require.NoError(t, process.Signal(syscall.SIGTERM))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			install := newDesktopInstall(t)
			p := install.writeServerProfile(t)
			run := filepath.Join(install.folder, runtimeFolder)
			require.NoError(t, fileutil.MkdirPrivate(run))
			lock, err := fileutil.TryLockFile(t.Context(), filepath.Join(run, p.key(t)+".start.lock"), 0o600)
			require.NoError(t, err)
			t.Cleanup(func() { _ = lock.Unlock() })
			// DEBUG logs that the service takes the start lock, which it
			// does once it watches for a stop.
			service, lifeline := install.startDesktopService(t, append(serverEnv(harness.FreePort(t)), "DEBUG=1"))
			waitForOutput(t, service, "Taking the start lock of the profile")

			tc.stop(t, service, lifeline)

			requireExit(t, service, 0)
			assert.NotContains(t, service.Output(), serverListening)
		})
	}
}

// TestLifelineTakesOnlyStdin shows start-all refusing another lifeline
// before it opens anything.
func TestLifelineTakesOnlyStdin(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)

	result := install.run(t, startAllEnv, startAllArgs(harness.FreePort(t), "--lifeline=fd")...)

	result.ExpectExitCode(1)
	result.ExpectStderrContains(`--lifeline takes only stdin, not "fd"`)
	assert.NoDirExists(t, filepath.Join(install.folder, runtimeFolder))
}

// startService starts the desktop service of the install on a free port of
// 127.0.0.1. It returns the service, its API once it answers, and the write
// end of its lifeline.
func (d *desktopInstall) startService(t *testing.T) (*harness.Process, string, *os.File) {
	t.Helper()
	port := harness.FreePort(t)
	service, lifeline := d.startDesktopService(t, serverEnv(port))
	return service, awaitAPI(t, service, port), lifeline
}

// startDesktopService starts start-all --lifeline=stdin of the install with
// env and args, and returns it and the write end of its lifeline, which
// stays open until the test ends unless the test closes it.
func (d *desktopInstall) startDesktopService(t *testing.T, env []string, args ...string) (*harness.Process, *os.File) {
	t.Helper()
	reader, lifeline, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = lifeline.Close() })
	service := d.dagu.StartWithStdin(d.serviceEnv(env), reader, append([]string{"start-all", "--lifeline=stdin"}, args...)...)
	// The service holds its own end.
	require.NoError(t, reader.Close())
	return service, lifeline
}

// runDesktopService runs start-all --lifeline=stdin of the install with env
// and args until it exits, with its lifeline open.
func (d *desktopInstall) runDesktopService(t *testing.T, env []string, args ...string) *harness.Result {
	t.Helper()
	reader, lifeline, err := os.Pipe()
	require.NoError(t, err)
	defer func() { _ = lifeline.Close() }()
	defer func() { _ = reader.Close() }()
	return d.dagu.RunWithStdin(d.serviceEnv(env), reader, append([]string{"start-all", "--lifeline=stdin"}, args...)...)
}

// The desktop services of these tests sign in with basic authentication,
// since the service refuses a profile without sign-in.
const (
	serviceUser     = "desktop"
	servicePassword = "service-test-password"
)

// serviceClient sends the credentials of serviceEnv with each request.
var serviceClient = &http.Client{Transport: basicAuthTransport{}}

type basicAuthTransport struct{}

func (basicAuthTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(serviceUser, servicePassword)
	return http.DefaultTransport.RoundTrip(r)
}

// basicAuthEnv signs in with the credentials of serviceClient.
var basicAuthEnv = []string{
	"DAGU_AUTH_MODE=basic",
	"DAGU_AUTH_BASIC_USERNAME=" + serviceUser,
	"DAGU_AUTH_BASIC_PASSWORD=" + servicePassword,
}

// serviceEnv is the environment of a desktop service of the install: basic
// authentication, a profile that Dagu Desktop runs, unless env says
// otherwise, and then env.
func (d *desktopInstall) serviceEnv(env []string) []string {
	return append(append(append([]string{}, basicAuthEnv...), env...), d.env...)
}

// requireExit fails unless process exits with code within the wait timeout.
func requireExit(t *testing.T, process *harness.Process, code int) {
	t.Helper()
	select {
	case <-process.Done():
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatalf("the process did not exit: %s", process.Output())
	}
	require.Equal(t, code, process.ExitCode(), process.FailureOutput())
}
