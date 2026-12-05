// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/stretchr/testify/require"
)

const (
	recordedKey = "recorded-store-key"
	otherKey    = "other-store-key"
	keyVariable = "DAGU_ENCRYPTION_KEY"
)

// TestStoreKeyRefused shows a desktop binary refusing a missing store key,
// or one whose fingerprint differs from the one recorded for its data
// folder, without generating a key or printing one.
func TestStoreKeyRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		env     []string
		keyFile string
		message func(data string) string
	}{
		{name: "Missing", env: []string{keyVariable + "="}, message: keyMissingLine},
		{name: "OtherInEnvironment", env: []string{keyVariable + "=" + otherKey}, message: keyDiffersLine},
		{name: "OtherInKeyFile", env: []string{keyVariable + "="}, keyFile: otherKey, message: keyDiffersLine},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			install, data := newKeyedInstall(t, crypto.Fingerprint(recordedKey))
			if tt.keyFile != "" {
				writeFile(t, keyFile(data), tt.keyFile)
			}

			result := install.run(t, tt.env, "config")

			result.ExpectExitCode(1)
			result.ExpectStderrContains(tt.message(data))
			requireNoKey(t, result, recordedKey, otherKey, crypto.Fingerprint(otherKey))
			if tt.keyFile == "" {
				require.NoFileExists(t, keyFile(data))
			}
		})
	}
}

// TestStoreKeyRecorded shows a desktop binary running with the key whose
// fingerprint Dagu Desktop recorded, from the environment or the key file.
func TestStoreKeyRecorded(t *testing.T) {
	t.Parallel()
	install, data := newKeyedInstall(t, crypto.Fingerprint(recordedKey))

	install.run(t, []string{keyVariable + "=" + recordedKey}, "config").ExpectExitCode(0)
	require.NoFileExists(t, keyFile(data))

	writeFile(t, keyFile(data), recordedKey)
	result := install.run(t, []string{keyVariable + "="}, "config")
	result.ExpectExitCode(0)
	requireNoKey(t, result, recordedKey)
}

// TestStoreKeyWithoutFingerprint shows a desktop binary without a
// fingerprint for its data folder generating a missing key only while no
// store holds a value encrypted with one.
func TestStoreKeyWithoutFingerprint(t *testing.T) {
	t.Parallel()
	install, data := newKeyedInstall(t, "")

	add := install.run(t, []string{keyVariable + "=" + otherKey},
		"context", "add", "remote", "--server", "http://127.0.0.1:8080", "--api-key", "dagu_conformance")
	add.ExpectExitCode(0)
	result := install.run(t, []string{keyVariable + "="}, "config")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(keyMissingLine(data))
	require.NoFileExists(t, keyFile(data))

	install, data = newKeyedInstall(t, "")
	install.run(t, []string{keyVariable + "="}, "config").ExpectExitCode(0)
	require.FileExists(t, keyFile(data))
}

// TestStoreKeyWithoutMarker shows that a binary without the marker ignores
// the recorded fingerprints and generates a missing key as before.
func TestStoreKeyWithoutMarker(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	home := t.TempDir()
	data := filepath.Join(home, "data")
	install.writeProfileWithKeys(t, profile{ConfigFile: filepath.Join(home, "config.yaml")},
		map[string]string{data: crypto.Fingerprint(recordedKey)})

	result := install.run(t, []string{"DAGU_HOME=" + home, keyVariable + "="}, "config")

	result.ExpectExitCode(0)
	requireLine(t, result.Stdout(), "Data directory:", data)
	require.FileExists(t, keyFile(data))
}

// newKeyedInstall returns a desktop install whose profile has a data folder
// of its own, and that data folder. The settings record fingerprint for the
// data folder, unless it is empty.
func newKeyedInstall(t *testing.T, fingerprint string) (*desktopInstall, string) {
	t.Helper()
	install := newDesktopInstall(t)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	var storeKeys map[string]string
	if fingerprint != "" {
		storeKeys = map[string]string{data: fingerprint}
	}
	install.writeProfileWithKeys(t, profile{
		ConfigFile: filepath.Join(root, "config.yaml"),
		Paths:      map[string]string{"paths.data_dir": data},
	}, storeKeys)
	return install, data
}

func keyFile(data string) string {
	return filepath.Join(data, "auth", "encryption_key")
}

func keyMissingLine(data string) string {
	return "Store key missing for " + data + ": set the key that encrypted it in DAGU_ENCRYPTION_KEY or " + keyFile(data)
}

func keyDiffersLine(data string) string {
	return "Store key for " + data + " differs from the one Dagu Desktop recorded"
}

// requireNoKey fails when the output of result holds a key or a value
// derived from one.
func requireNoKey(t *testing.T, result *harness.Result, values ...string) {
	t.Helper()
	for _, value := range values {
		require.NotContains(t, result.Stdout(), value)
		require.NotContains(t, result.Stderr(), value)
	}
}
