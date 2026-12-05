// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package runtime

import (
	"os"

	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"golang.org/x/sys/unix"
)

func openHarnessPromptFile(root, path string) (*os.File, error) {
	return untrusted.OpenWorkFile(root, path, os.O_RDONLY|unix.O_NONBLOCK, 0)
}
