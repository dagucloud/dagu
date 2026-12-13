// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freeUID returns a user ID that is no ID of the test process. The loader
// refuses the IDs of the process for a restricted user, so a fixed ID would
// fail on a host whose user has it.
func freeUID(t *testing.T) uint32 {
	t.Helper()
	process, err := currentProcessIDs()
	require.NoError(t, err)
	id := uint32(10001)
	for slices.Contains(process.uids, id) || slices.Contains(process.gids, id) {
		id++
	}
	return id
}

// Without the block, there is no mode, and an untrusted step fails.
func TestSandboxDefault(t *testing.T) {
	cfg := loadFromYAML(t, "debug: false\n")
	assert.Equal(t, SandboxConfig{}, cfg.Sandbox)
	assert.Empty(t, sandboxWarnings(cfg))
}

// sandboxWarnings returns the warnings that name the key sandbox.mode.
func sandboxWarnings(cfg *Config) []string {
	var found []string
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "sandbox.mode") {
			found = append(found, w)
		}
	}
	return found
}

// The mode off runs an untrusted step as the Dagu user, and the start logs a
// warning that names the key. The mode user alone is complete.
func TestSandboxMode(t *testing.T) {
	cfg := loadFromYAML(t, "sandbox:\n  mode: off\n")
	assert.Equal(t, SandboxConfig{Mode: SandboxModeOff}, cfg.Sandbox)
	assert.Len(t, sandboxWarnings(cfg), 1)

	uid := freeUID(t)
	cfg = loadFromYAML(t, fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", uid))
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: uid, uidSet: true}, cfg.Sandbox)
	assert.True(t, cfg.Sandbox.UIDSet())
	assert.Empty(t, sandboxWarnings(cfg))
}

// Without sandbox.uid, the range of restricted users starts at 61000.
func TestSandboxDefaultUID(t *testing.T) {
	t.Parallel()

	parsed, err := parseSandboxConfig(map[string]any{"mode": "user"})
	require.NoError(t, err)
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: 61000}, parsed)
	assert.False(t, parsed.UIDSet())

	ids, err := workerRange(parsed.UID, 100, processIDs{})
	require.NoError(t, err)
	assert.Equal(t, "61000-61099 (sandbox.uid 61000, worker.max_active_runs 100)", ids.String())
}

// The blocks sandbox and agent_tools are file only. A variable that names a
// whole block stops Dagu at start. The error names the variable and the key,
// and never repeats the value.
func TestFileOnlyBlockVariablesStopStart(t *testing.T) {
	for _, tc := range []struct{ variable, block string }{
		{"DAGU_SANDBOX", "sandbox"},
		{"DAGU_AGENT_TOOLS", "agent_tools"},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			t.Setenv(tc.variable, "super-secret-value")
			err := testLoadWithError(t)
			require.Error(t, err)
			assert.Equal(t, "config: the environment variable "+tc.variable+" is not read: set the block "+tc.block+" in the configuration file", err.Error())
			assert.NotContains(t, err.Error(), "super-secret-value")
		})
	}
}

// No environment variable sets a key of the block.
func TestSandboxHasNoEnvironmentVariable(t *testing.T) {
	t.Setenv("DAGU_SANDBOX_MODE", "user")
	t.Setenv("DAGU_SANDBOX_UID", "10001")
	cfg := loadFromYAML(t, "debug: false\n")
	assert.Equal(t, SandboxConfig{}, cfg.Sandbox)
}

// A wrong value stops Dagu at start. The error names the key, the expected
// range and the value, and no value is changed to make it fit.
func TestSandboxErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		// The group ID of a restricted user is its user ID: the error for
		// sandbox.gid says so.
		{"gid", "sandbox:\n  mode: user\n  gid: 10001\n", []string{`config: key "sandbox.gid" is gone: the group ID of each restricted user is its user ID; remove the key`}},
		{"uid without mode", "sandbox:\n  uid: 10001\n", []string{`"sandbox.mode" is required with "sandbox.uid"`}},
		{"off with uid", "sandbox:\n  mode: off\n  uid: 10001\n", []string{`"sandbox.mode" is "off" with "sandbox.uid": the mode off has no restricted user`}},
		{"zero", "sandbox:\n  mode: user\n  uid: 0\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "got 0"}},
		{"negative", "sandbox:\n  mode: user\n  uid: -1\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "got -1"}},
		{"too large", "sandbox:\n  mode: user\n  uid: 4294967295\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "4294967295"}},
		{"string", "sandbox:\n  mode: user\n  uid: \"10001\"\n", []string{`"sandbox.uid"`, `got "10001"`}},
		{"fraction", "sandbox:\n  mode: user\n  uid: 10001.5\n", []string{`"sandbox.uid"`, "10001.5"}},
		{"integral float", "sandbox:\n  mode: user\n  uid: 10001.0\n", []string{`"sandbox.uid"`, "float64"}},
		{"bool", "sandbox:\n  mode: user\n  uid: true\n", []string{`"sandbox.uid"`, "got true"}},
		{"unknown key", "sandbox:\n  mode: user\n  uid: 10001\n  groups: [1]\n", []string{`"sandbox.groups"`, "valid keys are mode, uid"}},
		{"mode unknown value", "sandbox:\n  mode: maybe\n", []string{`"sandbox.mode"`, `expected "user" or "off"`, `got "maybe"`}},
		{"mode boolean", "sandbox:\n  mode: false\n", []string{`"sandbox.mode"`, `expected "user" or "off"`, "got false"}},
		{"mode quoted case", "sandbox:\n  mode: \"Off\"\n", []string{`"sandbox.mode"`, `got "Off"`}},
		{"block is not an object", "sandbox: 10001\n", []string{`"sandbox"`, "expected an object with the keys mode and uid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadWithErrorFromYAML(t, tc.yaml)
			require.Error(t, err)
			for _, part := range tc.want {
				assert.Contains(t, err.Error(), part)
			}
		})
	}

	t.Run("duplicate key", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(file, []byte("sandbox:\n  mode: user\n  uid: 10001\n  uid: 10002\n"), 0o600))
		_, err := NewConfigLoader(viper.New(), WithAppHomeDir(t.TempDir()), WithConfigFile(file)).Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "uid")
	})
}

