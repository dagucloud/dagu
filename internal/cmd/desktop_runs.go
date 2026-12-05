// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/launcher"
)

// launchRunsInDesktopMode readies a process in desktop mode to launch runs
// that execute its build's copy in the Desktop folder and use its profile,
// as Spec 110 states. An executable set in the configuration is left as it
// is. It reports false, changing nothing, outside desktop mode. It comes
// before the services that launch runs are built, which read the
// executable.
func launchRunsInDesktopMode(ctx *Context) (bool, error) {
	if !desktop.IsDesktopBinary() {
		return false, nil
	}
	cfg := ctx.Config
	self, err := os.Executable()
	if err != nil {
		return true, fmt.Errorf("find the running binary: %w", err)
	}
	if cfg.Paths.Executable == self {
		// Without the copy, runs still use the profile; they run the
		// installed binary, which an update may replace.
		copied, err := useDesktopRunBinary(self)
		if err != nil {
			logger.Warn(ctx, "Runs launch from the installed binary", tag.Error(err))
		} else {
			setRunExecutable(cfg, copied)
		}
	}
	profile, err := config.RunProfileEnv(cfg)
	if err != nil {
		return true, err
	}
	launcher.PassRunProfile(profile)
	return true, nil
}

// useDesktopRunBinary returns the copy of self in the Desktop folder that
// runs execute, as launcher.UseRunBinary describes.
func useDesktopRunBinary(self string) (string, error) {
	folder, err := desktop.Folder()
	if err != nil {
		return "", err
	}
	return launcher.UseRunBinary(self, filepath.Join(folder, runBinariesDir))
}
