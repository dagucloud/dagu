// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/signalctx"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSelfUpgrader returns an available upgrader from v1.0.0 to latest whose
// install runs install and whose restart closes the returned channel.
func testSelfUpgrader(t *testing.T, latest string, install func(func(downloaded, total int64)) error) (*selfUpgrader, <-chan struct{}) {
	t.Helper()
	restarted := make(chan struct{})
	u := &selfUpgrader{
		ctx:       t.Context(),
		available: true,
		current:   "1.0.0",
		timeout:   time.Minute,
		restart:   func() { close(restarted) },
		fetch: func(context.Context) (*upgrade.ReleaseInfo, error) {
			return &upgrade.ReleaseInfo{
				Release:       &upgrade.Release{TagName: latest},
				TargetVersion: semver.MustParse(latest),
			}, nil
		},
		install: func(_ context.Context, _ *upgrade.ReleaseInfo, onProgress func(downloaded, total int64)) error {
			return install(onProgress)
		},
		service: func() *upgrade.Service { return nil },
		status:  api.SelfUpgradeStatus{State: api.SelfUpgradeStateIdle},
	}
	return u, restarted
}

// waitForState waits until the upgrader reaches state.
func waitForState(t *testing.T, u *selfUpgrader, state api.SelfUpgradeState) api.SelfUpgradeStatus {
	t.Helper()
	require.Eventually(t, func() bool { return u.Status().State == state }, 5*time.Second, 10*time.Millisecond)
	return u.Status()
}

func TestSelfUpgraderInstallsThenRestarts(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	u, restarted := testSelfUpgrader(t, "v1.9.9", func(onProgress func(downloaded, total int64)) error {
		onProgress(50, 100)
		<-release
		onProgress(100, 100)
		return nil
	})

	require.NoError(t, u.Start())
	require.Eventually(t, func() bool {
		status := u.Status()
		return status.DownloadedBytes != nil && *status.DownloadedBytes == 50
	}, 5*time.Second, 10*time.Millisecond)
	status := u.Status()
	assert.Equal(t, api.SelfUpgradeStateDownloading, status.State)
	require.NotNil(t, status.TargetVersion)
	assert.Equal(t, "v1.9.9", *status.TargetVersion)
	assert.ErrorIs(t, u.Start(), apiv1.ErrSelfUpgradeRunning)

	close(release)
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the upgrader did not restart Dagu")
	}
	assert.Equal(t, api.SelfUpgradeStateRestarting, u.Status().State)
}

// A failed upgrade leaves the binary alone and can be retried.
func TestSelfUpgraderReportsFailure(t *testing.T) {
	t.Parallel()

	attempts := 0
	u, restarted := testSelfUpgrader(t, "v1.9.9", func(func(downloaded, total int64)) error {
		attempts++
		return errors.New("checksum mismatch")
	})

	require.NoError(t, u.Start())
	status := waitForState(t, u, api.SelfUpgradeStateFailed)
	require.NotNil(t, status.Error)
	assert.Contains(t, *status.Error, "checksum mismatch")

	require.NoError(t, u.Start(), "a failed upgrade can be retried")
	waitForState(t, u, api.SelfUpgradeStateFailed)
	assert.Equal(t, 2, attempts)
	select {
	case <-restarted:
		t.Fatal("a failed upgrade restarted Dagu")
	default:
	}
}

// A stalled download ends as a failure, so the upgrade can be retried.
func TestSelfUpgraderGivesUpOnAStall(t *testing.T) {
	t.Parallel()

	u, _ := testSelfUpgrader(t, "v1.9.9", nil)
	u.timeout = 50 * time.Millisecond
	u.install = func(ctx context.Context, _ *upgrade.ReleaseInfo, _ func(downloaded, total int64)) error {
		<-ctx.Done()
		return ctx.Err()
	}

	require.NoError(t, u.Start())
	status := waitForState(t, u, api.SelfUpgradeStateFailed)
	require.NotNil(t, status.Error)
	assert.Contains(t, *status.Error, context.DeadlineExceeded.Error())
	assert.Contains(t, *status.Error, "did not finish within", "the error names the deadline")
	assert.NoError(t, u.Start(), "a stalled upgrade can be retried")
}

func TestSelfUpgraderRefusesAnOlderRelease(t *testing.T) {
	t.Parallel()

	installed := false
	u, _ := testSelfUpgrader(t, "v1.0.0", func(func(downloaded, total int64)) error {
		installed = true
		return nil
	})

	require.NoError(t, u.Start())
	status := waitForState(t, u, api.SelfUpgradeStateFailed)
	require.NotNil(t, status.Error)
	assert.Contains(t, *status.Error, "already the latest release")
	assert.False(t, installed)
}

