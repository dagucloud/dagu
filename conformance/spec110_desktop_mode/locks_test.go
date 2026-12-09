// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// serverListening is what start-all logs once its web server listens.
	serverListening = "Server is starting"
	runtimeFolder   = "run"
)

// serverProfile is a profile whose folders lie in a folder of its own.
type serverProfile struct {
	dataDir    string
	dagsDir    string
	usersDir   string
	configFile string
}

// TestProfileLockRefusesSecondServer shows a second start-all of a profile
// exiting before it opens a listener, naming the process that serves the
// profile, whose lock is <key>.lock in the private runtime folder.
func TestProfileLockRefusesSecondServer(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	first := install.startServer(t, harness.FreePort(t))
	waitForOutput(t, first, serverListening)

	second := install.run(t, startAllEnv, startAllArgs(harness.FreePort(t))...)

	second.ExpectExitCode(1)
	second.ExpectStderrContains(fmt.Sprintf("Another Dagu serves this profile (process %d)", first.PID()))
	assert.NotContains(t, second.Stdout()+second.Stderr(), serverListening)
	run := filepath.Join(install.folder, runtimeFolder)
	assert.FileExists(t, filepath.Join(run, p.key(t)+".lock"))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(run)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
}

// TestProfileLockEndsWithHolder shows that a server that is killed frees the
// profile for the next one.
func TestProfileLockEndsWithHolder(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	install.launch(t)
	first := install.startServer(t, harness.FreePort(t))
	waitForOutput(t, first, serverListening)

	first.Kill()

	waitForOutput(t, install.startServer(t, harness.FreePort(t)), serverListening)
}

// TestProfilesShareDataFolder shows that servers on one data folder whose
// DAGs folders differ are different profiles: both serve, and the scheduler
// leadership of the data folder decides which one schedules.
func TestProfilesShareDataFolder(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	install.launch(t)
	first := install.startServer(t, harness.FreePort(t))
	waitForOutput(t, first, serverListening)

	second := install.startServer(t, harness.FreePort(t), "--dags="+filepath.Join(t.TempDir(), "other-dags"))

	waitForOutput(t, second, serverListening)
}

// TestRuntimeFolderNotPrivate shows a server refusing a runtime folder that
// other accounts may use. os.Mkdir gives the folder the mode without the
// umask or, on Windows, an access list inherited from its parent rather
// than a protected one.
func TestRuntimeFolderNotPrivate(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	run := filepath.Join(install.folder, runtimeFolder)
	require.NoError(t, os.Mkdir(run, 0o750))
	require.NoError(t, os.Chmod(run, 0o750))

	result := install.run(t, startAllEnv, startAllArgs(harness.FreePort(t))...)

	result.ExpectExitCode(1)
	result.ExpectStderrContains("Runtime folder " + run + " must be private to this account")
}

// TestStartLockOrdersStop shows a stopping server keeping its web listener
// open while another process holds the start lock, and stopping once the
// lock is free.
func TestStartLockOrdersStop(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the test stops the server with SIGTERM")
	}
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)
	server := install.startServer(t, port)
	waitForOutput(t, server, serverListening)
	// The server releases the start lock just after it logs that it listens.
	startLock := filepath.Join(install.folder, runtimeFolder, p.key(t)+".start.lock")
	var lock *fileutil.FileLock
	require.Eventually(t, func() bool {
		var err error
		lock, err = fileutil.TryLockFile(t.Context(), startLock, 0o600)
		return err == nil
	}, harness.WaitTimeout(t), 50*time.Millisecond)
	process, err := os.FindProcess(server.PID())
	require.NoError(t, err)

	require.NoError(t, process.Signal(syscall.SIGTERM))

	time.Sleep(time.Second)
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	require.NoError(t, err, "the listener closed while another process held the start lock")
	require.NoError(t, conn.Close())
	require.NoError(t, lock.Unlock())
	select {
	case <-server.Done():
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatal("the server did not stop once the start lock was free")
	}
}

