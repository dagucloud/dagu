// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package harness

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// Not parallel: umask is process-wide.
func TestPublishSkillPreservesExecutableBits(t *testing.T) {
	source, workDir := t.TempDir(), t.TempDir()
	script := filepath.Join(source, "script.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"), 0o600))
	require.NoError(t, os.Chmod(script, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	old := syscall.Umask(0o027)
	defer syscall.Umask(old)

	require.NoError(t, publishSkill(t.Context(), workDir, source, ".agents", "implement"))
	dest := filepath.Join(workDir, ".agents", "skills", "implement", "script.sh")
	info, err := os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o111), info.Mode().Perm()&0o111)
	require.NoError(t, publishSkill(t.Context(), workDir, source, ".agents", "implement"))
	require.NoError(t, os.Chmod(dest, 0o644))
	require.ErrorContains(t, publishSkill(t.Context(), workDir, source, ".agents", "implement"), "refusing to overwrite")
}
