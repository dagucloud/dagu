// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// dagu upgrade leaves an install with an install-owner marker to its owner:
// it names the owner's way to update and changes nothing, neither the binary
// nor the profile, which it does not open.
func TestUpgradeRefusesOwnedInstall(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binary := harness.CopyBinary(t, dir)
	before, err := os.Stat(binary)
	require.NoError(t, err)
	home := filepath.Join(t.TempDir(), "dagu")

	owners := []struct{ marker, message string }{
		{"desktop", "Installed with Dagu Desktop. Update from Dagu Desktop."},
		{"apt", "Installed with apt. Update with apt."},
		{"dnf", "Installed with dnf. Update with dnf."},
		{"managed-copy", "Managed by Dagu Desktop. Update from Dagu Desktop."},
	}
	for _, owner := range owners {
		t.Run(owner.marker, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "install-owner"), []byte(owner.marker+"\n"), 0o600))

			result := harness.NewRunner(t).WithBinary(binary).RunWithEnv([]string{"DAGU_HOME=" + home}, "upgrade")
			result.ExpectExitCode(1)
			result.ExpectStderrContains(owner.message)
		})
	}

	require.NoDirExists(t, home)
	after, err := os.Stat(binary)
	require.NoError(t, err)
	require.Equal(t, before.Size(), after.Size())
	require.True(t, before.ModTime().Equal(after.ModTime()), "the binary changed")
}

// The dagu in Contents/MacOS of a macOS app bundle has its marker in
// Contents/Resources, since Contents/MacOS holds only code.
func TestUpgradeRefusesAppBundleInstall(t *testing.T) {
	t.Parallel()
	contents := filepath.Join(t.TempDir(), "Dagu Desktop.app", "Contents")
	executables := filepath.Join(contents, "MacOS")
	resources := filepath.Join(contents, "Resources")
	require.NoError(t, os.MkdirAll(executables, 0o700))
	require.NoError(t, os.MkdirAll(resources, 0o700))
	binary := harness.CopyBinary(t, executables)
	require.NoError(t, os.WriteFile(filepath.Join(resources, "install-owner"), []byte("desktop\n"), 0o600))

	result := harness.NewRunner(t).WithBinary(binary).RunWithEnv([]string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}, "upgrade")
	result.ExpectExitCode(1)
	result.ExpectStderrContains("Installed with Dagu Desktop. Update from Dagu Desktop.")
}
