// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoad_RunProfile shows a run taking the config file and every folder
// of the process that launched it, including which folders the
// configuration set, while the settings file, the config file, and the
// environment changed after the launch. The run keeps the variable from
// what it starts.
func TestLoad_RunProfile(t *testing.T) {
	home := isolateHome(t)
	configFile := writeConfig(t, filepath.Join(home, "config.yaml"),
		fmt.Sprintf("paths:\n  log_dir: %s\n", filepath.Join(home, "logs")))
	useDesktopProfile(t, &desktop.Profile{
		ConfigFile: configFile,
		Paths:      map[string]string{"paths.data_dir": filepath.Join(home, "data")},
	})
	launching, _, _ := loadDesktop(t, viper.New())
	require.True(t, launching.Paths.Explicit.LogDir)
	entry, err := RunProfileEnv(launching)
	require.NoError(t, err)

	writeConfig(t, configFile, fmt.Sprintf("paths:\n  dag_runs_dir: %s\n", filepath.Join(home, "moved-runs")))
	useDesktopProfile(t, &desktop.Profile{
		ConfigFile: filepath.Join(home, "moved.yaml"),
		Paths:      map[string]string{"paths.data_dir": filepath.Join(home, "moved-data")},
	})
	t.Setenv("DAGU_DAGS_DIR", filepath.Join(home, "moved-dags"))
	name, value, _ := strings.Cut(entry, "=")
	t.Setenv(name, value)
	readRunProfileOnLoad(t)

	run, _, stderr := loadDesktop(t, viper.New(), WithConfigFile(configFile))

	assert.Empty(t, stderr)
	assert.Equal(t, launching.Paths, run.Paths)
	_, ok := os.LookupEnv(name)
	assert.False(t, ok, "the process removes the variable")
	_, ok = envValue(run.Core.BaseEnv.AsSlice(), name)
	assert.False(t, ok, "steps do not see the variable")
}

// readRunProfileOnLoad makes Load read the run profile from the
// environment, as a process does once.
func readRunProfileOnLoad(t *testing.T) {
	t.Helper()
	previous := launchedRunProfile
	launchedRunProfile = readRunProfile
	t.Cleanup(func() { launchedRunProfile = previous })
}
