// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"strconv"
)

// Spec 103, "The restricted user". The block sandbox has a closed schema. An unknown
// key, a value of the wrong type, a value out of the range, mode: off with
// sandbox.uid, sandbox.uid without a mode, or a range of restricted users that
// leaves the limits or holds an ID of the process stops Dagu at start. The
// error names the key, the expected range and the value. The block is file
// only: no environment variable sets it or a key of it.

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
	// Size is the number of IDs of the range of the mode user:
	// worker.max_active_runs for a worker, and 1 for another process.
	Size uint32

	// worker reports that worker.max_active_runs sets Size.
	worker bool
	// uidSet reports that the file sets sandbox.uid.
	uidSet bool
}

// UIDRange names the range of restricted user IDs and the keys that set it,
// such as "61000-61099 (sandbox.uid 61000, worker.max_active_runs 100)".
func (c SandboxConfig) UIDRange() string {
	return describeUIDRange(c.UID, int64(c.Size), c.worker)
}

// UIDSet reports whether the file sets sandbox.uid.
func (c SandboxConfig) UIDSet() bool { return c.uidSet }

// describeUIDRange names the range of size IDs from first. size is int64 so
// that a range past the limits is named as configured.
func describeUIDRange(first uint32, size int64, worker bool) string {
	last := int64(first) + size - 1
	if worker {
		return fmt.Sprintf("%d-%d (sandbox.uid %d, worker.max_active_runs %d)", first, last, first, size)
	}
	return fmt.Sprintf("%d-%d (sandbox.uid %d)", first, last, first)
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

// sandboxRange is what decides the size of the range of restricted users.
type sandboxRange struct {
	// worker reports a worker process, whose range holds maxActiveRuns IDs.
	// The range of another process holds one ID.
	worker        bool
	maxActiveRuns int
}

// size returns the number of IDs of the range, at least 1: the first ID is
// the restricted user of the process.
func (r sandboxRange) size() int64 {
	if !r.worker {
		return 1
	}
	return max(int64(r.maxActiveRuns), 1)
}

// parseSandboxConfig checks the raw block and returns the typed configuration.
// raw is the value of the key sandbox, or nil when the file has none.
// processUIDs and processGIDs are the real and effective IDs of the process,
// which no restricted user may have.
func parseSandboxConfig(raw any, ids sandboxRange, processUIDs, processGIDs []int) (SandboxConfig, error) {
	if raw == nil {
		return SandboxConfig{}, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return SandboxConfig{}, fmt.Errorf("config: key %q: expected an object with the keys mode and uid, got %s",
			"sandbox", showConfigValue(raw))
	}
	for _, key := range sortedMapKeys(block) {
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
	size, err := checkSandboxRange(uid, ids, processUIDs, processGIDs)
	if err != nil {
		return SandboxConfig{}, err
	}
	return SandboxConfig{Mode: SandboxModeUser, UID: uid, Size: size, worker: ids.worker, uidSet: hasUID}, nil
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

// checkSandboxRange checks that every ID of the range from first lies within
// the limits and is neither a user ID nor a group ID of the process, and
// returns the size of the range.
func checkSandboxRange(first uint32, ids sandboxRange, processUIDs, processGIDs []int) (uint32, error) {
	size := ids.size()
	last := int64(first) + size - 1
	if last > sandboxIDMax {
		return 0, fmt.Errorf("config: the range of restricted user IDs %s ends above %d",
			describeUIDRange(first, size, ids.worker), int64(sandboxIDMax))
	}
	for _, taken := range []struct {
		kind string
		ids  []int
	}{{"user", processUIDs}, {"group", processGIDs}} {
		for _, id := range taken.ids {
			if int64(id) >= int64(first) && int64(id) <= last {
				return 0, fmt.Errorf("config: the range of restricted user IDs %s holds %d, the %s ID of the process: each restricted user needs its own ID",
					describeUIDRange(first, size, ids.worker), id, taken.kind)
			}
		}
	}
	return uint32(size), nil
}

// loadSandboxConfig reads the block sandbox of the file.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	ids := sandboxRange{worker: l.service == ServiceWorker, maxActiveRuns: cfg.Worker.MaxActiveRuns}
	parsed, err := parseSandboxConfig(l.v.Get("sandbox"), ids,
		[]int{os.Getuid(), os.Geteuid()}, []int{os.Getgid(), os.Getegid()})
	if err != nil {
		return err
	}
	cfg.Sandbox = parsed
	if parsed.Mode == SandboxModeOff {
		l.warnings = append(l.warnings, `sandbox.mode is "off": an untrusted step runs as the Dagu user`)
	}
	return nil
}
