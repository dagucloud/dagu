// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/mem"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

// The settings of a host bound its sandboxes together, and give a sandbox
// that Dagu makes what its description leaves out (Spec 117,
// "Configuration"). They bind every Dagu process that shares the folder of
// the host. Each comes from the first of these that sets it: the
// configuration of the process, by a variable or its file; the file
// hostSettingsFile of the folder, which a person sets in the UI; and the
// built-in value. Every call reads the file anew, so that a change needs no
// restart.

const (
	// mib is the unit of the sizes of the settings.
	mib = 1 << 20
	// defaultMaxDisk is the built-in max_disk.
	defaultMaxDisk int64 = 60 << 30
	// leastDefaultMaxMemory is the least built-in max_memory, on a host
	// with little memory.
	leastDefaultMaxMemory int64 = 512 << 20
)

var (
	// ErrSetByConfiguration is the error of SetSettings for a setting that
	// the configuration of the host sets, which comes before the UI.
	ErrSetByConfiguration = errors.New("the configuration of this host sets it, by a variable or its file, which comes before the UI")
	// ErrInvalidSetting is the error of SetSettings for a value that its
	// setting does not take.
	ErrInvalidSetting = errors.New("invalid setting")
)

// Limits bound the sandboxes of a host together.
type Limits struct {
	// MaxMemory is the memory of the sandboxes that run at once, together,
	// in bytes.
	MaxMemory int64
	// MaxCPUs is the CPUs of the sandboxes that run at once, together, or
	// 0 for no limit.
	MaxCPUs int
	// MaxDisk is the space of the images, builds of agent CLIs, and
	// sandboxes of the host, together, in bytes.
	MaxDisk int64
	// KeepUnused is how long a named sandbox that no step and no shell
	// used is kept, or 0 for ever.
	KeepUnused time.Duration
}

// Defaults are what a sandbox that Dagu makes gets for a key that its
// description leaves out. Memory and Disk are in bytes.
type Defaults struct {
	Image  string
	CPUs   int
	Memory int64
	Disk   int64
}

// builtInDefaults are the defaults of a host that sets none.
var builtInDefaults = Defaults{
	Image:  sandbox.DefaultImage,
	CPUs:   sandbox.DefaultCPUs,
	Memory: sandbox.DefaultMemory,
	Disk:   sandbox.DefaultDisk,
}

// HostSettings holds the values of the settings of a host that the
// configuration or a person sets, nil where not set, in the units of Limits
// and Defaults.
type HostSettings struct {
	MaxMemory     *int64         `json:"maxMemory,omitempty"`
	MaxCPUs       *int           `json:"maxCPUs,omitempty"`
	MaxDisk       *int64         `json:"maxDisk,omitempty"`
	KeepUnused    *time.Duration `json:"keepUnused,omitempty"`
	DefaultImage  *string        `json:"defaultImage,omitempty"`
	DefaultCPUs   *int           `json:"defaultCPUs,omitempty"`
	DefaultMemory *int64         `json:"defaultMemory,omitempty"`
	DefaultDisk   *int64         `json:"defaultDisk,omitempty"`
}

// Limits returns the limits of h: each as Configured sets it, or else as a
// person set it with SetSettings, or else the built-in one. It reads what a
// person set on each call.
func (h Host) Limits() (Limits, error) {
	set, err := h.applied()
	if err != nil {
		return Limits{}, err
	}
	return set.limits()
}

// Defaults returns the defaults of h: each as Configured sets it, or else as
// a person set it with SetSettings, or else the built-in one, but CPUs and
// Memory never more than the limits of h allow, so that a sandbox that
// leaves them out starts on the host. It reads what a person set on each
// call.
func (h Host) Defaults() (Defaults, error) {
	set, err := h.applied()
	if err != nil {
		return Defaults{}, err
	}
	lim, err := set.limits()
	if err != nil {
		return Defaults{}, err
	}
	d := Defaults{
		Image:  valueOr(set.DefaultImage, builtInDefaults.Image),
		CPUs:   valueOr(set.DefaultCPUs, builtInDefaults.CPUs),
		Memory: valueOr(set.DefaultMemory, builtInDefaults.Memory),
		Disk:   valueOr(set.DefaultDisk, builtInDefaults.Disk),
	}
	return d.within(lim), nil
}

// BuiltInDefaults returns the built-in defaults within the limits of h: what
// a sandbox gets that must run whatever a person sets, as the one of a
// sign-in.
func (h Host) BuiltInDefaults() (Defaults, error) {
	lim, err := h.Limits()
	if err != nil {
		return Defaults{}, err
	}
	return builtInDefaults.within(lim), nil
}

