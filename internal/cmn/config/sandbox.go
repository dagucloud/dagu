// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
)

// Spec 103, "The restricted user". The block sandbox has a closed schema. An unknown
// key, a value of the wrong type, a value out of the range, mode: user without
// both IDs, mode: off with an ID, or an ID without a mode stops Dagu at start.
// The error names the key, the expected range and the value. The block is file
// only: no environment variable sets it or a key of it.

// Limits of sandbox.uid and sandbox.gid.
const (
	sandboxIDMin = 1
	sandboxIDMax = 4294967294
)

// SandboxConfig is the block sandbox after the checks.
type SandboxConfig struct {
	// Mode is how an untrusted step runs. It is empty when the file sets no
	// mode: an untrusted step then fails before it starts.
	Mode SandboxMode
	// UID and GID are the user ID and the group ID of the restricted user of
	// the mode user.
	UID uint32
	GID uint32
}

// SandboxMode is a value of the key sandbox.mode.
type SandboxMode string

// Values of the key sandbox.mode.
const (
	// SandboxModeUser runs an untrusted step as the restricted user.
	SandboxModeUser SandboxMode = "user"
	// SandboxModeOff runs an untrusted step as the user that runs Dagu.
	SandboxModeOff SandboxMode = "off"
)

// SandboxKeyDocs lists each key of the block with its default, in the order
// of the printed configuration.
var SandboxKeyDocs = []SandboxKeyDoc{
	{"mode", "none"},
	{"uid", "none"},
	{"gid", "none"},
}

// SandboxKeyDoc documents one key of the block sandbox.
type SandboxKeyDoc struct {
	Key     string
	Default string
}

// parseSandboxConfig checks the raw block and returns the typed configuration.
// raw is the value of the key sandbox, or nil when the file has none. uid and
// gid are the real and effective IDs of the process, which the restricted user
// must not have.
func parseSandboxConfig(raw any, processUIDs, processGIDs []int) (SandboxConfig, error) {
	if raw == nil {
		return SandboxConfig{}, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return SandboxConfig{}, fmt.Errorf("config: key %q: expected an object with the keys mode, uid and gid, got %s",
			"sandbox", showConfigValue(raw))
	}
	for _, key := range sortedMapKeys(block) {
		if key != "uid" && key != "gid" && key != "mode" {
			return SandboxConfig{}, fmt.Errorf("config: unknown key %q in the block sandbox; valid keys are gid, mode, uid",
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
	rawGID, hasGID := block["gid"]
	idKeys := sandboxIDKeys(hasUID, hasGID)
	switch {
	case mode == "" && idKeys != "":
		return SandboxConfig{}, fmt.Errorf("config: key %q is required with %s", "sandbox.mode", idKeys)
	case mode == "":
		return SandboxConfig{}, nil
	case mode == SandboxModeOff && idKeys != "":
		return SandboxConfig{}, fmt.Errorf("config: key %q is %q with %s: the mode off has no restricted user",
			"sandbox.mode", SandboxModeOff, idKeys)
	case mode == SandboxModeOff:
		return SandboxConfig{Mode: SandboxModeOff}, nil
	case !hasUID:
		return SandboxConfig{}, fmt.Errorf("config: key %q is required when %q is %q", "sandbox.uid", "sandbox.mode", SandboxModeUser)
	case !hasGID:
		return SandboxConfig{}, fmt.Errorf("config: key %q is required when %q is %q", "sandbox.gid", "sandbox.mode", SandboxModeUser)
	}
	uid, err := sandboxID("sandbox.uid", rawUID, processUIDs, "user")
	if err != nil {
		return SandboxConfig{}, err
	}
	gid, err := sandboxID("sandbox.gid", rawGID, processGIDs, "group")
	if err != nil {
		return SandboxConfig{}, err
	}
	return SandboxConfig{Mode: SandboxModeUser, UID: uid, GID: gid}, nil
}

// sandboxIDKeys names the ID keys that the block sets, or returns "" when it
// sets none.
func sandboxIDKeys(hasUID, hasGID bool) string {
	switch {
	case hasUID && hasGID:
		return `"sandbox.uid" and "sandbox.gid"`
	case hasUID:
		return `"sandbox.uid"`
	case hasGID:
		return `"sandbox.gid"`
	}
	return ""
}

// sandboxID checks one ID. It accepts an integer of the YAML file only: a
// string or a number with a decimal point is an error.
func sandboxID(key string, value any, processIDs []int, kind string) (uint32, error) {
	id, valid := configInt(value)
	if !valid || id < sandboxIDMin || id > sandboxIDMax {
		return 0, fmt.Errorf("config: key %q: expected an integer from %d to %d, got %s",
			key, int64(sandboxIDMin), int64(sandboxIDMax), showConfigValue(value))
	}
	for _, processID := range processIDs {
		if processID >= 0 && int64(processID) == id {
			return 0, fmt.Errorf("config: key %q is set to %d, which is the %s ID of the process: the restricted user needs its own ID",
				key, id, kind)
		}
	}
	return uint32(id), nil
}

// loadSandboxConfig reads the block sandbox of the file.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	parsed, err := parseSandboxConfig(l.v.Get("sandbox"),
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
