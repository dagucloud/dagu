// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin && !windows

package fileutil

import (
	"errors"
	"os"
)

func renameDirNoReplace(source, target string) error {
	return &os.LinkError{Op: "rename", Old: source, New: target, Err: errors.ErrUnsupported}
}
