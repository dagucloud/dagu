// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package runtime

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openHarnessPromptFile(root, path string) (*os.File, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	// Root follows symlinks only while they stay inside root; O_NONBLOCK
	// prevents FIFO opens from hanging before the caller checks the file.
	return dir.OpenFile(rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
}
