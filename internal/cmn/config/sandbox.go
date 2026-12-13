// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// Spec 103, "Host configuration". The block sandbox has a closed schema. An
// unknown key, a value of the wrong type, a value out of the range, or a
// block without a mode stops Dagu at start. The error names the key, the
// expected range and the value. The load checks no range of restricted users:
// a process checks its range before it runs steps itself (Range). The block
// is file only: no environment variable sets it or a key of it.

// Limits of the user IDs of the restricted users.
const (
	sandboxIDMin = 1
	sandboxIDMax = 4294967294
)

// defaultSandboxUID is the first user ID of the range when the file sets no
// sandbox.uid.
const defaultSandboxUID = 61000

// Limits and default of sandbox.size, the number of restricted users.
const (
	defaultSandboxSize = 128
	sandboxSizeMax     = 1024
)

// SandboxConfig is the block sandbox after the checks.
type SandboxConfig struct {
	// Mode is SandboxModeUser on a host with a sandbox, and empty on a host
	// without one.
	Mode SandboxMode
	// UID is the first user ID of the range of restricted users. The group
	// ID of each restricted user is its user ID.
	UID uint32
	// Size is the number of IDs of the range, from UID.
	Size uint32

	// uidSet reports that the file sets sandbox.uid.
	uidSet bool
	// sizeSet reports that the file sets sandbox.size.
	sizeSet bool
	// file is the configuration file that the block is read from.
	file string
}

// UIDSet reports whether the file sets sandbox.uid.
func (c SandboxConfig) UIDSet() bool { return c.uidSet }

// SizeSet reports whether the file sets sandbox.size.
func (c SandboxConfig) SizeSet() bool { return c.sizeSet }

// File returns the configuration file that the process read the block from,
// or the file where it looked for one when it read none, as an absolute
// path. It is empty for a configuration that no file loaded.
func (c SandboxConfig) File() string { return c.file }

// SandboxRange is the range of user IDs of the restricted users: Size IDs
// from First.
type SandboxRange struct {
	First uint32
	Size  uint32
}

// String names the range and the keys that set it, such as
// "61000-61127 (sandbox.uid 61000, sandbox.size 128)".
func (r SandboxRange) String() string {
	return describeUIDRange(r.First, r.Size)
}

// Range returns the range of restricted users. It fails when an ID of the
// range lies outside 1 to 4294967294 or is a user ID or a group ID of the
// process. The error names the range, sandbox.uid and sandbox.size.
func (c SandboxConfig) Range() (SandboxRange, error) {
	process, err := currentProcessIDs()
	if err != nil {
		return SandboxRange{}, err
	}
	if err := checkSandboxRange(c.UID, c.Size, process); err != nil {
		return SandboxRange{}, err
	}
	return SandboxRange{First: c.UID, Size: c.Size}, nil
}

// describeUIDRange names the range of size IDs from first, as configured,
// also when it passes the limits.
func describeUIDRange(first, size uint32) string {
	last := uint64(first) + uint64(size) - 1
	return fmt.Sprintf("%d-%d (sandbox.uid %d, sandbox.size %d)", first, last, first, size)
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
	// SandboxModeUser runs a sandboxed agent step as a restricted user.
	SandboxModeUser SandboxMode = "user"
)

// SandboxKeyDocs lists each key of the block with its default, in the order
// of the printed configuration.
var SandboxKeyDocs = []SandboxKeyDoc{
	{"mode", "none"},
	{"uid", strconv.Itoa(defaultSandboxUID)},
	{"size", strconv.Itoa(defaultSandboxSize)},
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
		return SandboxConfig{}, fmt.Errorf("config: key %q: expected an object with the keys mode, uid and size, got %s",
			"sandbox", showConfigValue(raw))
	}
	for _, key := range sortedMapKeys(block) {
		if key == "gid" {
			return SandboxConfig{}, fmt.Errorf("config: key %q is gone: the group ID of each restricted user is its user ID; remove the key",
				"sandbox.gid")
		}
		if key != "uid" && key != "mode" && key != "size" {
			return SandboxConfig{}, fmt.Errorf("config: unknown key %q in the block sandbox; valid keys are mode, uid, size",
				"sandbox."+key)
		}
	}
	var mode SandboxMode
	if rawMode, set := block["mode"]; set {
		value, _ := rawMode.(string)
		if mode = SandboxMode(value); mode != SandboxModeUser {
			return SandboxConfig{}, fmt.Errorf("config: key %q: expected %q, got %s",
				"sandbox.mode", SandboxModeUser, showConfigValue(rawMode))
		}
	}
	rawUID, hasUID := block["uid"]
	rawSize, hasSize := block["size"]
	switch {
	case mode == "" && hasUID:
		return SandboxConfig{}, fmt.Errorf("config: key %q is required with %q", "sandbox.mode", "sandbox.uid")
	case mode == "" && hasSize:
		return SandboxConfig{}, fmt.Errorf("config: key %q is required with %q", "sandbox.mode", "sandbox.size")
	case mode == "":
		return SandboxConfig{}, fmt.Errorf("config: key %q is required in the block sandbox: set it to %q, or remove the block",
			"sandbox.mode", SandboxModeUser)
	}
	parsed := SandboxConfig{Mode: SandboxModeUser, UID: defaultSandboxUID, Size: defaultSandboxSize, uidSet: hasUID, sizeSet: hasSize}
	var err error
	if hasUID {
		if parsed.UID, err = sandboxInt("sandbox.uid", rawUID, sandboxIDMin, sandboxIDMax); err != nil {
			return SandboxConfig{}, err
		}
	}
	if hasSize {
		if parsed.Size, err = sandboxInt("sandbox.size", rawSize, 1, sandboxSizeMax); err != nil {
			return SandboxConfig{}, err
		}
	}
	return parsed, nil
}

// sandboxInt checks the key of the block sandbox whose value is value, which
// must lie from minimum to maximum. It accepts an integer of the YAML file
// only: a string or a number with a decimal point is an error.
func sandboxInt(key string, value any, minimum, maximum int64) (uint32, error) {
	n, valid := configInt(value)
	if !valid || n < minimum || n > maximum {
		return 0, fmt.Errorf("config: key %q: expected an integer from %d to %d, got %s",
			key, minimum, maximum, showConfigValue(value))
	}
	return uint32(n), nil //nolint:gosec // at most sandboxIDMax
}

// checkSandboxRange checks that the range holds at least one ID, and that
// each of the size IDs from first lies within the limits and is no ID of the
// process.
func checkSandboxRange(first, size uint32, process processIDs) error {
	last := uint64(first) + uint64(size) - 1
	if size == 0 || first < sandboxIDMin || last > sandboxIDMax {
		return fmt.Errorf("the range of restricted user IDs %s lies outside %d-%d",
			describeUIDRange(first, size), uint64(sandboxIDMin), uint64(sandboxIDMax))
	}
	for _, taken := range []struct {
		kind string
		ids  []uint32
	}{{"user", process.uids}, {"group", process.gids}} {
		for _, id := range taken.ids {
			if uint64(id) >= uint64(first) && uint64(id) <= last {
				return fmt.Errorf("the range of restricted user IDs %s holds %d, a %s ID of the process: each restricted user needs its own ID",
					describeUIDRange(first, size), id, taken.kind)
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
	return nil
}
