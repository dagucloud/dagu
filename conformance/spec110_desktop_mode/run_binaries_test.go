// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

const runBinariesDir = "run-binaries"

// TestRunBinaryCopy shows a start-all in desktop mode copying its binary
// into the Desktop folder, owner-only and with the markers, removing the
// copy of another build that no lease holds and keeping one that a lease
// holds. dagu upgrade refuses to replace the copy.
func TestRunBinaryCopy(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	install.writeProfile(t, profile{ConfigFile: filepath.Join(root, "config.yaml"), Paths: map[string]string{
		"paths.dags_dir": filepath.Join(root, "dags"),
	}})
	install.launch(t)
	store := filepath.Join(install.folder, runBinariesDir)
	unleased := otherBuild(t, store, "a")
	leased := otherBuild(t, store, "b")
	holdLease(t, filepath.Join(leased, runBinaryName()))

	install.startAll(t)

	folder := filepath.Join(store, fileSHA256(t, install.binary))
	binary := filepath.Join(folder, runBinaryName())
	require.Equal(t, filepath.Base(folder), fileSHA256(t, binary))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(binary)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
	owner, err := os.ReadFile(filepath.Join(folder, "install-owner")) //nolint:gosec // test-owned file
	require.NoError(t, err)
	require.Equal(t, "managed-copy", strings.TrimSpace(string(owner)))
	require.FileExists(t, filepath.Join(folder, markerName))
	require.NoDirExists(t, unleased)
	require.FileExists(t, filepath.Join(leased, runBinaryName()))

	result := harness.NewRunner(t).WithBinary(binary).RunWithEnv(install.env, "upgrade")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("Managed by Dagu Desktop. Update from Dagu Desktop.")
}

// TestRunUsesLaunchingProfile shows a run that a start-all in desktop mode
// launches executing the copy and using the folders of start-all, after the
// settings file moved the profile to other folders.
func TestRunUsesLaunchingProfile(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	out := filepath.Join(root, "executable.txt")
	writeFile(t, filepath.Join(dags, "probe.yaml"), fmt.Sprintf(
		"steps:\n  - id: probe\n    run: |\n      printf '%%s' \"$DAGU_EXECUTABLE\" > '%s'\n", filepath.ToSlash(out)))
	install.writeProfile(t, profile{ConfigFile: filepath.Join(root, "config.yaml"), Paths: map[string]string{
		"paths.dags_dir": dags,
		"paths.data_dir": filepath.Join(root, "data"),
	}})
	install.launch(t)
	api := install.startAll(t)
	moved := filepath.Join(root, "moved")
	install.writeProfile(t, profile{ConfigFile: filepath.Join(moved, "config.yaml"), Paths: map[string]string{
		"paths.dags_dir": dags,
		"paths.data_dir": filepath.Join(moved, "data"),
	}})

	var started struct {
		DagRunID string `json:"dagRunId"`
	}
	require.Equal(t, http.StatusOK, call(t, http.MethodPost, api+"/dags/probe/start", map[string]any{}, &started))
	require.Eventually(t, func() bool {
		var run struct {
			DagRunDetails struct {
				StatusLabel string `json:"statusLabel"`
			} `json:"dagRunDetails"`
		}
		code := call(t, http.MethodGet, api+"/dag-runs/probe/"+started.DagRunID, nil, &run)
		return code == http.StatusOK && run.DagRunDetails.StatusLabel == "succeeded"
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the run did not succeed in the folders of start-all")

	executable, err := os.ReadFile(out) //nolint:gosec // test-owned file
	require.NoError(t, err)
	folder := filepath.Join(install.folder, runBinariesDir, fileSHA256(t, install.binary))
	require.Equal(t, filepath.Join(folder, runBinaryName()), string(executable))
	require.NoDirExists(t, moved)
}

// startAll starts start-all on a free port of 127.0.0.1 and returns its API
// once it answers.
func (d *desktopInstall) startAll(t *testing.T) string {
	t.Helper()
	port := harness.FreePort(t)
	return awaitAPI(t, d.dagu.StartWithEnv(append(serverEnv(port), d.env...), "start-all"), port)
}

// serverEnv is the environment, besides the Desktop folder, of a start-all
// whose web server listens on port of 127.0.0.1.
func serverEnv(port int) []string {
	return []string{"DAGU_HOME=", "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port), "DAGU_COORDINATOR_ENABLED=false"}
}

// awaitAPI returns the API of process, a start-all whose web server listens
// on port, once it answers.
func awaitAPI(t *testing.T, process *harness.Process, port int) string {
	t.Helper()
	api := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		select {
		case <-process.Done():
			require.FailNowf(t, "start-all exited", "%s", process.FailureOutput())
		default:
		}
		if call(t, http.MethodGet, api+"/health", nil, nil) == http.StatusOK {
			return api
		}
		time.Sleep(100 * time.Millisecond)
	}
	require.FailNowf(t, "start-all did not answer", "%s", process.Output())
	return ""
}

// call sends body as JSON without a credential; see send.
func call(t *testing.T, method, url string, body, out any) int {
	t.Helper()
	return send(t, http.DefaultClient, method, url, "", body, out)
}

// send sends body as JSON with client and, unless token is empty, token as
// the bearer credential. It decodes a successful answer into out when out is
// not nil, and returns the status code, or zero when the request fails.
func send(t *testing.T, client *http.Client, method, url, token string, body, out any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		require.NoError(t, json.Unmarshal(data, out), "%s", data)
	}
	return resp.StatusCode
}

// otherBuild makes the copy in store of a build whose SHA-256 repeats digit
// and returns its folder.
func otherBuild(t *testing.T, store, digit string) string {
	t.Helper()
	folder := filepath.Join(store, strings.Repeat(digit, 2*sha256.Size))
	writeFile(t, filepath.Join(folder, "install-owner"), "managed-copy\n")
	writeFile(t, filepath.Join(folder, runBinaryName()), "other build")
	return folder
}

func runBinaryName() string {
	if runtime.GOOS == "windows" {
		return "dagu.exe"
	}
	return "dagu"
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path) //nolint:gosec // test-owned file
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	require.NoError(t, err)
	return hex.EncodeToString(hash.Sum(nil))
}
