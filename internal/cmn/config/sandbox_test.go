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

// freeUID returns a user ID that is neither a user ID nor a group ID of the
// test process. The loader refuses the IDs of the process for a restricted
// user, so a fixed ID would fail on a host whose user has it.
func freeUID() uint32 {
	id := 10001
	for slices.Contains([]int{os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()}, id) {
		id++
	}
	return uint32(id)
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
// warning that names the key. The mode user alone is complete: the range of
// restricted users starts at 61000 and holds one ID outside a worker.
func TestSandboxMode(t *testing.T) {
	cfg := loadFromYAML(t, "sandbox:\n  mode: off\n")
	assert.Equal(t, SandboxConfig{Mode: SandboxModeOff}, cfg.Sandbox)
	assert.Len(t, sandboxWarnings(cfg), 1)

	cfg = loadFromYAML(t, "sandbox:\n  mode: user\n")
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: 61000, Size: 1}, cfg.Sandbox)
	assert.False(t, cfg.Sandbox.UIDSet())
	assert.Empty(t, sandboxWarnings(cfg))

	uid := freeUID()
	cfg = loadFromYAML(t, fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", uid))
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: uid, Size: 1, uidSet: true}, cfg.Sandbox)
	assert.Equal(t, fmt.Sprintf("%d-%d (sandbox.uid %d)", uid, uid, uid), cfg.Sandbox.UIDRange())
}

// A worker's range holds worker.max_active_runs IDs, whichever source sets
// that key.
func TestSandboxWorkerRange(t *testing.T) {
	t.Setenv("DAGU_WORKER_MAX_ACTIVE_RUNS", "")
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, []byte("sandbox:\n  mode: user\n"), 0o600))

	cfg := testLoad(t, WithConfigFile(file), WithService(ServiceWorker))
	assert.Equal(t, uint32(100), cfg.Sandbox.Size)
	assert.Equal(t, "61000-61099 (sandbox.uid 61000, worker.max_active_runs 100)", cfg.Sandbox.UIDRange())

	t.Setenv("DAGU_WORKER_MAX_ACTIVE_RUNS", "3")
	cfg = testLoad(t, WithConfigFile(file), WithService(ServiceWorker))
	assert.Equal(t, "61000-61002 (sandbox.uid 61000, worker.max_active_runs 3)", cfg.Sandbox.UIDRange())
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
		// The group ID of a restricted user is its user ID: sandbox.gid is an
		// unknown key.
		{"gid", "sandbox:\n  mode: user\n  gid: 10001\n", []string{`config: unknown key "sandbox.gid" in the block sandbox; valid keys are mode, uid`}},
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

// Every ID of the range lies from 1 to 4294967294 and is neither a user ID
// nor a group ID of the process. The error names the range and the keys that
// set it.
func TestSandboxRange(t *testing.T) {
	t.Parallel()

	user := func(uid any) map[string]any { return map[string]any{"mode": "user", "uid": uid} }
	worker := sandboxRange{worker: true, maxActiveRuns: 100}

	_, err := parseSandboxConfig(user(int64(4294967200)), worker, nil, nil)
	require.EqualError(t, err, "config: the range of restricted user IDs 4294967200-4294967299 (sandbox.uid 4294967200, worker.max_active_runs 100) ends above 4294967294")

	_, err = parseSandboxConfig(user(1000), worker, []int{0, 1050}, []int{0})
	require.EqualError(t, err, "config: the range of restricted user IDs 1000-1099 (sandbox.uid 1000, worker.max_active_runs 100) holds 1050, the user ID of the process: each restricted user needs its own ID")

	_, err = parseSandboxConfig(user(1000), sandboxRange{}, []int{5}, []int{1000})
	require.EqualError(t, err, "config: the range of restricted user IDs 1000-1000 (sandbox.uid 1000) holds 1000, the group ID of the process: each restricted user needs its own ID")

	// The last ID of the range may be the maximum.
	parsed, err := parseSandboxConfig(user(uint64(4294967195)), worker, []int{0}, []int{0})
	require.NoError(t, err)
	assert.Equal(t, SandboxConfig{Mode: SandboxModeUser, UID: 4294967195, Size: 100, worker: true, uidSet: true}, parsed)

	// IDs of the process just outside the range do not count.
	_, err = parseSandboxConfig(user(1000), worker, []int{999, 1100}, []int{999, 1100})
	require.NoError(t, err)

	// A worker that sets no positive worker.max_active_runs still has the
	// first ID.
	parsed, err = parseSandboxConfig(user(1000), sandboxRange{worker: true}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, uint32(1), parsed.Size)
}
