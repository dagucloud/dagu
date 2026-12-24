// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// sandboxSwitchKey is the undocumented key that turns sandboxed steps on.
const sandboxSwitchKey = "experimental_sandbox"

// The defaults of the limits of Spec 117, "Configuration".
const (
	defaultSandboxMaxMemory = "8GiB"
	defaultSandboxMaxDisk   = "60GiB"
)

// SandboxConfig holds the limits of the sandboxes of this host (Spec 117,
// "Configuration").
type SandboxConfig struct {
	// MaxMemory is sandbox.max_memory in bytes: the most memory that one
	// sandbox can have.
	MaxMemory int64
	// MaxDisk is sandbox.max_disk in bytes: the space for every image and
	// sandbox of the host together.
	MaxDisk int64
	// DenyNetwork holds the entries of sandbox.deny_network, the
	// destinations that no sandbox reaches.
	DenyNetwork []string
}

// loadSandboxConfig reads the keys of the block sandbox.
func (l *ConfigLoader) loadSandboxConfig(cfg *Config) error {
	maxMemory, err := sandbox.ParseSize(strings.TrimSpace(l.v.GetString("sandbox.max_memory")))
	if err != nil {
		return fmt.Errorf("sandbox.max_memory %w", err)
	}
	maxDisk, err := sandbox.ParseSize(strings.TrimSpace(l.v.GetString("sandbox.max_disk")))
	if err != nil {
		return fmt.Errorf("sandbox.max_disk %w", err)
	}
	deny := parseStringList(l.v.Get("sandbox.deny_network"))
	for _, entry := range deny {
		// An entry without a port means every port.
		if _, err := sandbox.ParseDestination(entry, 0); err != nil {
			return fmt.Errorf("sandbox.deny_network entry %q: %w", entry, err)
		}
	}
	cfg.Sandbox = SandboxConfig{MaxMemory: maxMemory, MaxDisk: maxDisk, DenyNetwork: deny}
	return nil
}