// Settings returns the settings that a person set for h with SetSettings,
// also those that Configured replaces.
func (h Host) Settings() (HostSettings, error) {
	path := filepath.Join(h.Dir, hostSettingsFile)
	data, err := os.ReadFile(path) //nolint:gosec // in the folder of the sandboxes
	if errors.Is(err, fs.ErrNotExist) {
		return HostSettings{}, nil
	}
	if err != nil {
		return HostSettings{}, err
	}
	var set HostSettings
	if err := json.Unmarshal(data, &set); err != nil {
		return HostSettings{}, fmt.Errorf("read %s: %w", path, err)
	}
	if err := set.check(); err != nil {
		return HostSettings{}, fmt.Errorf("read %s: %w", path, err)
	}
	return set, nil
}

// SetSettings makes set what a person set for h, in place of all that was
// set before, in one file that it replaces at once. The Dagu processes of
// the host apply it to what starts next. It refuses a setting that
// Configured sets with ErrSetByConfiguration, and a value that a setting
// does not take with ErrInvalidSetting.
func (h Host) SetSettings(set HostSettings) error {
	c := h.Configured
	for _, s := range []struct {
		key  string
		both bool
	}{
		{config.SandboxMaxMemoryKey, set.MaxMemory != nil && c.MaxMemory != nil},
		{config.SandboxMaxCPUsKey, set.MaxCPUs != nil && c.MaxCPUs != nil},
		{config.SandboxMaxDiskKey, set.MaxDisk != nil && c.MaxDisk != nil},
		{config.SandboxKeepUnusedKey, set.KeepUnused != nil && c.KeepUnused != nil},
		{config.SandboxDefaultImageKey, set.DefaultImage != nil && c.DefaultImage != nil},
		{config.SandboxDefaultCPUsKey, set.DefaultCPUs != nil && c.DefaultCPUs != nil},
		{config.SandboxDefaultMemoryKey, set.DefaultMemory != nil && c.DefaultMemory != nil},
		{config.SandboxDefaultDiskKey, set.DefaultDisk != nil && c.DefaultDisk != nil},
	} {
		if s.both {
			return fmt.Errorf("%s: %w", s.key, ErrSetByConfiguration)
		}
	}
	if set.DefaultImage != nil {
		set.DefaultImage = new(strings.TrimSpace(*set.DefaultImage))
	}
	if err := set.check(); err != nil {
		return err
	}
	data, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.Dir, dirMode); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(filepath.Join(h.Dir, hostSettingsFile), data, fileMode)
}

// applied returns the settings that apply on h: each as Configured sets
// it, or else as a person set it, and nil where neither does.
func (h Host) applied() (HostSettings, error) {
	set, err := h.Settings()
	if err != nil {
		return HostSettings{}, err
	}
	c := h.Configured
	return HostSettings{
		MaxMemory:     cmp.Or(c.MaxMemory, set.MaxMemory),
		MaxCPUs:       cmp.Or(c.MaxCPUs, set.MaxCPUs),
		MaxDisk:       cmp.Or(c.MaxDisk, set.MaxDisk),
		KeepUnused:    cmp.Or(c.KeepUnused, set.KeepUnused),
		DefaultImage:  cmp.Or(c.DefaultImage, set.DefaultImage),
		DefaultCPUs:   cmp.Or(c.DefaultCPUs, set.DefaultCPUs),
		DefaultMemory: cmp.Or(c.DefaultMemory, set.DefaultMemory),
		DefaultDisk:   cmp.Or(c.DefaultDisk, set.DefaultDisk),
	}, nil
}

// limits returns the limits of s, with the built-in one of each that s
// leaves out.
func (s HostSettings) limits() (Limits, error) {
	lim := Limits{
		MaxCPUs:    valueOr(s.MaxCPUs, 0),
		MaxDisk:    valueOr(s.MaxDisk, defaultMaxDisk),
		KeepUnused: valueOr(s.KeepUnused, 0),
	}
	if s.MaxMemory != nil {
		lim.MaxMemory = *s.MaxMemory
		return lim, nil
	}
	var err error
	lim.MaxMemory, err = defaultMaxMemory()
	return lim, err
}

