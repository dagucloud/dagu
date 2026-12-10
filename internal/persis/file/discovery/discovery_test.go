// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package discovery_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHost    = "test-host"
	testProfile = "profile-a"
)

// Running lists the records of a profile whose process runs. A record whose
// process ID now belongs to a process that started at another time is of a
// process that no longer runs.
func TestRunning(t *testing.T) {
	t.Parallel()
	folder := discovery.Private(t.TempDir())
	live := liveRecord(t, "live", testProfile)
	other := liveRecord(t, "other-profile", "profile-b")
	reused := liveRecord(t, "reused", testProfile)
	reused.StartedAt = reused.StartedAt.Add(-time.Hour)
	exited := liveRecord(t, "exited", testProfile)
	exited.PID = 0
	for _, r := range []discovery.Record{live, other, reused, exited} {
		require.NoError(t, folder.Write(r))
	}

	running, err := folder.Running(testProfile)

	require.NoError(t, err)
	assert.Equal(t, []discovery.Record{live}, running)
}

// A folder that no server wrote holds no record.
func TestRunningMissingFolder(t *testing.T) {
	t.Parallel()
	running, err := discovery.Shared(t.TempDir()).Running(testProfile)

	require.NoError(t, err)
	assert.Empty(t, running)
}

// RemoveStale removes the records of the host whose process no longer runs,
// and the shared records of other hosts whose process started over a day
// ago, as hosts that never return would otherwise leave them for good. It
// keeps those of live processes and recent ones of other hosts.
func TestRemoveStale(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	folder := discovery.Shared(dataDir)
	live := liveRecord(t, "live", testProfile)
	stale := liveRecord(t, "stale", testProfile)
	stale.PID = 0
	otherHost := liveRecord(t, "other-host", testProfile)
	otherHost.Host = "other-host"
	otherHost.PID = 0
	oldOtherHost := otherHost
	oldOtherHost.InstanceID = "old-other-host"
	oldOtherHost.StartedAt = time.Now().Add(-25 * time.Hour)
	for _, r := range []discovery.Record{live, stale, otherHost, oldOtherHost} {
		require.NoError(t, folder.Write(r))
	}

	require.NoError(t, folder.RemoveStale(testHost))

	dir := filepath.Join(dataDir, "web-servers")
	assert.FileExists(t, filepath.Join(dir, "live.json"))
	assert.NoFileExists(t, filepath.Join(dir, "stale.json"))
	assert.FileExists(t, filepath.Join(dir, "other-host.json"))
	assert.NoFileExists(t, filepath.Join(dir, "old-other-host.json"))
}

// A record is the JSON of Spec 110, only its writer may read it, and the
// private folder that holds it is private too. Removing it twice is no
// error.
func TestWriteAndRemove(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	folder := discovery.Private(runtimeDir)
	r := liveRecord(t, "4b3f6f8e", testProfile)
	r.Coordinator = "127.0.0.1:50055"

	require.NoError(t, folder.Write(r))

	path := filepath.Join(runtimeDir, "web-servers", "4b3f6f8e.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"instanceId": "4b3f6f8e",
		"profileId": "profile-a",
		"version": "3.1.0",
		"host": "test-host",
		"pid": `+strconv.Itoa(os.Getpid())+`,
		"startedAt": "`+r.StartedAt.Format(time.RFC3339Nano)+`",
		"url": "http://127.0.0.1:8080",
		"basePath": "",
		"apiPath": "/api/v1",
		"localSocket": false,
		"coordinator": "127.0.0.1:50055"
	}`, string(data))
	if runtime.GOOS != "windows" {
		for want, p := range map[os.FileMode]string{0o700: filepath.Dir(path), 0o600: path} {
			info, err := os.Stat(p)
			require.NoError(t, err)
			assert.Equal(t, want, info.Mode().Perm(), p)
		}
	}

	require.NoError(t, folder.Remove(r.InstanceID))
	assert.NoFileExists(t, path)
	require.NoError(t, folder.Remove(r.InstanceID))
}

// The shared folder takes the permissions of the data folder, whatever the
// umask, and keeps its setgid bit, so its records stay in the data folder's
// group. The records take the same permissions without execute, so the
// accounts that share the data folder share them too.
func TestSharedRecordModes(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows folder passes its access list on to what it holds")
	}
	dataDir := t.TempDir()
	require.NoError(t, os.Chmod(dataDir, 0o770|os.ModeSetgid))
	r := liveRecord(t, "shared", testProfile)

	require.NoError(t, discovery.Shared(dataDir).Write(r))

	dir := filepath.Join(dataDir, "web-servers")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, 0o770|os.ModeSetgid, info.Mode()&(os.ModePerm|os.ModeSetgid))
	info, err = os.Stat(filepath.Join(dir, "shared.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o660), info.Mode().Perm())
}

// liveRecord returns a record of the test process with the instance ID id.
func liveRecord(t *testing.T, id, profileID string) discovery.Record {
	t.Helper()
	startedAt, ok := procutil.StartTime(os.Getpid())
	require.True(t, ok)
	url := "http://127.0.0.1:8080"
	return discovery.Record{
		InstanceID: id,
		ProfileID:  profileID,
		Version:    "3.1.0",
		Host:       testHost,
		PID:        os.Getpid(),
		StartedAt:  time.UnixMilli(startedAt).UTC(),
		URL:        &url,
		APIPath:    "/api/v1",
	}
}
