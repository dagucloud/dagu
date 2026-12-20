// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// desktopSettings returns the Dagu Desktop settings when the running
// executable is a desktop binary, or when service is set for the desktop
// service, and nil otherwise. Tests replace it.
var desktopSettings = func(service bool) (*desktop.Settings, error) {
	if !service && !desktop.IsDesktopBinary() {
		return nil, nil
	}
	return readDesktopSettings()
}

// readDesktopSettings reads the settings file once per process.
var readDesktopSettings = sync.OnceValues(func() (*desktop.Settings, error) {
	settings, err := desktop.ReadSettings()
	if err != nil {
		return nil, err
	}
	return &settings, nil
})

// DesktopMode holds what a process in desktop mode reads from the Dagu
// Desktop settings for its configuration.
type DesktopMode struct {
	// Service is set in the desktop service, start-all with
	// --lifeline=stdin, which is in desktop mode on any binary.
	Service bool
	// StoreKeyFingerprint is the fingerprint of the store key that Dagu
	// Desktop records for Paths.DataDir, or empty when it records none.
	StoreKeyFingerprint string
	// User is the binding of the desktop user that Dagu Desktop records,
	// read in the desktop service only; nil when it records none.
	User *desktop.UserBinding
}

// WithoutDesktopProfile makes Load resolve as for a binary without the
// desktop-profile marker, whatever binary runs it: it reads no Dagu Desktop
// settings.
func WithoutDesktopProfile() ConfigLoaderOption {
	return func(l *ConfigLoader) {
		l.withoutDesktop = true
	}
}

// desktopProfile is the profile that Dagu Desktop records, as Load applies
// it to a desktop binary or the desktop service run without --dagu-home or
// --config.
type desktopProfile struct {
	// settingsFile is the settings file that records the profile.
	settingsFile string
	// configFile is the absolute config file, which may not exist.
	configFile string
	// paths holds, by paths.* setting, the folders the profile sets.
	paths map[string]string
	// ambient holds, by name, the ignored variables the environment set.
	ambient map[string]string
	// homeDir is the home folder the defaults derive from.
	homeDir string
}

// pathVariable is a variable that sets a paths.* setting.
type pathVariable struct {
	name    string
	setting string
}

const (
	homeVariable = "DAGU_HOME"
	// pathsVariable is what Viper's automatic environment reads for the
	// paths block; when set, it hides every paths.* setting.
	pathsVariable       = "DAGU_PATHS"
	xdgDataHomeVariable = "XDG_DATA_HOME"
	ignoredVariableLine = "%s is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile.\n"
)

// deprecatedPathVariables are the deprecated path variables: the ones that
// loadLegacyEnv reads, and the one that the deprecated key admin_logs_dir
// reads through the automatic environment.
var deprecatedPathVariables = []pathVariable{
	{name: "DAGU__DATA", setting: "paths.data_dir"},
	{name: "DAGU__SUSPEND_FLAGS_DIR", setting: "paths.suspend_flags_dir"},
	{name: "DAGU__ADMIN_LOGS_DIR", setting: "paths.admin_logs_dir"},
	{name: "DAGU__EVENT_STORE_DIR", setting: "paths.event_store_dir"},
	{name: "DAGU_ADMIN_LOGS_DIR", setting: "paths.admin_logs_dir"},
	{name: "DAGU_PROJECTS_DIR", setting: namespacesDirKey},
	{name: "DAGU_PATHS.PROJECTS_DIR", setting: namespacesDirKey},
}

// pathVariables returns the DAGU_* variables of paths.* settings: the bound
// ones, the automatic ones such as DAGU_PATHS.DATA_DIR, and the deprecated
// ones.
func pathVariables() []pathVariable {
	var variables []pathVariable
	for _, setting := range slices.Sorted(maps.Keys(pathSettingValues(PathsConfig{}))) {
		for _, name := range envNames(setting) {
			variables = append(variables, pathVariable{name: name, setting: setting})
		}
	}
	return append(variables, deprecatedPathVariables...)
}

// pathSettingValues returns the value of each paths.* setting in paths.
func pathSettingValues(paths PathsConfig) map[string]string {
	return map[string]string{
		"paths.dags_dir":             paths.DAGsDir,
		"paths.namespaces_dir":       paths.NamespacesDir,
		"paths.alt_dags_dir":         paths.AltDAGsDir,
		"paths.wiki_dir":             paths.WikiDir,
		"paths.docs_dir":             paths.WikiDir,
		"paths.executable":           paths.Executable,
		"paths.log_dir":              paths.LogDir,
		"paths.artifact_dir":         paths.ArtifactDir,
		"paths.dag_state_dir":        paths.DAGStateDir,
		"paths.data_dir":             paths.DataDir,
		"paths.tools_dir":            paths.ToolsDir,
		"paths.suspend_flags_dir":    paths.SuspendFlagsDir,
		"paths.admin_logs_dir":       paths.AdminLogsDir,
		"paths.event_store_dir":      paths.EventStoreDir,
		"paths.base_config":          paths.BaseConfig,
		"paths.calendars_dir":        paths.CalendarsDir,
		"paths.a2a_dir":              paths.A2ADir,
		"paths.dag_runs_dir":         paths.DAGRunsDir,
		"paths.dag_run_work_dir":     paths.DAGRunWorkDir,
		"paths.queue_dir":            paths.QueueDir,
		"paths.proc_dir":             paths.ProcDir,
		"paths.service_registry_dir": paths.ServiceRegistryDir,
		"paths.users_dir":            paths.UsersDir,
		"paths.api_keys_dir":         paths.APIKeysDir,
		"paths.webhooks_dir":         paths.WebhooksDir,
		"paths.contexts_dir":         paths.ContextsDir,
		"paths.remote_nodes_dir":     paths.RemoteNodesDir,
		"paths.workspaces_dir":       paths.WorkspacesDir,
		"paths.views_dir":            paths.ViewsDir,
	}
}