// check fails with ErrInvalidSetting for a value that its setting does not
// take, as the configuration checks it. A size is a whole number of MiB, as
// the configuration writes one, and the least max_memory is the least
// memory of a sandbox, so that a sandbox whose memory the limit bounds
// starts.
func (s HostSettings) check() error {
	var problems []error
	add := func(key string, err error) {
		if err != nil {
			problems = append(problems, fmt.Errorf("%s %w", key, err))
		}
	}
	if s.MaxMemory != nil {
		add(config.SandboxMaxMemoryKey, checkMemory(*s.MaxMemory))
	}
	if s.MaxCPUs != nil && *s.MaxCPUs < 0 {
		add(config.SandboxMaxCPUsKey, fmt.Errorf("must be 0, for no limit, or more, got %d", *s.MaxCPUs))
	}
	if s.MaxDisk != nil {
		add(config.SandboxMaxDiskKey, checkSize(*s.MaxDisk))
	}
	if s.KeepUnused != nil && *s.KeepUnused < 0 {
		add(config.SandboxKeepUnusedKey, fmt.Errorf("must be 0, for never, or more, got %s", *s.KeepUnused))
	}
	if s.DefaultImage != nil {
		add(config.SandboxDefaultImageKey, sandbox.CheckImage(*s.DefaultImage))
	}
	if s.DefaultCPUs != nil {
		add(config.SandboxDefaultCPUsKey, sandbox.CheckCPUs(int64(*s.DefaultCPUs)))
	}
	if s.DefaultMemory != nil {
		add(config.SandboxDefaultMemoryKey, checkMemory(*s.DefaultMemory))
	}
	if s.DefaultDisk != nil {
		add(config.SandboxDefaultDiskKey, checkSize(*s.DefaultDisk))
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrInvalidSetting, errors.Join(problems...))
}

// checkSize checks bytes of a size: a whole number of MiB, more than 0.
// A Mac starts no disk of another size.
func checkSize(n int64) error {
	if n < 1 || n%mib != 0 {
		return fmt.Errorf("must be a whole number of MiB, more than 0, got %d bytes", n)
	}
	return nil
}

// checkMemory checks bytes of memory: a size of at least the least memory
// of a sandbox.
func checkMemory(n int64) error {
	if err := checkSize(n); err != nil {
		return err
	}
	return sandbox.CheckMemory(n)
}

// within returns d with CPUs and Memory no more than lim allows.
func (d Defaults) within(lim Limits) Defaults {
	d.Memory = min(d.Memory, lim.MaxMemory)
	if lim.MaxCPUs > 0 {
		d.CPUs = min(d.CPUs, lim.MaxCPUs)
	}
	return d
}

// valueOr returns *p, or v when p is nil.
func valueOr[T any](p *T, v T) T {
	if p == nil {
		return v
	}
	return *p
}

// hostMemory is the memory of the host, which a process reads once.
var hostMemory = sync.OnceValues(func() (uint64, error) {
	v, err := mem.VirtualMemory()
	if err != nil {
		return 0, fmt.Errorf("read the memory of the host: %w", err)
	}
	return v.Total, nil
})

// defaultMaxMemory returns the built-in max_memory: half of the memory of
// the host, rounded to the nearest GiB, and at least
// leastDefaultMaxMemory.
func defaultMaxMemory() (int64, error) {
	total, err := hostMemory()
	if err != nil {
		return 0, err
	}
	const gib = 1 << 30
	half := int64(total / 2) //nolint:gosec // half of a uint64 fits an int64
	return max((half+gib/2)/gib*gib, leastDefaultMaxMemory), nil
}

// hostUsage is what the sandboxes of a host take of its limits.
type hostUsage struct {
	// Memory, in bytes, and CPUs are what the sandboxes that run or start
	// hold.
	Memory int64
	CPUs   int
	// Disk is the space of the images, builds of agent CLIs, and sandboxes
	// of the host, in bytes, as Dagu last measured them.
	Disk int64
}

// readHostUsage returns what the sandboxes of h take of its limits, from
// the sizes that Dagu recorded. It measures no folder: a sandbox that Dagu
// has not measured yet counts nothing.
func readHostUsage(ctx context.Context, h Host) (hostUsage, error) {
	if _, err := os.Stat(h.Dir); errors.Is(err, fs.ErrNotExist) {
		return hostUsage{}, nil
	} else if err != nil {
		return hostUsage{}, err
	}
	running, err := runningShares(ctx, h.Dir)
	if err != nil {
		return hostUsage{}, err
	}
	held := sum(running)
	disk, err := recordedDisk(h)
	if err != nil {
		return hostUsage{}, err
	}
	return hostUsage{Memory: held.Memory, CPUs: held.CPUs, Disk: disk}, nil
}

// recordedDisk returns the space of the images, builds of agent CLIs, and
// sandboxes of h, from the sizes that Dagu recorded.
func recordedDisk(h Host) (int64, error) {
	lim, err := h.Limits()
	if err != nil {
		return 0, err
	}
	images, err := image.Open(filepath.Join(h.Dir, imagesDir), lim.MaxDisk)
	if err != nil {
		return 0, err
	}
	stored, err := images.List()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, img := range stored {
		total += img.Size
	}
	builds, err := clicache.List(filepath.Join(h.Dir, clisDir))
	if err != nil {
		return 0, err
	}
	for _, b := range builds {
		total += b.Size
	}
	for _, group := range []string{namedDir, runsDir} {
		boxes, err := boxesIn(filepath.Join(h.Dir, group))
		if err != nil {
			return 0, err
		}
		for _, dir := range boxes {
			size, err := readSize(filepath.Join(dir, sizeFile))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return 0, err
			}
			total += size
		}
	}
	return total, nil
}
