// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent step inside a sandboxed agent step fails, with or without
// sandbox: true: the parent step holds the restricted user, and its agent
// chose the input. Inside an agent step without the sandbox, an agent step
// starts (Spec 103, "Limits").
func TestNestedAgentStep(t *testing.T) {
	t.Parallel()

	user := config.SandboxConfig{Mode: config.SandboxModeUser}
	ctx := WithStep(context.Background(), &Step{name: "code", iso: &isolation{}})
	for _, sandbox := range []bool{true, false} {
		_, err := Begin(ctx, Request{StepName: "verify", Sandbox: sandbox, Config: user, Log: io.Discard})
		assert.EqualError(t, err, `agent step "verify" cannot run inside the sandboxed agent step "code"`)
	}

	ctx = WithStep(context.Background(), &Step{name: "code"})
	step, err := Begin(ctx, Request{StepName: "verify", Config: user, Log: io.Discard})
	assert.NoError(t, err)
	assert.False(t, step.Isolated())
}

// The step alone decides whether it runs as the restricted user. Without
// sandbox: true, it runs without isolation, on a host with or without a
// sandbox, and its log says so. With sandbox: true on a host without a
// sandbox, it fails before it starts, and the error names the step and the
// configuration file (Spec 103, "Default and errors").
func TestBeginWithoutRestrictedUser(t *testing.T) {
	t.Parallel()

	for _, cfg := range []config.SandboxConfig{{}, {Mode: config.SandboxModeUser}} {
		var log strings.Builder
		step, err := Begin(context.Background(), Request{StepName: "verify", Config: cfg, Log: &log})
		require.NoError(t, err)
		assert.False(t, step.Isolated())
		assert.Equal(t, SandboxOffLine+"\n", log.String())
	}

	_, err := Begin(context.Background(), Request{StepName: "fix", Sandbox: true, ConfigFile: "/home/dagu/.config/dagu/config.yaml", Log: io.Discard})
	assert.EqualError(t, err, `agent step "fix": with.sandbox: true needs a sandbox on this host: `+
		`set "sandbox: {mode: user}" in "/home/dagu/.config/dagu/config.yaml" on Linux, or set with.sandbox: false`)
}

// A restricted user with the ID 0, or with the user ID or the group ID of the
// worker user, fails the step before Dagu stops any process of that user
// (Spec 103, "The restricted user").
func TestBeginWithRestrictedUserFails(t *testing.T) {
	t.Parallel()

	configs := []config.SandboxConfig{{Mode: config.SandboxModeUser}}
	// Windows has no user ID: Geteuid and Getegid return -1 there.
	for _, id := range []int{os.Geteuid(), os.Getegid()} {
		if id > 0 {
			configs = append(configs, config.SandboxConfig{Mode: config.SandboxModeUser, UID: uint32(id)}) //nolint:gosec // An ID fits in uint32.
		}
	}
	for _, cfg := range configs {
		step, err := Begin(context.Background(), Request{StepName: "verify", Sandbox: true, Config: cfg, Log: io.Discard})
		assert.Nil(t, step)
		assert.ErrorContains(t, err, `agent step "verify": sandbox.uid must not be 0 or an ID of the worker user`)
	}
}

