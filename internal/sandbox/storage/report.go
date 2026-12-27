// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"runtime"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// SettingsReport tells the settings of a host as a person sees them (Spec
// 117, "Settings of a Host"), in the units of Limits and Defaults. A
// MaxCPUs or KeepUnused of 0 is none.
type SettingsReport struct {
	MaxMemory     Limit[int64]
	MaxCPUs       Limit[int]
	MaxDisk       Limit[int64]
	KeepUnused    Setting[time.Duration]
	DefaultImage  Setting[string]
	DefaultCPUs   Setting[int]
	DefaultMemory Setting[int64]
	DefaultDisk   Setting[int64]
}

// Setting is a setting of a host: the value that applies, the built-in
// one, and where the value comes from. A default of a sandbox is the value
// as its source sets it: a sandbox gets no more than the limits allow.
type Setting[T any] struct {
	Value   T
	BuiltIn T
	Source  SettingSource
}

// Limit is a limit of all sandboxes of a host together, with what they use
// of it now and what the host has.
type Limit[T any] struct {
	Setting[T]
	Used  T
	Total T
}

// SettingSource is where the value of a setting of a host comes from.
type SettingSource struct {
	Kind SourceKind
	// Name is the variable or the config file that sets the value, and
	// empty for the UI and the built-in value.
	Name string
}

// SourceKind is the kind of place that a setting of a host comes from.
type SourceKind string

// The places of the settings of a host, the first that sets a value
// first.
const (
	SourceEnv     SourceKind = "env"
	SourceFile    SourceKind = "file"
	SourceUI      SourceKind = "ui"
	SourceDefault SourceKind = "default"
)

// ReportSettings returns the settings of h. sources tells, by config key,
// where the configuration of this process found each value that
// h.Configured sets, as config.Config.Sources does.
func ReportSettings(ctx context.Context, h Host, sources map[string]config.ValueSource) (SettingsReport, error) {
	set, err := h.applied()
	if err != nil {
		return SettingsReport{}, err
	}
	lim, err := set.limits()
	if err != nil {
		return SettingsReport{}, err
	}
	builtIn, err := HostSettings{}.limits()
	if err != nil {
		return SettingsReport{}, err
	}
	use, err := readHostUsage(ctx, h)
	if err != nil {
		return SettingsReport{}, err
	}
	memory, err := hostMemory()
	if err != nil {
		return SettingsReport{}, err
	}
	disk, err := fileutil.FileSystemSize(h.Dir)
	if err != nil {
		return SettingsReport{}, err
	}
	c := h.Configured
	source := func(key string, configured, applied bool) SettingSource {
		switch {
		case configured:
			from := sources[key]
			if from.Kind == config.SourceKindEnv {
				return SettingSource{Kind: SourceEnv, Name: from.Name}
			}
			return SettingSource{Kind: SourceFile, Name: from.Name}
		case applied:
			return SettingSource{Kind: SourceUI}
		}
		return SettingSource{Kind: SourceDefault}
	}
	return SettingsReport{
		MaxMemory: Limit[int64]{
			Setting: Setting[int64]{lim.MaxMemory, builtIn.MaxMemory, source(config.SandboxMaxMemoryKey, c.MaxMemory != nil, set.MaxMemory != nil)},
			Used:    use.Memory,
			Total:   int64(memory), //nolint:gosec // the memory of a host fits an int64
		},
		MaxCPUs: Limit[int]{
			Setting: Setting[int]{lim.MaxCPUs, builtIn.MaxCPUs, source(config.SandboxMaxCPUsKey, c.MaxCPUs != nil, set.MaxCPUs != nil)},
			Used:    use.CPUs,
			Total:   runtime.NumCPU(),
		},
		MaxDisk: Limit[int64]{
			Setting: Setting[int64]{lim.MaxDisk, builtIn.MaxDisk, source(config.SandboxMaxDiskKey, c.MaxDisk != nil, set.MaxDisk != nil)},
			Used:    use.Disk,
			Total:   int64(disk), //nolint:gosec // the size of a disk fits an int64
		},
		KeepUnused: Setting[time.Duration]{lim.KeepUnused, builtIn.KeepUnused, source(config.SandboxKeepUnusedKey, c.KeepUnused != nil, set.KeepUnused != nil)},
		DefaultImage: Setting[string]{
			valueOr(set.DefaultImage, builtInDefaults.Image), builtInDefaults.Image,
			source(config.SandboxDefaultImageKey, c.DefaultImage != nil, set.DefaultImage != nil),
		},
		DefaultCPUs: Setting[int]{
			valueOr(set.DefaultCPUs, builtInDefaults.CPUs), builtInDefaults.CPUs,
			source(config.SandboxDefaultCPUsKey, c.DefaultCPUs != nil, set.DefaultCPUs != nil),
		},
		DefaultMemory: Setting[int64]{
			valueOr(set.DefaultMemory, builtInDefaults.Memory), builtInDefaults.Memory,
			source(config.SandboxDefaultMemoryKey, c.DefaultMemory != nil, set.DefaultMemory != nil),
		},
		DefaultDisk: Setting[int64]{
			valueOr(set.DefaultDisk, builtInDefaults.Disk), builtInDefaults.Disk,
			source(config.SandboxDefaultDiskKey, c.DefaultDisk != nil, set.DefaultDisk != nil),
		},
	}, nil
}