// A process checks its one-ID range: the first ID is no ID of the process,
// its supplementary groups included. The IDs compare as 32 bits.
func TestSandboxFirstID(t *testing.T) {
	t.Parallel()

	err := checkSandboxRange(1000, 1, false, processIDs{uids: []uint32{1000}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1000 (sandbox.uid 1000) holds 1000, a user ID of the process: each restricted user needs its own ID")

	err = checkSandboxRange(1000, 1, false, processIDs{uids: []uint32{0}, gids: []uint32{0, 27, 1000}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1000 (sandbox.uid 1000) holds 1000, a group ID of the process: each restricted user needs its own ID")

	// A group ID above 2147483647, which os gives as a negative int where
	// int has 32 bits.
	high := idBits(-2147483648)
	assert.Equal(t, uint32(2147483648), high)
	require.ErrorContains(t, checkSandboxRange(2147483648, 1, false, processIDs{gids: []uint32{high}}), "holds 2147483648, a group ID of the process")

	require.NoError(t, checkSandboxRange(sandboxIDMax, 1, false, processIDs{}), "the maximum ID is a valid first ID")
}

// The load checks only the shape of the block: a range that holds an ID of
// the process loads, and LocalRange, which a process checks before it runs
// steps, refuses it and names the range and sandbox.uid.
func TestSandboxLoadLeavesRangeCheck(t *testing.T) {
	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil, "sandbox:\n  mode: user\n  uid: %d\n", own), 0o600))

	cfg := testLoad(t, WithConfigFile(file))
	assert.Equal(t, uint32(own), cfg.Sandbox.UID) //nolint:gosec // a positive user ID

	_, err := cfg.Sandbox.LocalRange()
	require.EqualError(t, err, fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d) holds %d, a user ID of the process: each restricted user needs its own ID", own, own, own, own))
}

// The block names the configuration file it is read from, as the loader
// opened it: an environment reference in the path stays as written. With
// only the legacy admin.yaml, it is that file; with no file, the default
// config.yaml.
func TestSandboxFile(t *testing.T) {
	t.Setenv("SANDBOX_TEST_DIR", "expanded")
	dir := filepath.Join(t.TempDir(), "$SANDBOX_TEST_DIR")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	file := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(file, []byte("sandbox:\n  mode: off\n"), 0o600))
	assert.Equal(t, file, testLoad(t, WithConfigFile(file)).Sandbox.File())

	home := t.TempDir()
	assert.Equal(t, filepath.Join(home, "config.yaml"), testLoad(t, WithAppHomeDir(home)).Sandbox.File())

	admin := filepath.Join(home, "admin.yaml")
	require.NoError(t, os.WriteFile(admin, []byte("debug: false\n"), 0o600))
	assert.Equal(t, admin, testLoad(t, WithAppHomeDir(home)).Sandbox.File())
}

// A worker's range holds worker.max_active_runs IDs, at least one, from
// 1 to 4294967294, and no ID of the process. The error names the range,
// sandbox.uid and worker.max_active_runs.
func TestSandboxWorkerRange(t *testing.T) {
	t.Parallel()

	ids, err := workerRange(4294967195, 100, processIDs{})
	require.NoError(t, err)
	assert.Equal(t, SandboxRange{First: 4294967195, Size: 100, worker: true}, ids, "the last ID may be the maximum")

	_, err = workerRange(4294967200, 100, processIDs{})
	require.EqualError(t, err, "the range of restricted user IDs 4294967200-4294967299 (sandbox.uid 4294967200, worker.max_active_runs 100) lies outside 1-4294967294")

	// The largest worker.max_active_runs is an error, not a wrapped or
	// truncated range, where int has 32 or 64 bits.
	_, err = workerRange(sandboxIDMax, math.MaxInt, processIDs{})
	require.ErrorContains(t, err, "lies outside 1-4294967294")

	_, err = workerRange(1000, 100, processIDs{uids: []uint32{0}, gids: []uint32{0, 1050}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1099 (sandbox.uid 1000, worker.max_active_runs 100) holds 1050, a group ID of the process: each restricted user needs its own ID")

	_, err = workerRange(1000, 100, processIDs{uids: []uint32{999, 1100}, gids: []uint32{999, 1100}})
	require.NoError(t, err, "IDs just outside the range do not count")

	ids, err = workerRange(1000, 0, processIDs{})
	require.NoError(t, err)
	assert.Equal(t, SandboxRange{First: 1000, Size: 1, worker: true}, ids, "a worker without a positive worker.max_active_runs still has the first ID")
}
