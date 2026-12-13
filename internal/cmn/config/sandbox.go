// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// Spec 103, "The restricted user". The block sandbox has a closed schema. An unknown
// key, a value of the wrong type, a value out of the range, mode: off with
// sandbox.uid, or sandbox.uid without a mode stops Dagu at start. The error
// names the key, the expected range and the value. The load checks no range
// of restricted users: a process checks its range before it runs steps
// itself (LocalRange, WorkerRange). The block is file only: no environment
// variable sets it or a key of it.

// Limits of the user IDs of the restricted users.
const (
	sandboxIDMin = 1
	sandboxIDMax = 4294967294
)

// defaultSandboxUID is the first user ID of the range when the file sets no
// sandbox.uid.
const defaultSandboxUID = 61000

// SandboxConfig is the block sandbox after the checks.
type SandboxConfig struct {
	// Mode is how an untrusted step runs. It is empty when the file sets no
	// mode: an untrusted step then fails before it starts.
	Mode SandboxMode
	// UID is the first user ID of the range of restricted users of the mode
	// user. The group ID of each restricted user is its user ID.
	UID uint32

	// uidSet reports that the file sets sandbox.uid.
	uidSet bool
	// file is the configuration file that the block is read from.
	file string
}

// UIDSet reports whether the file sets sandbox.uid.
func (c SandboxConfig) UIDSet() bool { return c.uidSet }

// File returns the configuration file that the process read the block from,
// or the file where it looked for one when it read none, as an absolute
// path. It is empty for a configuration that no file loaded.
func (c SandboxConfig) File() string { return c.file }

// SandboxRange is the range of user IDs of the restricted users of a
// process: sandbox.uid for a process that is not a worker, and
// worker.max_active_runs IDs from sandbox.uid for a worker.
type SandboxRange struct {
	First uint32
	Size  uint32

	// worker reports the range of a worker.
	worker bool
}

// String names the range and the keys that set it, such as
// "61000-61099 (sandbox.uid 61000, worker.max_active_runs 100)".
func (r SandboxRange) String() string {
	return describeUIDRange(r.First, uint64(r.Size), r.worker)
}

// LocalRange returns the range of restricted users of a process that is not a
// worker: the one ID sandbox.uid. It fails when that ID lies outside 1 to
// 4294967294 or is a user ID or a group ID of the process. The error names the
// range and sandbox.uid.
func (c SandboxConfig) LocalRange() (SandboxRange, error) {
	process, err := currentProcessIDs()
	if err != nil {
		return SandboxRange{}, err
	}
	return checkedRange(c.UID, 1, false, process)
}

// WorkerRange returns the range of restricted users of a worker that runs at
// most maxActiveRuns runs at once, at least one ID. It fails when an ID of
// the range lies outside 1 to 4294967294 or is a user ID or a group ID of
// the process. The error names the range, sandbox.uid and
// worker.max_active_runs.
func (c SandboxConfig) WorkerRange(maxActiveRuns int) (SandboxRange, error) {
	process, err := currentProcessIDs()
	if err != nil {
		return SandboxRange{}, err
	}
	return workerRange(c.UID, maxActiveRuns, process)
}

// workerRange is WorkerRange for the IDs of a process.
func workerRange(first uint32, maxActiveRuns int, process processIDs) (SandboxRange, error) {
	size := uint64(1)
	if maxActiveRuns > 1 {
		size = uint64(maxActiveRuns) //nolint:gosec // positive
	}
	return checkedRange(first, size, true, process)
}

// checkedRange returns the range of size IDs from first after
// checkSandboxRange.
func checkedRange(first uint32, size uint64, worker bool, process processIDs) (SandboxRange, error) {
	if err := checkSandboxRange(first, size, worker, process); err != nil {
		return SandboxRange{}, err
	}
	return SandboxRange{First: first, Size: uint32(size), worker: worker}, nil //nolint:gosec // checkSandboxRange bounds size by sandboxIDMax
}

// describeUIDRange names the range of size IDs from first, as configured,
// also when it passes the limits. worker adds the key worker.max_active_runs.
func describeUIDRange(first uint32, size uint64, worker bool) string {
	last := uint64(first) + size - 1
	if worker {
		return fmt.Sprintf("%d-%d (sandbox.uid %d, worker.max_active_runs %d)", first, last, first, size)
	}
	return fmt.Sprintf("%d-%d (sandbox.uid %d)", first, last, first)
}

// processIDs are the IDs that no restricted user may have: the real and
// effective user IDs of the process, and its real, effective and
// supplementary group IDs. Each is kept as the 32 bits that the kernel uses.
type processIDs struct {
	uids, gids []uint32
}

// currentProcessIDs returns the IDs of this process. It fails when it cannot
// read the supplementary groups, so that a group of the process is never
// missed. On Windows, which has no such IDs, os gives -1, whose 32 bits lie
// outside every range, and no group.
func currentProcessIDs() (processIDs, error) {
	groups, err := os.Getgroups()
	if err != nil && runtime.GOOS != "windows" {
		return processIDs{}, fmt.Errorf("read the groups of the process: %w", err)
	}
	var ids processIDs
	for _, id := range []int{os.Getuid(), os.Geteuid()} {
		ids.uids = append(ids.uids, idBits(id))
	}
	for _, id := range append([]int{os.Getgid(), os.Getegid()}, groups...) {
		ids.gids = append(ids.gids, idBits(id))
	}
	return ids, nil
}

