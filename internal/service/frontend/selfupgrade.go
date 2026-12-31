// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
)

// ErrRestartRequested ends serving once the binary is upgraded from the web
// UI, so the service that runs Dagu restarts it with the new binary.
var ErrRestartRequested = errors.New("exiting so the service restarts Dagu with the upgraded binary")

// selfUpgradeTimeout bounds an upgrade, so one whose download stalls fails
// and can be retried.
const selfUpgradeTimeout = 30 * time.Minute

// selfUpgrader upgrades the running binary to the latest release from the web
// UI or MCP, then has restart end the server, so the service the installer
// set up starts the new binary. The service decides whether runs in progress
// outlive that restart.
type selfUpgrader struct {
	ctx       context.Context
	available bool
	current   string             // Version of the running Dagu
	cache     upgrade.CacheStore // Last update check; nil when checks are off
	timeout   time.Duration      // Longest an upgrade may take before it fails
	restart   func()
	fetch     func(context.Context) (*upgrade.ReleaseInfo, error)
	install   func(context.Context, *upgrade.ReleaseInfo, func(downloaded, total int64)) error
	// service finds the service that runs Dagu, as it is set up now.
	service func() *upgrade.Service

	// unavailableReason says why the install cannot upgrade itself and how
	// to update it instead.
	unavailableReason string

	mu     sync.Mutex
	status api.SelfUpgradeStatus
}

func newSelfUpgrader(ctx context.Context, cfg *config.Config, store upgrade.CacheStore, restart func()) *selfUpgrader {
	available, unavailableReason := canUpgradeFromWeb(ctx, cfg)
	return &selfUpgrader{
		ctx:       ctx,
		available: available,
		current:   config.Version,
		cache:     store,
		timeout:   selfUpgradeTimeout,
		restart:   restart,
		fetch: func(ctx context.Context) (*upgrade.ReleaseInfo, error) {
			return upgrade.FetchReleaseInfo(ctx, upgrade.Options{})
		},
		install: func(ctx context.Context, info *upgrade.ReleaseInfo, onProgress func(downloaded, total int64)) error {
			_, err := upgrade.UpgradeWithReleaseInfo(ctx, upgrade.Options{OnProgress: onProgress}, info, store)
			return err
		},
		service:           upgrade.DetectService,
		unavailableReason: unavailableReason,
		status:            api.SelfUpgradeStatus{State: api.SelfUpgradeStateIdle},
	}
}

// canUpgradeFromWeb reports whether this Dagu can replace its own binary
// and has a service that restarts it afterwards. When it cannot, it also
// returns why and how to update it instead. allow_web_upgrade is checked
// after the install and its service, so turning it on is suggested only
// where a service restarts Dagu.
func canUpgradeFromWeb(ctx context.Context, cfg *config.Config) (bool, string) {
	if ok, updateInstead := upgrade.CanSelfUpgrade(); !ok {
		return false, updateInstead
	}
	if _, err := upgrade.ParseVersion(config.Version); err != nil {
		return false, fmt.Sprintf("Dagu %s is not a release build, so it cannot upgrade itself.", config.Version)
	}
	// Only a service that restarts this process starts the new binary after
	// the exit.
	service := upgrade.DetectService()
	if service == nil || !service.RestartsOnExit || !upgrade.RunsUnderService() {
		return false, "Dagu does not run under the installer's service, which restarts it after an upgrade. " +
			"Run 'dagu upgrade' on the host, then restart Dagu."
	}
	if !cfg.Server.AllowWebUpgrade {
		return false, "Upgrading from the web UI and MCP is off. " +
			"Set allow_web_upgrade: true (DAGU_ALLOW_WEB_UPGRADE=true) and restart Dagu."
	}
	execPath, err := upgrade.GetExecutablePath()
	if err == nil {
		err = upgrade.CheckWritePermission(execPath)
	}
	if err != nil {
		logger.Info(ctx, "Self-upgrade is unavailable", tag.Error(err))
		return false, fmt.Sprintf("Dagu cannot replace its binary: %v. Run 'dagu upgrade' on the host, then restart Dagu.", err)
	}
	return true, ""
}

