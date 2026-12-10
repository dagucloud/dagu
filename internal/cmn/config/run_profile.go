// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// runProfileVariable gives a run that a process in desktop mode launches
// the profile of that process. Steps never see it: the base environment
// leaves out variables with its prefix.
const runProfileVariable = "_DAGU_INTERNAL_RUN_PROFILE"

// runProfile is the config file and the folders that a run takes from the
// process that launched it.
type runProfile struct {
	ConfigFile string      `json:"configFile"`
	Paths      PathsConfig `json:"paths"`
}

// launchedRunProfile returns the profile that the launching process passed,
// or nil. A process reads it once; tests replace it.
var launchedRunProfile = sync.OnceValues(readRunProfile)

// readRunProfile reads the profile that the launching process passed, or
// nil, and removes the variable, so nothing this process starts inherits
// it.
func readRunProfile() (*runProfile, error) {
	value, ok := os.LookupEnv(runProfileVariable)
	if !ok {
		return nil, nil
	}
	if err := os.Unsetenv(runProfileVariable); err != nil {
		return nil, fmt.Errorf("unset %s: %w", runProfileVariable, err)
	}
	var profile runProfile
	if err := json.Unmarshal([]byte(value), &profile); err != nil {
		return nil, fmt.Errorf("read the profile of the launching process: %w", err)
	}
	return &profile, nil
}

// RunProfileEnv returns the environment entry that makes a run launched
// with it use the config file and every folder of cfg, whatever the
// settings file, the config file, and the environment hold when it starts.
func RunProfileEnv(cfg *Config) (string, error) {
	profile := runProfile{ConfigFile: cfg.Paths.ConfigFileUsed, Paths: cfg.Paths}
	if profile.ConfigFile == "" {
		profile.ConfigFile = cfg.Paths.DefaultConfigFile
	}
	// The run records the config files that it reads.
	profile.Paths.ConfigFileUsed, profile.Paths.ConfigFilesUsed, profile.Paths.DefaultConfigFile = "", nil, ""
	data, err := json.Marshal(profile)
	if err != nil {
		return "", fmt.Errorf("encode the run profile: %w", err)
	}
	return runProfileVariable + "=" + string(data), nil
}

// useRunProfile selects the profile that the process that launched this
// run passed, which takes precedence over flags, the settings file, the
// config file, and the environment.
func (l *ConfigLoader) useRunProfile() error {
	profile, err := launchedRunProfile()
	if err != nil {
		return err
	}
	l.run = profile
	return nil
}

// applyRunPaths gives cfg every folder of the run profile, including which
// of them the configuration set, so a run uses the folders of the process
// that launched it.
func (l *ConfigLoader) applyRunPaths(cfg *Config) {
	if l.run != nil {
		cfg.Paths = l.run.Paths
	}
}

// profileConfigFile returns the config file that the run profile or the
// desktop profile names, and whether one does.
func (l *ConfigLoader) profileConfigFile() (string, bool) {
	switch {
	case l.run != nil:
		return l.run.ConfigFile, true
	case l.desktop != nil:
		return l.desktop.configFile, true
	default:
		return "", false
	}
}