// The ID of the restricted user must be neither the user ID, the primary
// group ID nor the group ID of an account or a group of the account files,
// whose members would pass the folders that the restricted group passes (Spec
// 103, "The restricted user"). The IDs compare as numbers, so a leading zero
// names the same ID. A row whose ID is not a number names no ID, as the C
// library skips it, and a file that cannot be read fails the check.
func TestCheckFreeID(t *testing.T) {
	t.Parallel()

	file := func(text string) func() (io.ReadCloser, error) {
		return func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }
	}
	files := func(passwd, group string) accountFiles {
		return accountFiles{passwd: file(passwd), group: file(group)}
	}
	const root = "root:x:0:0:root:/root:/bin/sh\n"
	for name, tc := range map[string]struct {
		files accountFiles
		want  string
	}{
		"free":           {files: files(root+"# alice:x:61000:61000\n\n", "root:x:0:\n")},
		"malformed rows": {files: files(root+"+::::::\nbad:x:61000x:61000x::/:/bin/sh\nshort:x\n", "+:::\nbad:x:x61000:\n")},
		"no files":       {files: accountFiles{passwd: func() (io.ReadCloser, error) { return nil, os.ErrNotExist }, group: func() (io.ReadCloser, error) { return nil, os.ErrNotExist }}},
		"user account":   {files: files(root+"alice:x:61000:100::/home/alice:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "alice" of the host`},
		"leading zero":   {files: files(root+"alice:x:061000:100::/home/alice:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "alice" of the host`},
		// glibc reads an ID with strtoul: white space and a sign before the
		// digits, and nothing after them.
		"plus user":     {files: files(root+"alice:x:+61000:100::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "alice" of the host`},
		"space user":    {files: files(root+"alice:x: 61000:100::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "alice" of the host`},
		"tab user":      {files: files(root+"alice:x:\t+061000:100::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "alice" of the host`},
		"plus primary":  {files: files(root+"bob:x:1001:+61000::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the primary group of the user account "bob" of the host`},
		"space primary": {files: files(root+"bob:x:1001: 61000::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the primary group of the user account "bob" of the host`},
		"plus group":    {files: files(root, "staff:x:+61000:\n"), want: `the restricted user ID 61000 (sandbox.uid) is the group "staff" of the host`},
		"space group":   {files: files(root, "staff:x: 61000:\n"), want: `the restricted user ID 61000 (sandbox.uid) is the group "staff" of the host`},
		// A minus sign negates at 64 bits before the clamp to 32 bits.
		"negative wrap":   {files: files(root+"wrap:x:-18446744073709490616:1::/:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the user account "wrap" of the host`},
		"other spellings": {files: files(root+"neg:x:-61000:-61000::/:/bin/sh\nbig:x:4295028296:1::/:/bin/sh\ntail:x:61000 :1::/:/bin/sh\nsign:x:+ 61000:1::/:/bin/sh\n", "neg:x:-61000:\n")},
		"primary group":   {files: files(root+"bob:x:1001:0061000::/home/bob:/bin/sh\n", ""), want: `the restricted user ID 61000 (sandbox.uid) is the primary group of the user account "bob" of the host`},
		"group":           {files: files(root, "staff:x:61000:carol\n"), want: `the restricted user ID 61000 (sandbox.uid) is the group "staff" of the host`},
		"unreadable file": {files: accountFiles{passwd: file(root), group: func() (io.ReadCloser, error) { return nil, errors.New("input/output error") }}, want: "read the account files of the host for the restricted user ID 61000 (sandbox.uid): input/output error"},
	} {
		err := checkFreeID(61000, tc.files)
		if tc.want == "" {
			assert.NoError(t, err, name)
		} else {
			assert.EqualError(t, err, tc.want, name)
		}
	}
}

// fileID reads an ID as strtoul of glibc in base 10 does at 64 bits, then
// clamps it to 32 bits as the files parser of glibc does.
func TestFileID(t *testing.T) {
	t.Parallel()

	for field, want := range map[string]uint32{
		"61000":                   61000,
		" +061000":                61000,
		"-0":                      0,
		"-1":                      math.MaxUint32,
		"4294967296":              math.MaxUint32,
		"18446744073709551615":    math.MaxUint32,
		"-18446744073709551615":   1,
		"-18446744073709551616":   math.MaxUint32,
		"-18446744073709490616":   61000,
		"99999999999999999999999": math.MaxUint32,
	} {
		got, ok := fileID(field)
		assert.True(t, ok, field)
		assert.Equal(t, want, got, field)
	}
	for _, field := range []string{"", " ", "+", "61000x", "61000 ", "+ 61000", "0x10"} {
		_, ok := fileID(field)
		assert.False(t, ok, field)
	}
}

// A marker next to the work directory fails CheckWorkDir, at the place where
// a step makes it, beside the resolved work directory, and at the place where
// an earlier release made it, beside a link that names the work directory.
func TestCheckWorkDirFindsBothMarkers(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}

	base := t.TempDir()
	work := filepath.Join(base, "private", "work")
	require.NoError(t, os.MkdirAll(work, 0o700))
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(work, link))
	require.NoError(t, CheckWorkDir(link))

	for _, marker := range []string{work + handoffSuffix, link + handoffSuffix} {
		require.NoError(t, os.WriteFile(marker, nil, 0o600))
		err := CheckWorkDir(link)
		require.ErrorIs(t, err, ErrRunAborted, marker)
		assert.ErrorContains(t, err, "not given back safely", marker)
		require.NoError(t, os.Remove(marker))
	}
}

// A step that is not an agent step and a step without isolation get an empty
// private folder in the system temp folder, which the remove func removes with
// all it holds.
func TestTempDir(t *testing.T) {
	t.Parallel()

	for name, step := range map[string]*Step{"NoStep": nil, "SandboxOff": {name: "verify"}} {
		dir, remove, err := step.TempDir("dagu-test-")
		require.NoError(t, err, name)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err, name)
		assert.Empty(t, entries, name)
		if goruntime.GOOS != "windows" {
			info, err := os.Stat(dir)
			require.NoError(t, err, name)
			assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), name)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{}"), 0o600), name)
		// A process of the step can leave a folder that its owner cannot write.
		locked := filepath.Join(dir, "locked")
		require.NoError(t, os.Mkdir(locked, 0o700), name)
		require.NoError(t, os.WriteFile(filepath.Join(locked, "history.jsonl"), []byte("{}"), 0o600), name)
		require.NoError(t, os.Chmod(locked, 0o500), name)
		require.NoError(t, remove(), name)
		assert.NoDirExists(t, dir, name)
	}
}

// filterEnv drops the variables of Dagu, but DAGU_OUTPUT_FILE, and never
// returns nil.
func TestFilterEnv(t *testing.T) {
	t.Parallel()

	got := filterEnv([]string{"PATH=/bin", "DAGU_HOME=/root/.dagu", "dagu_lower=x", "DAGU_OUTPUT_FILE=/out", "DAG_RUN_ID=1", "DAGUX=kept"})
	assert.Equal(t, []string{"PATH=/bin", "DAGU_OUTPUT_FILE=/out", "DAG_RUN_ID=1", "DAGUX=kept"}, got)
	assert.NotNil(t, filterEnv(nil))
}

// freeRange returns the first ID of a range of size IDs from from on that
// holds no real, effective or supplementary ID of the test process, so that
// the start check does not refuse it for the IDs of the machine.
func freeRange(t *testing.T, from uint32, size uint32) uint32 {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil && goruntime.GOOS != "windows" {
		require.NoError(t, err)
	}
	var taken []uint32
	for _, id := range append([]int{os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid()}, groups...) {
		taken = append(taken, idBits(id))
	}
	first := from
	for moved := true; moved; {
		moved = false
		for _, id := range taken {
			if id >= first && id-first < size {
				first, moved = id+1, true
			}
		}
	}
	return first
}

// The start checks need nothing without a sandbox. With user, a
// process outside Linux fails them with the error each of its isolated steps
// would get, and a process checks one ID and a worker a range that follows
// worker.max_active_runs.
func TestCheckSandbox(t *testing.T) {
	t.Parallel()

	none := &config.Config{}
	ids, err := CheckLocalSandbox(none)
	require.NoError(t, err)
	assert.Zero(t, ids)
	ids, err = CheckWorkerSandbox(none, 1)
	require.NoError(t, err)
	assert.Zero(t, ids)
	if goruntime.GOOS == "linux" {
		return
	}
	cfg := &config.Config{Sandbox: config.SandboxConfig{Mode: config.SandboxModeUser, UID: freeRange(t, 10001, 3)}}
	const needsLinux = `sandbox.mode is "user", but a sandboxed agent step cannot run as the restricted user: the change to the restricted user needs Linux`
	ids, err = CheckLocalSandbox(cfg)
	require.EqualError(t, err, needsLinux)
	uid := cfg.Sandbox.UID
	assert.Equal(t, fmt.Sprintf("%d-%d (sandbox.uid %d)", uid, uid, uid), ids.Range.String())
	ids, err = CheckWorkerSandbox(cfg, 3)
	require.EqualError(t, err, needsLinux)
	assert.Equal(t, fmt.Sprintf("%d-%d (sandbox.uid %d, worker.max_active_runs 3)", uid, uid+2, uid), ids.Range.String())
}

// A range that holds an ID of the process fails before any other check,
// and the error names the range.
func TestCheckLocalSandboxOwnID(t *testing.T) {
	t.Parallel()

	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	cfg := &config.Config{Sandbox: config.SandboxConfig{Mode: config.SandboxModeUser, UID: uint32(own)}} //nolint:gosec // a positive user ID
	ids, err := CheckLocalSandbox(cfg)
	require.EqualError(t, err, fmt.Sprintf(`sandbox.mode is "user", but a sandboxed agent step cannot run as the restricted user: `+
		"the range of restricted user IDs %d-%d (sandbox.uid %d) holds %d, a user ID of the process: each restricted user needs its own ID", own, own, own, own))
	assert.Zero(t, ids)
}

// Concurrent checks of one range wait for one another: the range passes its
// checks once, and every caller gets that result. A check that could not try
// the switch is incomplete and not kept, so the next check tries again.
func TestCheckSandboxOncePerRange(t *testing.T) {
	t.Parallel()

	ids := idRange{first: 4000000001, size: 1}
	want := config.SandboxRange{First: ids.first, Size: 1}
	rangeOf := func() (config.SandboxRange, error) { return want, nil }
	var uses atomic.Int32
	use := func(config.SandboxRange) (bool, error) {
		time.Sleep(20 * time.Millisecond)
		return uses.Add(1) > 1, nil
	}

	first, err := checkSandbox(config.SandboxModeUser, ids, rangeOf, use)
	require.NoError(t, err)
	assert.Equal(t, SandboxResult{Range: want, Incomplete: true}, first)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			got, err := checkSandbox(config.SandboxModeUser, ids, rangeOf, use)
			assert.NoError(t, err)
			assert.Equal(t, SandboxResult{Range: want}, got)
		})
	}
	wg.Wait()
	assert.Equal(t, int32(2), uses.Load(), "the incomplete first check is tried again once, then kept")
}

// A step without isolation gets no working folder: its process can start
// anywhere.
func TestWorkTempDirWithoutIsolation(t *testing.T) {
	var step *Step
	dir, remove, err := step.WorkTempDir("dagu-agent-")
	require.NoError(t, err)
	assert.Empty(t, dir)
	require.NoError(t, remove())
}