// A new major version can convert the data, so only a person on the host, who
// can back it up, installs one.
func TestSelfUpgraderRefusesAMajorVersion(t *testing.T) {
	t.Parallel()

	installed := false
	u, _ := testSelfUpgrader(t, "v2.0.0", func(func(downloaded, total int64)) error {
		installed = true
		return nil
	})

	require.NoError(t, u.Start())
	status := waitForState(t, u, api.SelfUpgradeStateFailed)
	require.NotNil(t, status.Error)
	assert.Contains(t, *status.Error, "v2.0.0 is a new major version")
	assert.False(t, installed)

	// Once an update check found it, the status says so before a start.
	u, _ = testSelfUpgrader(t, "v2.0.0", nil)
	u.cache = &cacheStoreStub{cache: &upgrade.UpgradeCheckCache{LastCheck: time.Now(), CurrentVersion: "1.0.0", LatestVersion: "v2.0.0"}}
	status = u.Status()
	assert.False(t, status.Available)
	require.NotNil(t, status.UnavailableReason)
	assert.Contains(t, *status.UnavailableReason, "v2.0.0 is a new major version")
	assert.ErrorIs(t, u.Start(), apiv1.ErrSelfUpgradeUnavailable)
}

// A download that starts over after reaching its size reports downloading
// again, not installing.
func TestSelfUpgraderDownloadStartsOver(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	u, _ := testSelfUpgrader(t, "v1.9.9", func(onProgress func(downloaded, total int64)) error {
		onProgress(100, 100)
		onProgress(10, 100)
		<-release
		return nil
	})
	t.Cleanup(func() { close(release) })

	require.NoError(t, u.Start())
	require.Eventually(t, func() bool {
		status := u.Status()
		return status.DownloadedBytes != nil && *status.DownloadedBytes == 10
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, api.SelfUpgradeStateDownloading, u.Status().State)
}

// An install that cannot upgrade itself says why, both in its status and in
// the refusal to start.
func TestSelfUpgraderUnavailable(t *testing.T) {
	t.Parallel()

	u, _ := testSelfUpgrader(t, "v1.9.9", func(func(downloaded, total int64)) error { return nil })
	u.available = false
	u.unavailableReason = "Installed with apt. Update with apt."

	err := u.Start()
	assert.ErrorIs(t, err, apiv1.ErrSelfUpgradeUnavailable)
	assert.ErrorContains(t, err, "Update with apt.")
	status := u.Status()
	assert.Equal(t, api.SelfUpgradeStateIdle, status.State)
	require.NotNil(t, status.UnavailableReason)
	assert.Equal(t, "Installed with apt. Update with apt.", *status.UnavailableReason)
}

// The status names the running version, the latest release that the last
// update check found, and whether the restart ends runs in progress.
func TestSelfUpgraderStatus(t *testing.T) {
	t.Parallel()

	u, _ := testSelfUpgrader(t, "v1.9.9", nil)
	u.cache = &cacheStoreStub{cache: &upgrade.UpgradeCheckCache{LastCheck: time.Now(), CurrentVersion: "1.0.0", LatestVersion: "v1.9.9"}}
	u.service = func() *upgrade.Service { return &upgrade.Service{RestartsOnExit: true, StopsRuns: true} }

	status := u.Status()
	assert.Equal(t, "1.0.0", status.CurrentVersion)
	require.NotNil(t, status.LatestVersion)
	assert.Equal(t, "v1.9.9", *status.LatestVersion)
	require.NotNil(t, status.RestartStopsRuns)
	assert.True(t, *status.RestartStopsRuns)
	assert.Nil(t, status.UnavailableReason)
}

// cacheStoreStub holds the result of an update check.
type cacheStoreStub struct {
	cache *upgrade.UpgradeCheckCache
}

func (s *cacheStoreStub) Load() (*upgrade.UpgradeCheckCache, error) { return s.cache, nil }

func (s *cacheStoreStub) Save(cache *upgrade.UpgradeCheckCache) error {
	s.cache = cache
	return nil
}

// Serving ends with a restart request, so the service starts the new binary.
func TestServeEndsOnRestartRequest(t *testing.T) {
	t.Parallel()

	requested := make(chan struct{})
	close(requested)
	srv := &Server{config: &config.Config{}, namespaceSyncs: idleNamespaceSyncs(t), restartRequested: requested}
	err := srv.setupGracefulShutdown(signalctx.WithOSSignalsDisabled(t.Context()), make(chan error))
	assert.ErrorIs(t, err, ErrRestartRequested)
}
