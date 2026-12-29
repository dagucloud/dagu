// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image/imagetest"
)

// Each setting of a host comes from the configuration, or else from what a
// person set, or else is the built-in one, and every call reads what a
// person set anew. The defaults stay within the limits, also the built-in
// ones of a sign-in.
func TestHostSettings(t *testing.T) {
	h := Host{Dir: tempDir(t), Configured: HostSettings{MaxDisk: new(int64(10 << 30)), DefaultImage: new("alpine:3.22")}}
	lim, err := h.Limits()
	require.NoError(t, err)
	half, err := defaultMaxMemory()
	require.NoError(t, err)
	assert.Equal(t, Limits{MaxMemory: half, MaxDisk: 10 << 30}, lim)
	assert.True(t, half == leastDefaultMaxMemory || half > leastDefaultMaxMemory && half%(1<<30) == 0, half)

	require.NoError(t, h.SetSettings(HostSettings{
		MaxMemory: new(int64(1 << 30)), MaxCPUs: new(1), KeepUnused: new(time.Hour), DefaultDisk: new(int64(5 << 30)),
	}))
	lim, err = h.Limits()
	require.NoError(t, err)
	assert.Equal(t, Limits{MaxMemory: 1 << 30, MaxCPUs: 1, MaxDisk: 10 << 30, KeepUnused: time.Hour}, lim)
	defaults, err := h.Defaults()
	require.NoError(t, err)
	assert.Equal(t, Defaults{Image: "alpine:3.22", CPUs: 1, Memory: 1 << 30, Disk: 5 << 30}, defaults)
	builtIn, err := h.BuiltInDefaults()
	require.NoError(t, err)
	assert.Equal(t, Defaults{Image: "node:26", CPUs: 1, Memory: 1 << 30, Disk: 20 << 30}, builtIn)

	// A process without the configuration sees what the person set.
	set, err := Host{Dir: h.Dir}.Settings()
	require.NoError(t, err)
	assert.Equal(t, int64(5<<30), *set.DefaultDisk)
}

// A person cannot set what the configuration sets, nor a value that the
// configuration would refuse, such as a size that is no whole number of
// MiB; nothing changes then.
func TestSetSettingsRefuses(t *testing.T) {
	h := Host{Dir: tempDir(t), Configured: HostSettings{MaxCPUs: new(4)}}
	require.NoError(t, h.SetSettings(HostSettings{DefaultCPUs: new(2)}))

	err := h.SetSettings(HostSettings{MaxCPUs: new(8)})
	require.ErrorIs(t, err, ErrSetByConfiguration)
	assert.ErrorContains(t, err, "sandbox.max_cpus")
	for _, set := range []HostSettings{
		{MaxMemory: new(int64(32 << 20))},
		{MaxDisk: new(int64(0))},
		{MaxDisk: new(int64(20<<30 + 100<<20 + 1))},
		{DefaultDisk: new(int64(1))},
		{DefaultMemory: new(int64(64<<20 + 1))},
		{KeepUnused: new(-time.Hour)},
		{DefaultImage: new(" ")},
		{DefaultCPUs: new(0)},
		{DefaultMemory: new(int64(1 << 20))},
	} {
		require.ErrorIs(t, h.SetSettings(set), ErrInvalidSetting)
	}
	assert.EqualError(t, h.SetSettings(HostSettings{MaxMemory: new(int64(32 << 20)), DefaultCPUs: new(0)}),
		"invalid setting: sandbox.max_memory must be at least 64MiB, got 32MiB\nsandbox.default_cpus must be at least 1, got 0")
	assert.EqualError(t, h.SetSettings(HostSettings{DefaultDisk: new(int64(1))}),
		"invalid setting: sandbox.default_disk must be a whole number of MiB, more than 0, got 1 bytes")

	set, err := h.Settings()
	require.NoError(t, err)
	assert.Equal(t, HostSettings{DefaultCPUs: new(2)}, set)
}

// The usage of a host sums the shares of the sandboxes that run, whose
// owners hold them, and the recorded sizes of images, builds, and
// sandboxes.
func TestUsage(t *testing.T) {
	dir := tempDir(t)
	h := Host{Dir: dir}
	img := imagetest.Add(t, h.Images(), "a")
	addBuild(t, dir, "agent", time.Now())
	box := addBox(t, dir, "web", img, 100*mib, time.Now())
	slot, _, err := TryTakeSlot(dir, Share{Dir: box, CPUs: 2, Memory: 1 << 30}, Limits{MaxMemory: 2 << 30}, &Turn{})
	require.NoError(t, err)
	defer func() { _ = slot.Release() }()

	u, err := readHostUsage(t.Context(), h)
	require.NoError(t, err)
	builds, err := clicache.List(filepath.Join(dir, clisDir))
	require.NoError(t, err)
	require.Len(t, builds, 1)
	images := imagetest.Sizes(t, h.Images())[img]
	assert.Equal(t, hostUsage{Memory: 1 << 30, CPUs: 2, Disk: images + builds[0].Size + 100*mib}, u)
}
