// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// The keys of the settings of the sandboxes of a host (Spec 117,
// "Configuration"), which Config.Sources reports.
const (
	SandboxMaxMemoryKey     = "sandbox.max_memory"
	SandboxMaxCPUsKey       = "sandbox.max_cpus"
	SandboxMaxDiskKey       = "sandbox.max_disk"
	SandboxKeepUnusedKey    = "sandbox.keep_unused"
	SandboxDefaultImageKey  = "sandbox.default_image"
	SandboxDefaultCPUsKey   = "sandbox.default_cpus"
	SandboxDefaultMemoryKey = "sandbox.default_memory"
	SandboxDefaultDiskKey   = "sandbox.default_disk"
)

// sandboxSettingKeys are the keys of the settings of sandboxes.
var sandboxSettingKeys = []string{
	SandboxMaxMemoryKey, SandboxMaxCPUsKey, SandboxMaxDiskKey, SandboxKeepUnusedKey,
	SandboxDefaultImageKey, SandboxDefaultCPUsKey, SandboxDefaultMemoryKey, SandboxDefaultDiskKey,
}

// SandboxConfig holds the settings of the sandboxes of this host (Spec 117,
// "Configuration"). A setting is nil where the configuration does not set
// it, and then comes from the UI or is the built-in one.
type SandboxConfig struct {
	// MaxMemory is sandbox.max_memory in bytes: the memory of the
	// sandboxes that run at once, together.
	MaxMemory *int64
	// MaxCPUs is sandbox.max_cpus: the CPUs of the sandboxes that run at
	// once, together, or 0 for no limit.
	MaxCPUs *int
	// MaxDisk is sandbox.max_disk in bytes: the space for every image,
	// build of an agent CLI, and sandbox of the host together.
	MaxDisk *int64
	// KeepUnused is sandbox.keep_unused: how long a named sandbox that no
	// step and no shell used is kept, or 0 for ever.
	KeepUnused *time.Duration
	// DefaultImage, DefaultCPUs, DefaultMemory in bytes, and DefaultDisk in
	// bytes are sandbox.default_image and the others: what a sandbox that
	// Dagu makes gets for a key that its description leaves out.
	DefaultImage  *string
	DefaultCPUs   *int
	DefaultMemory *int64
	DefaultDisk   *int64
	// DenyNetwork holds the entries of sandbox.deny_network, the
	// destinations that no sandbox reaches.
	DenyNetwork []string
}

// loadSandboxConfig reads the keys of the block sandbox.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	sb := SandboxConfig{DenyNetwork: parseStringList(l.v.Get("sandbox.deny_network"))}
	for _, entry := range sb.DenyNetwork {
		// An entry without a port means every port.
		if _, err := sandbox.ParseDestination(entry, 0); err != nil {
			return fmt.Errorf("sandbox.deny_network entry %q: %w", entry, err)
		}
	}
	var err error
	if sb.MaxMemory, err = sandboxSetting(l, SandboxMaxMemoryKey, parseSandboxMemory); err != nil {
		return err
	}
	if sb.MaxCPUs, err = sandboxSetting(l, SandboxMaxCPUsKey, parseSandboxMaxCPUs); err != nil {
		return err
	}
	if sb.MaxDisk, err = sandboxSetting(l, SandboxMaxDiskKey, sandbox.ParseSize); err != nil {
		return err
	}
	if sb.KeepUnused, err = sandboxSetting(l, SandboxKeepUnusedKey, parseSandboxKeepUnused); err != nil {
		return err
	}
	if sb.DefaultImage, err = sandboxSetting(l, SandboxDefaultImageKey, parseSandboxImage); err != nil {
		return err
	}
	if sb.DefaultCPUs, err = sandboxSetting(l, SandboxDefaultCPUsKey, parseSandboxCPUs); err != nil {
		return err
	}
	if sb.DefaultMemory, err = sandboxSetting(l, SandboxDefaultMemoryKey, parseSandboxMemory); err != nil {
		return err
	}
	if sb.DefaultDisk, err = sandboxSetting(l, SandboxDefaultDiskKey, sandbox.ParseSize); err != nil {
		return err
	}
	cfg.Sandbox = sb
	return nil
}

// sandboxSetting returns the value of key with parse, or nil when neither
// a variable nor the file sets it.
func sandboxSetting[T any](l *ConfigLoader, key string, parse func(string) (T, error)) (*T, error) {
	if !l.setBySource(key) {
		return nil, nil
	}
	value, err := parse(strings.TrimSpace(l.v.GetString(key)))
	if err != nil {
		return nil, fmt.Errorf("%s %w", key, err)
	}
	return &value, nil
}

func parseSandboxMemory(text string) (int64, error) {
	memory, err := sandbox.ParseSize(text)
	if err != nil {
		return 0, err
	}
	return memory, sandbox.CheckMemory(memory)
}

func parseSandboxMaxCPUs(text string) (int, error) {
	cpus, err := strconv.Atoi(text)
	if err != nil || cpus < 0 {
		return 0, fmt.Errorf("must be a whole number, or 0 for no limit, got %s", text)
	}
	return cpus, nil
}

func parseSandboxCPUs(text string) (int, error) {
	cpus, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("must be a whole number, got %s", text)
	}
	if err := sandbox.CheckCPUs(cpus); err != nil {
		return 0, err
	}
	return int(cpus), nil
}

func parseSandboxKeepUnused(text string) (time.Duration, error) {
	if text == "0" {
		return 0, nil
	}
	keep, err := stringutil.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("must be a duration, such as 14d, or 0 for never, got %s", text)
	}
	return keep, nil
}

func parseSandboxImage(text string) (string, error) {
	return text, sandbox.CheckImage(text)
}
