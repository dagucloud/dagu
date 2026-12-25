// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// sandboxSwitchKey is the undocumented key that turns sandboxed steps on.
const sandboxSwitchKey = "experimental_sandbox"

// The defaults of the limits of Spec 117, "Configuration".
const (
	defaultSandboxMaxRunning = 4
	defaultSandboxMaxMemory  = "8GiB"
	defaultSandboxMaxDisk    = "60GiB"
	defaultSandboxKeepUnused = "336h"
)

// SandboxConfig holds the limits of the sandboxes of this host (Spec 117,
// "Configuration").
type SandboxConfig struct {
	// MaxRunning is sandbox.max_running: the most sandboxes that run at
	// once on the host.
	MaxRunning int
	// MaxMemory is sandbox.max_memory in bytes: the most memory that one
	// sandbox can have.
	MaxMemory int64
	// MaxDisk is sandbox.max_disk in bytes: the space for every image,
	// build of an agent CLI, and sandbox of the host together.
	MaxDisk int64
	// KeepUnused is sandbox.keep_unused: how long a named sandbox, an
	// image, or a build of an agent CLI that no step uses is kept.
	KeepUnused time.Duration
	// DenyNetwork holds the entries of sandbox.deny_network, the
	// destinations that no sandbox reaches.
	DenyNetwork []string
}

// loadSandboxConfig reads the keys of the block sandbox.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	maxRunning := l.v.GetInt("sandbox.max_running")
	if maxRunning < 1 {
		return fmt.Errorf("sandbox.max_running must be at least 1, got %s", l.v.GetString("sandbox.max_running"))
	}
	maxMemory, err := sandbox.ParseSize(strings.TrimSpace(l.v.GetString("sandbox.max_memory")))
	if err != nil {
		return fmt.Errorf("sandbox.max_memory %w", err)
	}
	maxDisk, err := sandbox.ParseSize(strings.TrimSpace(l.v.GetString("sandbox.max_disk")))
	if err != nil {
		return fmt.Errorf("sandbox.max_disk %w", err)
	}
	keepText := strings.TrimSpace(l.v.GetString("sandbox.keep_unused"))
	keepUnused, err := time.ParseDuration(keepText)
	if err != nil || keepUnused <= 0 {
		return fmt.Errorf("sandbox.keep_unused must be a positive duration, such as 336h, got %s", keepText)
	}
	deny := parseStringList(l.v.Get("sandbox.deny_network"))
	for _, entry := range deny {
		// An entry without a port means every port.
		if _, err := sandbox.ParseDestination(entry, 0); err != nil {
			return fmt.Errorf("sandbox.deny_network entry %q: %w", entry, err)
		}
	}
	cfg.Sandbox = SandboxConfig{MaxRunning: maxRunning, MaxMemory: maxMemory, MaxDisk: maxDisk, KeepUnused: keepUnused, DenyNetwork: deny}
	return nil
}