// TestQuietServerReleasesStartLock shows a server that prints no banner
// releasing the start lock once it listens, and serving on.
func TestQuietServerReleasesStartLock(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)
	server := install.startServer(t, port, "--quiet")
	startLock := filepath.Join(install.folder, runtimeFolder, p.key(t)+".start.lock")
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	require.Eventually(t, func() bool {
		lock, err := fileutil.TryLockFile(t.Context(), startLock, 0o600)
		if err != nil {
			return false
		}
		_ = lock.Unlock()
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	time.Sleep(500 * time.Millisecond)
	select {
	case <-server.Done():
		t.Fatalf("the server exited: %s", server.FailureOutput())
	default:
	}
}

// TestStartAllWithoutMarker shows a start-all of a binary without the marker
// leaving the runtime folder alone.
func TestStartAllWithoutMarker(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))

	waitForOutput(t, install.startServer(t, harness.FreePort(t)), serverListening)

	assert.NoDirExists(t, filepath.Join(install.folder, runtimeFolder))
}

// startAllEnv turns off the coordinator, whose fixed port parallel servers
// would share.
var startAllEnv = []string{"DAGU_COORDINATOR_ENABLED=false"}

func startAllArgs(port int, args ...string) []string {
	return append([]string{"start-all", portArg(port)}, args...)
}

// portArg is the flag that puts the web server on port.
func portArg(port int) string {
	return "--port=" + strconv.Itoa(port)
}

// startServer starts start-all of the install with its web server on port.
func (d *desktopInstall) startServer(t *testing.T, port int, args ...string) *harness.Process {
	t.Helper()
	process := d.dagu.StartWithEnv(append(append([]string{}, startAllEnv...), d.env...), startAllArgs(port, args...)...)
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("start-all output:\n%s", process.FailureOutput())
		}
	})
	return process
}

// writeServerProfile writes a settings file whose profile has its folders
// and config file in a new folder, and returns that profile.
func (d *desktopInstall) writeServerProfile(t *testing.T) serverProfile {
	t.Helper()
	root := t.TempDir()
	p := serverProfile{
		dataDir:    filepath.Join(root, "data"),
		dagsDir:    filepath.Join(root, "dags"),
		usersDir:   filepath.Join(root, "users"),
		configFile: filepath.Join(root, "config.yaml"),
	}
	d.writeProfile(t, profile{
		ConfigFile: p.configFile,
		Paths: map[string]string{
			"paths.data_dir":  p.dataDir,
			"paths.dags_dir":  p.dagsDir,
			"paths.users_dir": p.usersDir,
		},
	})
	return p
}

// key returns the profile key: the first 16 digits of the profile ID.
func (p serverProfile) key(t *testing.T) string {
	t.Helper()
	return p.id(t)[:16]
}

// id returns the profile ID: the SHA-256 of the version and the four paths,
// each ended by a NUL byte, with symbolic links resolved. Each path lies in
// a folder whose spelling the resolution fixes.
func (p serverProfile) id(t *testing.T) string {
	t.Helper()
	fields := "dagu-profile-v1\x00"
	for _, path := range []string{p.dataDir, p.dagsDir, p.usersDir, p.configFile} {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		require.NoError(t, err)
		fields += filepath.Join(dir, filepath.Base(path)) + "\x00"
	}
	sum := sha256.Sum256([]byte(fields))
	return hex.EncodeToString(sum[:])
}

// waitForOutput waits until process has written each of want.
func waitForOutput(t *testing.T, process *harness.Process, want ...string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		if containsAll(process.Output(), want) {
			return
		}
		select {
		case <-process.Done():
			if containsAll(process.Output(), want) {
				return
			}
			t.Fatalf("process exited before writing %q: %s", want, process.FailureOutput())
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatalf("process did not write %q: %s", want, process.Output())
}

func containsAll(output string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(output, part) {
			return false
		}
	}
	return true
}