// idBits returns the 32 bits of an ID that os gives as an int, which is
// negative for an ID above 2147483647 where int has 32 bits.
func idBits(id int) uint32 {
	return uint32(id) //nolint:gosec // keeps the 32 bits of the ID
}

// SandboxMode is a value of the key sandbox.mode.
type SandboxMode string

// Values of the key sandbox.mode.
const (
	// SandboxModeUser runs an untrusted step as a restricted user.
	SandboxModeUser SandboxMode = "user"
	// SandboxModeOff runs an untrusted step as the user that runs Dagu.
	SandboxModeOff SandboxMode = "off"
)

// SandboxKeyDocs lists each key of the block with its default, in the order
// of the printed configuration.
var SandboxKeyDocs = []SandboxKeyDoc{
	{"mode", "none"},
	{"uid", strconv.Itoa(defaultSandboxUID)},
}

// SandboxKeyDoc documents one key of the block sandbox.
type SandboxKeyDoc struct {
	Key     string
	Default string
}

// parseSandboxConfig checks the shape of the raw block and returns the typed
// configuration. raw is the value of the key sandbox, or nil when the file has
// none.
func parseSandboxConfig(raw any) (SandboxConfig, error) {
	if raw == nil {
		return SandboxConfig{}, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return SandboxConfig{}, fmt.Errorf("config: key %q: expected an object with the keys mode and uid, got %s",
			"sandbox", showConfigValue(raw))
	}
	for _, key := range sortedMapKeys(block) {
		if key == "gid" {
			return SandboxConfig{}, fmt.Errorf("config: key %q is gone: the group ID of each restricted user is its user ID; remove the key",
				"sandbox.gid")
		}
		if key != "uid" && key != "mode" {
			return SandboxConfig{}, fmt.Errorf("config: unknown key %q in the block sandbox; valid keys are mode, uid",
				"sandbox."+key)
		}
	}
	var mode SandboxMode
	if rawMode, set := block["mode"]; set {
		value, _ := rawMode.(string)
		switch mode = SandboxMode(value); mode {
		case SandboxModeUser, SandboxModeOff:
		default:
			return SandboxConfig{}, fmt.Errorf("config: key %q: expected %q or %q, got %s",
				"sandbox.mode", SandboxModeUser, SandboxModeOff, showConfigValue(rawMode))
		}
	}
	rawUID, hasUID := block["uid"]
	switch {
	case mode == "" && hasUID:
		return SandboxConfig{}, fmt.Errorf("config: key %q is required with %q", "sandbox.mode", "sandbox.uid")
	case mode == "":
		return SandboxConfig{}, nil
	case mode == SandboxModeOff && hasUID:
		return SandboxConfig{}, fmt.Errorf("config: key %q is %q with %q: the mode off has no restricted user",
			"sandbox.mode", SandboxModeOff, "sandbox.uid")
	case mode == SandboxModeOff:
		return SandboxConfig{Mode: SandboxModeOff}, nil
	}
	uid := uint32(defaultSandboxUID)
	if hasUID {
		var err error
		if uid, err = sandboxUID(rawUID); err != nil {
			return SandboxConfig{}, err
		}
	}
	return SandboxConfig{Mode: SandboxModeUser, UID: uid, uidSet: hasUID}, nil
}

// sandboxUID checks the key sandbox.uid. It accepts an integer of the YAML
// file only: a string or a number with a decimal point is an error.
func sandboxUID(value any) (uint32, error) {
	id, valid := configInt(value)
	if !valid || id < sandboxIDMin || id > sandboxIDMax {
		return 0, fmt.Errorf("config: key %q: expected an integer from %d to %d, got %s",
			"sandbox.uid", int64(sandboxIDMin), int64(sandboxIDMax), showConfigValue(value))
	}
	return uint32(id), nil
}

// checkSandboxRange checks that each of the size IDs from first lies within
// the limits and is no ID of the process. worker names
// worker.max_active_runs in the error.
func checkSandboxRange(first uint32, size uint64, worker bool, process processIDs) error {
	// first is at most 2^32 and size at most 2^63, so the sum fits uint64.
	last := uint64(first) + size - 1
	if first < sandboxIDMin || last > sandboxIDMax {
		return fmt.Errorf("the range of restricted user IDs %s lies outside %d-%d",
			describeUIDRange(first, size, worker), uint64(sandboxIDMin), uint64(sandboxIDMax))
	}
	for _, taken := range []struct {
		kind string
		ids  []uint32
	}{{"user", process.uids}, {"group", process.gids}} {
		for _, id := range taken.ids {
			if uint64(id) >= uint64(first) && uint64(id) <= last {
				return fmt.Errorf("the range of restricted user IDs %s holds %d, a %s ID of the process: each restricted user needs its own ID",
					describeUIDRange(first, size, worker), id, taken.kind)
			}
		}
	}
	return nil
}

// loadSandboxConfig reads the block sandbox of the file.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	parsed, err := parseSandboxConfig(l.v.Get("sandbox"))
	if err != nil {
		return err
	}
	// The path as opened: no environment reference in it is expanded again.
	parsed.file = l.fileRead
	if parsed.file == "" {
		parsed.file = l.defaultConfigFile
	}
	if abs, err := filepath.Abs(parsed.file); err == nil && parsed.file != "" {
		parsed.file = abs
	}
	cfg.Sandbox = parsed
	if parsed.Mode == SandboxModeOff {
		l.warnings = append(l.warnings, `sandbox.mode is "off": an untrusted step runs as the Dagu user`)
	}
	return nil
}
