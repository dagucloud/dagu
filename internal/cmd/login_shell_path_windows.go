// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmd

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// applyLoginShellPath keeps the PATH of the process: Spec 109 does not apply
// on Windows.
func applyLoginShellPath(context.Context, *config.Config) {}
