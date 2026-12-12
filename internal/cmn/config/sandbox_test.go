// Copyright (C) 2026 Yota Hamada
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

// freeIDs returns a user ID and a group ID that the test process does not have.
// The loader refuses the IDs of the process for the restricted user, so a fixed
// ID would fail on a host whose user has it.
func freeIDs() (uid, gid uint32) {
	free := func(id int, taken ...int) uint32 {
		for slices.Contains(taken, id) {
			id++
		}
		return uint32(id)
	}
	return free(10001, os.Getuid(), os.Geteuid()), free(10002, os.Getgid(), os.Getegid())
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
// warning that names the key. The mode user takes the restricted user.
func TestSandboxMode(t *testing.T) {
	cfg := loadFromYAML(t, "sandbox:\n  mode: off\n")
	assert.Equal(t, SandboxConfig{Mode: SandboxModeOff}, cfg.Sandbox)
	assert.Len(t, sandboxWarnings(cfg), 1)

	uid, gid := freeIDs()
	cfg = loadFromYAML(t, fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n  gid: %d\n", uid, gid))
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: uid, GID: gid}, cfg.Sandbox)
	assert.Empty(t, sandboxWarnings(cfg))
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
	t.Setenv("DAGU_SANDBOX_GID", "10001")
	cfg := loadFromYAML(t, "debug: false\n")
	assert.Equal(t, SandboxConfig{}, cfg.Sandbox)
}

// A wrong value stops Dagu at start. The error names the key, the expected
// range and the value, and no value is changed to make it fit.
func TestSandboxErrors(t *testing.T) {
	uid, _ := freeIDs()
	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{"user without ids", "sandbox:\n  mode: user\n", []string{`"sandbox.uid" is required when "sandbox.mode" is "user"`}},
		{"user without gid", "sandbox:\n  mode: user\n  uid: 10001\n", []string{`"sandbox.gid" is required when "sandbox.mode" is "user"`}},
		{"user without uid", "sandbox:\n  mode: user\n  gid: 10001\n", []string{`"sandbox.uid" is required when "sandbox.mode" is "user"`}},
		{"ids without mode", "sandbox:\n  uid: 10001\n  gid: 10001\n", []string{`"sandbox.mode" is required with "sandbox.uid" and "sandbox.gid"`}},
		{"gid without mode", "sandbox:\n  gid: 10001\n", []string{`"sandbox.mode" is required with "sandbox.gid"`}},
		{"off with uid", "sandbox:\n  mode: off\n  uid: 10001\n", []string{`"sandbox.mode" is "off" with "sandbox.uid":`}},
		{"off with gid", "sandbox:\n  mode: off\n  gid: 10001\n", []string{`"sandbox.mode" is "off" with "sandbox.gid":`}},
		{"off with uid and gid", "sandbox:\n  mode: off\n  uid: 10001\n  gid: 10001\n", []string{`"sandbox.mode" is "off" with "sandbox.uid" and "sandbox.gid"`}},
		{"zero", "sandbox:\n  mode: user\n  uid: 0\n  gid: 10001\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "got 0"}},
		{"negative", fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n  gid: -1\n", uid), []string{`"sandbox.gid"`, "from 1 to 4294967294", "got -1"}},
		{"too large", "sandbox:\n  mode: user\n  uid: 4294967295\n  gid: 10001\n", []string{`"sandbox.uid"`, "from 1 to 4294967294", "4294967295"}},
		{"string", "sandbox:\n  mode: user\n  uid: \"10001\"\n  gid: 10001\n", []string{`"sandbox.uid"`, `got "10001"`}},
		{"fraction", "sandbox:\n  mode: user\n  uid: 10001.5\n  gid: 10001\n", []string{`"sandbox.uid"`, "10001.5"}},
		{"integral float", "sandbox:\n  mode: user\n  uid: 10001.0\n  gid: 10001\n", []string{`"sandbox.uid"`, "float64"}},
		{"bool", "sandbox:\n  mode: user\n  uid: true\n  gid: 10001\n", []string{`"sandbox.uid"`, "got true"}},
		{"unknown key", "sandbox:\n  mode: user\n  uid: 10001\n  gid: 10001\n  groups: [1]\n", []string{`"sandbox.groups"`, "valid keys are gid, mode, uid"}},
		{"mode unknown value", "sandbox:\n  mode: maybe\n", []string{`"sandbox.mode"`, `expected "user" or "off"`, `got "maybe"`}},
		{"mode boolean", "sandbox:\n  mode: false\n", []string{`"sandbox.mode"`, `expected "user" or "off"`, "got false"}},
		{"mode quoted case", "sandbox:\n  mode: \"Off\"\n", []string{`"sandbox.mode"`, `got "Off"`}},
		{"block is not an object", "sandbox: 10001\n", []string{`"sandbox"`, "expected an object"}},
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
		require.NoError(t, os.WriteFile(file, []byte("sandbox:\n  mode: user\n  uid: 10001\n  uid: 10002\n  gid: 10001\n"), 0o600))
		_, err := NewConfigLoader(viper.New(), WithAppHomeDir(t.TempDir()), WithConfigFile(file)).Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "uid")
	})
}

// The restricted user cannot have the IDs of the process.
func TestSandboxNotTheProcessIDs(t *testing.T) {
	t.Parallel()

	user := func(uid, gid any) map[string]any { return map[string]any{"mode": "user", "uid": uid, "gid": gid} }
	_, err := parseSandboxConfig(user(1000, 2000), []int{1000}, []int{3000})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"sandbox.uid" is set to 1000, which is the user ID of the process`)

	_, err = parseSandboxConfig(user(1000, 2000), []int{5}, []int{2000})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"sandbox.gid" is set to 2000, which is the group ID of the process`)

	parsed, err := parseSandboxConfig(user(uint64(4294967294), int64(1)), []int{0}, []int{0})
	require.NoError(t, err)
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: 4294967294, GID: 1}, parsed)
}
