// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !unix

package runtime

import (
	"fmt"
	"os"

	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

func openHarnessPromptFile(root, path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	return untrusted.OpenWorkFile(root, path, os.O_RDONLY, 0)
}