// ProfilePaths returns, by setting, the value of each paths.* setting of
// paths that a desktop profile records: every one that has a value, except
// paths.executable, the deprecated paths.docs_dir, and the folders that
// follow paths.data_dir unless the configuration sets them. Setting one of
// those changes how Dagu reads it, such as where namespaces keep their runs.
// While namespaces are off, which namespaces reports, the folder of
// namespaces is recorded under its old setting, paths.projects_dir.
func ProfilePaths(paths PathsConfig, namespaces bool) map[string]string {
	values := pathSettingValues(paths)
	if !namespaces {
		values[legacyNamespacesDirKey] = values[namespacesDirKey]
		delete(values, namespacesDirKey)
	}
	delete(values, "paths.executable")
	delete(values, "paths.docs_dir")
	for setting, explicit := range map[string]bool{
		"paths.dag_runs_dir":      paths.Explicit.DAGRunsDir,
		"paths.dag_run_work_dir":  paths.Explicit.DAGRunWorkDir,
		"paths.queue_dir":         paths.Explicit.QueueDir,
		"paths.suspend_flags_dir": paths.Explicit.SuspendFlagsDir,
		"paths.proc_dir":          paths.Explicit.ProcDir,
	} {
		if !explicit {
			delete(values, setting)
		}
	}
	maps.DeleteFunc(values, func(_, value string) bool { return value == "" })
	return values
}

// defaultPathSettings returns the paths.* settings that default from the
// folders of a Dagu home. Settings derived from the data folder, such as
// paths.users_dir, follow paths.data_dir.
func defaultPathSettings(paths Paths) map[string]string {
	return map[string]string{
		"paths.dags_dir":        paths.DAGsDir,
		"paths.namespaces_dir":  paths.NamespacesDir,
		"paths.data_dir":        paths.DataDir,
		"paths.log_dir":         paths.LogsDir,
		"paths.artifact_dir":    paths.ArtifactsDir,
		"paths.admin_logs_dir":  paths.AdminLogsDir,
		"paths.event_store_dir": paths.EventStoreDir,
		"paths.base_config":     paths.BaseConfigFile,
		"paths.calendars_dir":   paths.CalendarsDir,
	}
}

// useDesktopProfile selects the desktop profile for a desktop binary, or the
// desktop service on any binary, run without a run profile, --dagu-home, or
// --config whose settings file records one. It removes DAGU_HOME and the
// path variables from the process environment, so neither this process nor
// what it starts reads them, and records the ones that were set.
func (l *ConfigLoader) useDesktopProfile(homeDir string) error {
	if l.run != nil || l.appHomeDir != "" || l.configFile != "" || l.withoutDesktop {
		return nil
	}
	settings, err := desktopSettings(l.desktopService)
	if err != nil {
		return err
	}
	if settings == nil || settings.Profile == nil {
		return nil
	}
	profile := &desktopProfile{
		settingsFile: settings.File,
		configFile:   settings.Profile.ConfigFile,
		paths:        make(map[string]string),
		ambient:      make(map[string]string),
		homeDir:      homeDir,
	}
	known := pathSettingValues(PathsConfig{})
	// The profile records paths.wiki_dir, never its deprecated name, which
	// a wiki_dir of the config file would override.
	delete(known, "paths.docs_dir")
	for setting, path := range settings.Profile.Paths {
		// A profile recorded while namespaces were off, or by an older
		// Dagu, names the folder of namespaces by its old setting.
		if setting == legacyNamespacesDirKey {
			if _, ok := settings.Profile.Paths[namespacesDirKey]; ok {
				continue
			}
			setting = namespacesDirKey
		}
		if _, ok := known[setting]; ok {
			profile.paths[setting] = filepath.Clean(path)
		}
	}
	names := []string{homeVariable, pathsVariable}
	for _, variable := range pathVariables() {
		names = append(names, variable.name)
	}
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			profile.ambient[name] = value
		}
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("unset %s: %w", name, err)
		}
	}
	// The xdg package has read XDG_DATA_HOME already; Load replaces the data
	// home it gives instead.
	if value := os.Getenv(xdgDataHomeVariable); value != "" {
		profile.ambient[xdgDataHomeVariable] = value
	}
	l.desktop = profile
	return nil
}