// Status implements apiv1.SelfUpgrader.
func (u *selfUpgrader) Status() api.SelfUpgradeStatus {
	u.mu.Lock()
	status := u.status
	u.mu.Unlock()
	available, reason := u.availability()
	status.Available = available
	status.CurrentVersion = u.current
	if !available {
		status.UnavailableReason = &reason
	} else if service := u.service(); service != nil {
		// Read on each call, so a service changed to keep runs shows at once.
		status.RestartStopsRuns = &service.StopsRuns
	}
	if info := u.lastCheck(); info != nil {
		status.LatestVersion = &info.LatestVersion
	}
	return status
}

// availability reports whether an upgrade can start. When it cannot, it also
// returns why and how to update instead.
func (u *selfUpgrader) availability() (bool, string) {
	if !u.available {
		return false, u.unavailableReason
	}
	if info := u.lastCheck(); info != nil && info.MajorUpgrade() {
		return false, majorUpgradeRefusal(info.LatestVersion)
	}
	return true, ""
}

// lastCheck returns the result of the last update check, or nil when none is
// known.
func (u *selfUpgrader) lastCheck() *upgrade.UpgradeCheckCache {
	if u.cache == nil {
		return nil
	}
	return upgrade.GetCachedUpdateInfo(u.cache, u.current)
}

// majorUpgradeRefusal says why version, a new major version, is installed on
// the host alone: it can convert the data of Dagu, which calls for a backup.
func majorUpgradeRefusal(version string) string {
	return fmt.Sprintf("%s is a new major version, which needs a backup of the data first. "+
		"Read its release notes, then run 'dagu upgrade' on the host.", version)
}

// Start implements apiv1.SelfUpgrader.
func (u *selfUpgrader) Start() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if available, reason := u.availability(); !available {
		return fmt.Errorf("%w: %s", apiv1.ErrSelfUpgradeUnavailable, reason)
	}
	switch u.status.State {
	case api.SelfUpgradeStateDownloading, api.SelfUpgradeStateInstalling, api.SelfUpgradeStateRestarting:
		return apiv1.ErrSelfUpgradeRunning
	case api.SelfUpgradeStateIdle, api.SelfUpgradeStateFailed:
	}
	u.status = api.SelfUpgradeStatus{State: api.SelfUpgradeStateDownloading}
	go u.run()
	return nil
}

func (u *selfUpgrader) run() {
	ctx, cancel := context.WithTimeout(u.ctx, u.timeout)
	defer cancel()

	info, err := u.fetch(ctx)
	if err == nil {
		err = newerRelease(u.current, info)
	}
	if err != nil {
		u.fail(ctx, err)
		return
	}
	u.update(func(status *api.SelfUpgradeStatus) {
		status.TargetVersion = &info.Release.TagName
	})
	logger.Info(u.ctx, "Upgrading Dagu",
		tag.Version(u.current),
		slog.String("target-version", info.Release.TagName),
	)
	err = u.install(ctx, info, func(downloaded, total int64) {
		u.update(func(status *api.SelfUpgradeStatus) {
			status.DownloadedBytes, status.TotalBytes = &downloaded, &total
			// A retried download starts over from zero.
			status.State = api.SelfUpgradeStateDownloading
			if total > 0 && downloaded >= total {
				status.State = api.SelfUpgradeStateInstalling
			}
		})
	})
	if err != nil {
		u.fail(ctx, err)
		return
	}
	u.update(func(status *api.SelfUpgradeStatus) {
		status.State = api.SelfUpgradeStateRestarting
	})
	u.restart()
}

// newerRelease checks that info names a release newer than version, of the
// same major version.
func newerRelease(version string, info *upgrade.ReleaseInfo) error {
	current, err := upgrade.ParseVersion(version)
	if err != nil {
		return err
	}
	if !upgrade.IsNewer(current, info.TargetVersion) {
		return fmt.Errorf("version %s is already the latest release", version)
	}
	if info.TargetVersion.Major() > current.Major() {
		return errors.New(majorUpgradeRefusal(info.Release.TagName))
	}
	return nil
}

func (u *selfUpgrader) update(change func(*api.SelfUpgradeStatus)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	change(&u.status)
}

// fail records err for an upgrade run under ctx.
func (u *selfUpgrader) fail(ctx context.Context, err error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("the upgrade did not finish within %s: %w", u.timeout, err)
	}
	logger.Error(u.ctx, "Upgrading Dagu failed", tag.Error(err))
	message := err.Error()
	u.update(func(status *api.SelfUpgradeStatus) {
		status.State = api.SelfUpgradeStateFailed
		status.Error = &message
	})
}
