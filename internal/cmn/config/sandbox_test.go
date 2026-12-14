// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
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

// Without the block, the host has no sandbox.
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

// The mode user gives the host a sandbox, with no warning.
func TestSandboxMode(t *testing.T) {
	uid := freeUID(t)
	cfg := loadFromYAML(t, fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", uid))
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: uid, Size: 128, uidSet: true}, cfg.Sandbox)
	assert.True(t, cfg.Sandbox.UIDSet())
	assert.False(t, cfg.Sandbox.SizeSet())
	assert.Empty(t, sandboxWarnings(cfg))
}

// Without sandbox.uid and sandbox.size, the range of restricted users is
// 61000-61127.
func TestSandboxDefaultRange(t *testing.T) {
	t.Parallel()

	parsed, err := parseSandboxConfig(map[string]any{"mode": "user"})
	require.NoError(t, err)
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: 61000, Size: 128}, parsed)
	assert.False(t, parsed.UIDSet())
	assert.Equal(t, "61000-61127 (sandbox.uid 61000, sandbox.size 128)", SandboxRange{First: parsed.UID, Size: parsed.Size}.String())
}

// sandbox.size sets the number of restricted users, from 1 to 1024.
func TestSandboxSize(t *testing.T) {
	t.Parallel()

	for _, size := range []int{1, 1024} {
		parsed, err := parseSandboxConfig(map[string]any{"mode": "user", "size": size})
		require.NoError(t, err)
		assert.Equal(t, uint32(size), parsed.Size) //nolint:gosec // a small size
		assert.True(t, parsed.SizeSet())
	}
}

// The blocks sandbox, agent_tools, and ai are file only. A variable that names a
// whole block stops Dagu at start. The error names the variable and the key,
// and never repeats the value.
func TestFileOnlyBlockVariablesStopStart(t *testing.T) {
	for _, tc := range []struct{ variable, block string }{
		{"DAGU_SANDBOX", "sandbox"},
		{"DAGU_AGENT_TOOLS", "agent_tools"},
		{"DAGU_AI", "ai"},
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
		{"size without mode", "sandbox:\n  size: 4\n", []string{`"sandbox.mode" is required with "sandbox.size"`}},
		{"size zero", "sandbox:\n  mode: user\n  size: 0\n", []string{`config: key "sandbox.size": expected an integer from 1 to 1024, got 0`}},
		{"size too large", "sandbox:\n  mode: user\n  size: 1025\n", []string{`"sandbox.size"`, "from 1 to 1024", "got 1025"}},
		{"size string", "sandbox:\n  mode: user\n  size: \"4\"\n", []string{`"sandbox.size"`, `got "4"`}},
		{"block without mode", "sandbox: {}\n", []string{`config: key "sandbox.mode" is required in the block sandbox: set it to "user", or remove the block`}},
		{"zero", "sandbox:\n  mode: user\n  uid: 0\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "got 0"}},
		{"negative", "sandbox:\n  mode: user\n  uid: -1\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "got -1"}},
		{"too large", "sandbox:\n  mode: user\n  uid: 4294967295\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "4294967295"}},
		{"string", "sandbox:\n  mode: user\n  uid: \"10001\"\n", []string{`"sandbox.uid"`, `got "10001"`}},
		{"fraction", "sandbox:\n  mode: user\n  uid: 10001.5\n", []string{`"sandbox.uid"`, "10001.5"}},
		{"integral float", "sandbox:\n  mode: user\n  uid: 10001.0\n", []string{`"sandbox.uid"`, "float64"}},
		{"bool", "sandbox:\n  mode: user\n  uid: true\n", []string{`"sandbox.uid"`, "got true"}},
		{"unknown key", "sandbox:\n  mode: user\n  uid: 10001\n  groups: [1]\n", []string{`"sandbox.groups"`, "valid keys are mode, uid, size"}},
		{"mode unknown value", "sandbox:\n  mode: maybe\n", []string{`config: key "sandbox.mode": expected "user", got "maybe"`}},
		{"mode off", "sandbox:\n  mode: off\n", []string{`config: key "sandbox.mode": expected "user", got "off"`}},
		{"mode boolean", "sandbox:\n  mode: false\n", []string{`"sandbox.mode"`, `expected "user"`, "got false"}},
		{"mode quoted case", "sandbox:\n  mode: \"Off\"\n", []string{`"sandbox.mode"`, `got "Off"`}},
		{"block is not an object", "sandbox: 10001\n", []string{`"sandbox"`, "expected an object with the keys mode, uid and size"}},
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

// A range holds no ID of the process, its supplementary groups included, and
// lies from 1 to 4294967294. The IDs compare as 32 bits. The error names the
// range, sandbox.uid and sandbox.size.
func TestSandboxRangeChecks(t *testing.T) {
	t.Parallel()

	err := checkSandboxRange(1000, 1, processIDs{uids: []uint32{1000}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1000 (sandbox.uid 1000, sandbox.size 1) holds 1000, a user ID of the process: each restricted user needs its own ID")

	err = checkSandboxRange(1000, 100, processIDs{uids: []uint32{0}, gids: []uint32{0, 27, 1050}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1099 (sandbox.uid 1000, sandbox.size 100) holds 1050, a group ID of the process: each restricted user needs its own ID")

	require.NoError(t, checkSandboxRange(1000, 100, processIDs{uids: []uint32{999, 1100}, gids: []uint32{999, 1100}}), "IDs just outside the range do not count")

	// A group ID above 2147483647, which os gives as a negative int where
	// int has 32 bits.
	high := idBits(-2147483648)
	assert.Equal(t, uint32(2147483648), high)
	require.ErrorContains(t, checkSandboxRange(2147483648, 1, processIDs{gids: []uint32{high}}), "holds 2147483648, a group ID of the process")

	require.NoError(t, checkSandboxRange(4294967195, 100, processIDs{}), "the last ID may be the maximum")
	err = checkSandboxRange(4294967200, 100, processIDs{})
	require.EqualError(t, err, "the range of restricted user IDs 4294967200-4294967299 (sandbox.uid 4294967200, sandbox.size 100) lies outside 1-4294967294")
}

// The load checks only the shape of the block: a range that holds an ID of
// the process loads, and Range, which a process checks before it runs steps,
// refuses it and names the range, sandbox.uid and sandbox.size.
func TestSandboxLoadLeavesRangeCheck(t *testing.T) {
	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil, "sandbox:\n  mode: user\n  uid: %d\n", own), 0o600))

	cfg := testLoad(t, WithConfigFile(file))
	assert.Equal(t, uint32(own), cfg.Sandbox.UID) //nolint:gosec // a positive user ID

	_, err := cfg.Sandbox.Range()
	require.EqualError(t, err, fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d, sandbox.size 128) holds %d, a user ID of the process: each restricted user needs its own ID", own, own+127, own, own))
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
	require.NoError(t, os.WriteFile(file, []byte("debug: false\n"), 0o600))
	assert.Equal(t, file, testLoad(t, WithConfigFile(file)).Sandbox.File())

	home := t.TempDir()
	assert.Equal(t, filepath.Join(home, "config.yaml"), testLoad(t, WithAppHomeDir(home)).Sandbox.File())

	admin := filepath.Join(home, "admin.yaml")
	require.NoError(t, os.WriteFile(admin, []byte("debug: false\n"), 0o600))
	assert.Equal(t, admin, testLoad(t, WithAppHomeDir(home)).Sandbox.File())
}