// desktopMode returns, for a process in desktop mode, what it reads from
// the Dagu Desktop settings for cfg, and nil for any other process.
func (l *ConfigLoader) desktopMode(cfg *Config) (*DesktopMode, error) {
	settings, err := desktopSettings(l.desktopService)
	if err != nil || settings == nil {
		return nil, err
	}
	mode := &DesktopMode{
		Service:             l.desktopService,
		StoreKeyFingerprint: settings.StoreKeyFingerprint(cfg.Paths.DataDir),
	}
	if mode.Service {
		if mode.User, err = settings.DesktopUser(); err != nil {
			return nil, err
		}
	}
	return mode, nil
}

// applyDesktopPaths gives each paths.* setting of the desktop profile its
// folder, over the config file. A flag that sets the setting still wins.
func (l *ConfigLoader) applyDesktopPaths() {
	if l.desktop == nil {
		return
	}
	for setting, path := range l.desktop.paths {
		_, flagged := l.flags[setting]
		if setting == namespacesDirKey {
			_, legacyFlagged := l.flags[legacyNamespacesDirKey]
			flagged = flagged || legacyFlagged
		}
		if !flagged {
			l.v.Set(setting, path)
		}
	}
}

// desktopOverrides reports whether the desktop profile sets setting over
// the deprecated key legacyKey, which only a flag overrides.
func (l *ConfigLoader) desktopOverrides(setting, legacyKey string) bool {
	if l.desktop == nil {
		return false
	}
	_, ok := l.desktop.paths[setting]
	return ok && l.valueSource(legacyKey).Kind != SourceKindFlag
}

// warnIgnoredVariables prints a line to standard error for each variable
// that the desktop profile ignored and that, without the profile, would give
// a paths.* setting or the config file another value than cfg has.
func (l *ConfigLoader) warnIgnoredVariables(cfg *Config) {
	if l.desktop == nil {
		return
	}
	out := l.stderr
	if out == nil {
		out = os.Stderr
	}
	for _, name := range slices.Sorted(maps.Keys(l.desktop.ambient)) {
		if l.disagreesWithDesktop(name, l.desktop.ambient[name], cfg) {
			_, _ = fmt.Fprintf(out, ignoredVariableLine, name)
		}
	}
}

func (l *ConfigLoader) disagreesWithDesktop(name, value string, cfg *Config) bool {
	if name == pathsVariable {
		return true
	}
	resolved := pathSettingValues(cfg.Paths)
	setByVariable := make(map[string]bool)
	for _, variable := range pathVariables() {
		if variable.name == name {
			return fileutil.ResolvePathOrBlank(value) != resolved[variable.setting]
		}
		if _, ok := l.desktop.ambient[variable.name]; ok {
			setByVariable[variable.setting] = true
		}
	}
	ambientConfig, defaults, ok := l.ambientDefaults(name, value)
	if !ok {
		return false
	}
	configFile := cfg.Paths.ConfigFileUsed
	if configFile == "" {
		configFile = cfg.Paths.DefaultConfigFile
	}
	if ambientConfig != "" && ambientConfig != configFile {
		return true
	}
	// The variable gives only the settings that neither the config file,
	// under the setting's name or its deprecated top-level one, nor a path
	// variable sets.
	for setting, path := range defaults {
		inConfig := l.v.InConfig(setting) || l.v.InConfig(strings.TrimPrefix(setting, "paths."))
		if !inConfig && !setByVariable[setting] && path != resolved[setting] {
			return true
		}
	}
	return false
}

// ambientDefaults returns what DAGU_HOME or XDG_DATA_HOME would give without
// the desktop profile: the config file, or empty when the variable does not
// decide it, and the defaults of the paths.* settings it decides. It returns
// false when the variable would not take effect.
func (l *ConfigLoader) ambientDefaults(name, value string) (string, map[string]string, bool) {
	switch name {
	case homeVariable:
		home, err := filepath.Abs(value)
		if err != nil {
			return "", nil, false
		}
		return filepath.Join(home, "config.yaml"), defaultPathSettings(setUnifiedPaths(home)), true
	case xdgDataHomeVariable:
		_, homeSet := l.desktop.ambient[homeVariable]
		if homeSet || fileutil.FileExists(filepath.Join(l.desktop.homeDir, "."+AppSlug)) {
			return "", nil, false
		}
		configHome := filepath.Join(l.desktop.homeDir, ".config")
		configDir := filepath.Join(configHome, AppSlug)
		given := defaultPathSettings(setXDGPaths(XDGConfig{DataHome: value, ConfigHome: configHome}, configDir))
		without := defaultPathSettings(setXDGPaths(XDGConfig{DataHome: defaultDataHome(l.desktop.homeDir), ConfigHome: configHome}, configDir))
		maps.DeleteFunc(given, func(setting, path string) bool { return path == without[setting] })
		return "", given, true
	default:
		return "", nil, false
	}
}
