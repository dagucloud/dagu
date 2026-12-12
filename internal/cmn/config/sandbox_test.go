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
	process, err := CurrentProcessIDs()
	require.NoError(t, err)
	id := uint32(10001)
	for slices.Contains(process.UIDs, id) || slices.Contains(process.GIDs, id) {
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

	ids, err := workerRange(parsed.UID, 100, ProcessIDs{})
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

// A process checks its one-ID range: the first ID is no ID of the process,
// its supplementary groups included. The IDs compare as 32 bits.
func TestSandboxFirstID(t *testing.T) {
	t.Parallel()

	err := checkSandboxRange(1000, 1, false, ProcessIDs{UIDs: []uint32{1000}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1000 (sandbox.uid 1000) holds 1000, a user ID of the process: each restricted user needs its own ID")

	err = checkSandboxRange(1000, 1, false, ProcessIDs{UIDs: []uint32{0}, GIDs: []uint32{0, 27, 1000}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1000 (sandbox.uid 1000) holds 1000, a group ID of the process: each restricted user needs its own ID")

	require.ErrorContains(t, checkSandboxRange(2147483648, 1, false, ProcessIDs{GIDs: []uint32{2147483648}}), "holds 2147483648, a group ID of the process")

	require.NoError(t, checkSandboxRange(sandboxIDMax, 1, false, ProcessIDs{}), "the maximum ID is a valid first ID")
}

// The IDs of a Linux process are every ID of the lines Uid, Gid and Groups of
// /proc/self/status, up to 4294967295 also where int has 32 bits. A missing
// or malformed line is an error, never a process without IDs.
func TestParseStatusIDs(t *testing.T) {
	t.Parallel()

	status := "Name:\tdagu\nUid:\t0\t1000\t1001\t1002\nGid:\t2147483648\t5\t6\t7\nGroups:\t27 4294967294 \nNoNewPrivs:\t1\n"
	ids, err := parseStatusIDs(status)
	require.NoError(t, err)
	assert.Equal(t, ProcessIDs{
		EUID: 1000, EGID: 5,
		UIDs:   []uint32{0, 1000, 1001, 1002},
		GIDs:   []uint32{2147483648, 5, 6, 7, 27, 4294967294},
		Groups: []uint32{27, 4294967294},
	}, ids)

	ids, err = parseStatusIDs("Uid:\t1\t1\t1\t1\nGid:\t2\t2\t2\t2\nGroups:\n")
	require.NoError(t, err, "a process may have no supplementary group")
	assert.Equal(t, ProcessIDs{EUID: 1, EGID: 2, UIDs: []uint32{1, 1, 1, 1}, GIDs: []uint32{2, 2, 2, 2}}, ids)

	for _, bad := range []string{
		"Uid:\t1\t1\t1\t1\nGid:\t2\t2\t2\t2\n",
		"Uid:\t1\t1\t1\t1\nGroups:\t3\n",
		"Gid:\t2\t2\t2\t2\nGroups:\t3\n",
		"Uid:\t1\t1\nGid:\t2\t2\t2\t2\nGroups:\n",
		"Uid:\t1\t1\t1\t-1\nGid:\t2\t2\t2\t2\nGroups:\n",
		"Uid:\t1\t1\t1\t1\nGid:\t2\t2\t2\t2\nGroups:\tx\n",
		"",
	} {
		_, err := parseStatusIDs(bad)
		assert.Error(t, err, bad)
	}
}

// The loader checks the one-ID range against the IDs of the process, except
// for a worker, which checks its whole range when it starts and names it in
// the error.
func TestSandboxLoadChecksFirstID(t *testing.T) {
	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil, "sandbox:\n  mode: user\n  uid: %d\n", own), 0o600))

	err := testLoadWithError(t, WithConfigFile(file))
	require.ErrorContains(t, err, fmt.Sprintf("config: the range of restricted user IDs %d-%d (sandbox.uid %d) holds %d, a user ID of the process", own, own, own, own))

	cfg := testLoad(t, WithConfigFile(file), WithWorkerSandboxCheck())
	assert.Equal(t, uint32(own), cfg.Sandbox.UID) //nolint:gosec // a positive user ID
}

// A worker's range holds worker.max_active_runs IDs, at least one, from
// 1 to 4294967294, and no ID of the process. The error names the range,
// sandbox.uid and worker.max_active_runs.
func TestSandboxWorkerRange(t *testing.T) {
	t.Parallel()

	ids, err := workerRange(4294967195, 100, ProcessIDs{})
	require.NoError(t, err)
	assert.Equal(t, SandboxRange{First: 4294967195, Size: 100}, ids, "the last ID may be the maximum")

	_, err = workerRange(4294967200, 100, ProcessIDs{})
	require.EqualError(t, err, "the range of restricted user IDs 4294967200-4294967299 (sandbox.uid 4294967200, worker.max_active_runs 100) lies outside 1-4294967294")

	// The largest worker.max_active_runs is an error, not a wrapped or
	// truncated range, where int has 32 or 64 bits.
	_, err = workerRange(sandboxIDMax, math.MaxInt, ProcessIDs{})
	require.ErrorContains(t, err, "lies outside 1-4294967294")

	_, err = workerRange(1000, 100, ProcessIDs{UIDs: []uint32{0}, GIDs: []uint32{0, 1050}})
	require.EqualError(t, err, "the range of restricted user IDs 1000-1099 (sandbox.uid 1000, worker.max_active_runs 100) holds 1050, a group ID of the process: each restricted user needs its own ID")

	_, err = workerRange(1000, 100, ProcessIDs{UIDs: []uint32{999, 1100}, GIDs: []uint32{999, 1100}})
	require.NoError(t, err, "IDs just outside the range do not count")

	ids, err = workerRange(1000, 0, ProcessIDs{})
	require.NoError(t, err)
	assert.Equal(t, SandboxRange{First: 1000, Size: 1}, ids, "a worker without a positive worker.max_active_runs still has the first ID")
}
