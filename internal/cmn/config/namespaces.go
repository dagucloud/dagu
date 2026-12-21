// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// namespacesSwitchKey is the undocumented key that turns namespaces on.
const namespacesSwitchKey = "experimental_namespaces"

// Namespace layout with namespaces on:
//
//	<namespaces_dir>/<name>/          DAG directory (paths.dags_dir for default)
//	  base.yaml                     base config (paths.base_config for default)
//	<data_dir>/namespaces/<name>/     state directory
//	  logs/ artifacts/ runs/        unless the matching path is set
//	  settings/                     secrets, profiles, routes, policies, ...
//	  state/                        the namespace's other stores, among them:
//	    dag-run-work/               unless paths.dag_run_work_dir is set
//	    events/                     whatever paths.event_store_dir says
//	    dag-state/ queue/ proc/ suspend/ views/
//	  library/                      the library DAGs that run in the namespace:
//	    logs/ artifacts/ runs/ state/   laid out as the namespace's own
//	<log_dir>/.namespaces/<name>/     when paths.log_dir is set; likewise for
//	                                artifact_dir, dag_runs_dir, dag_run_work_dir
//	<log_dir>/.namespaces/<name>.library/   the library DAGs' logs then
const (
	defaultNamespaceName       = "default"
	namespaceStatesDirName     = "namespaces"
	setApartNamespacesDirName  = ".namespaces"
	namespaceLogsDirName       = "logs"
	namespaceArtifactsDirName  = "artifacts"
	namespaceRunsDirName       = "runs"
	namespaceSettingsDirName   = "settings"
	namespaceOtherStateDirName = "state"
	namespaceRunWorkDirName    = "dag-run-work"
	namespaceEventsDirName     = "events"
	namespaceDAGStateDirName   = "dag-state"
	namespaceQueueDirName      = "queue"
	namespaceProcDirName       = "proc"
	namespaceSuspendDirName    = "suspend"
	namespaceViewsDirName      = "views"
	namespaceWebhooksDirName   = "webhooks"
	namespaceLibraryDirName    = "library"
	// setApartLibrarySuffix names a namespace's library directory under a
	// path set apart. A namespace name has no ".", so no namespace takes it.
	setApartLibrarySuffix = ".library"
	// namespaceBaseConfigFileName is a file of the DAG directory, not a DAG.
	namespaceBaseConfigFileName = "base.yaml"
	// namespaceA2ADirName is the folder of the DAG directory that holds the
	// namespace's A2A publishing files, not DAGs.
	namespaceA2ADirName = "a2a"
)

// NamespacePaths holds the directories of one namespace.
type NamespacePaths struct {
	// DAGsDir holds the namespace's DAG files, base config, and wiki.
	DAGsDir string
	// StateDir holds the namespace's state.
	StateDir      string
	LogDir        string
	ArtifactDir   string
	DAGRunsDir    string
	DAGRunWorkDir string
	// EventStoreDir holds the namespace's run events.
	EventStoreDir string
	// SettingsDir holds the stores of the namespace's settings, such as its
	// secrets and profiles, each in a directory of its own.
	SettingsDir string
	// OtherStateDir holds the namespace's stores that no other field places,
	// each in a directory of its own.
	OtherStateDir   string
	DAGStateDir     string
	QueueDir        string
	ProcDir         string
	SuspendFlagsDir string
	// LegacySuspendFlagsDir is where an older version kept suspend flags.
	// It is empty while namespaces are on.
	LegacySuspendFlagsDir string
	ViewsDir              string
	// WebhooksDir holds the namespace's DAG webhooks.
	WebhooksDir string
	// RecordDirs lists the state directories that record the namespace's ID
	// and name: StateDir, then each directory above that a set path places
	// outside it. It is empty while namespaces are off.
	RecordDirs []string
}

// NamespacePaths returns the directories of the namespace called name, spelled
// as the registry stores it. While namespaces are off, only the default
// namespace exists; its directories are the ones v2 uses, and its state
// directory is paths.data_dir.
func (c *Config) NamespacePaths(name string) (NamespacePaths, error) {
	isDefault := strings.EqualFold(name, defaultNamespaceName)
	if !c.NamespacesEnabled {
		if !isDefault {
			return NamespacePaths{}, fmt.Errorf("namespace %q: namespaces are off", name)
		}
		return NamespacePaths{
			DAGsDir:               c.Paths.DAGsDir,
			StateDir:              c.Paths.DataDir,
			LogDir:                c.Paths.LogDir,
			ArtifactDir:           c.Paths.ArtifactDir,
			DAGRunsDir:            c.Paths.DAGRunsDir,
			DAGRunWorkDir:         c.Paths.DAGRunWorkDir,
			EventStoreDir:         c.Paths.EventStoreDir,
			SettingsDir:           c.Paths.DataDir,
			OtherStateDir:         c.Paths.DataDir,
			DAGStateDir:           c.Paths.DAGStateDir,
			QueueDir:              c.Paths.QueueDir,
			ProcDir:               c.Paths.ProcDir,
			SuspendFlagsDir:       c.Paths.SuspendFlagsDir,
			LegacySuspendFlagsDir: c.Paths.SuspendFlagsDirLegacy,
			ViewsDir:              c.Paths.ViewsDir,
			WebhooksDir:           c.Paths.WebhooksDir,
		}, nil
	}

	name, err := namespaceDirName(name)
	if err != nil {
		return NamespacePaths{}, err
	}
	dagsDir := c.Paths.DAGsDir
	if !isDefault {
		dagsDir = filepath.Join(c.Paths.NamespacesDir, name)
	}

	stateDir := filepath.Join(c.Paths.DataDir, namespaceStatesDirName, name)
	paths := c.statePaths(stateDir, name)
	paths.DAGsDir = dagsDir
	paths.RecordDirs = []string{stateDir}
	// The library directories set apart are the namespace's too, so each
	// records the namespace as well.
	for _, setApart := range []string{name, name + setApartLibrarySuffix} {
		for _, dir := range c.setApartDirs(setApart) {
			if !slices.Contains(paths.RecordDirs, dir) {
				paths.RecordDirs = append(paths.RecordDirs, dir)
			}
		}
	}
	return paths, nil
}

// LibraryPaths returns the directories where the namespace called name keeps
// the runs, logs, artifacts, queues, and DAG state of the library DAGs it
// runs: library/ in its state directory, and .namespaces/<name>.library/ under
// each path set apart. DAGsDir, SettingsDir, WebhooksDir, and EventStoreDir
// are the namespace's, and RecordDirs is empty. It fails while namespaces are
// off.
func (c *Config) LibraryPaths(name string) (NamespacePaths, error) {
	if !c.NamespacesEnabled {
		return NamespacePaths{}, fmt.Errorf("namespace %q: namespaces are off", name)
	}
	namespace, err := c.NamespacePaths(name)
	if err != nil {
		return NamespacePaths{}, err
	}
	name, _ = namespaceDirName(name)
	paths := c.statePaths(filepath.Join(namespace.StateDir, namespaceLibraryDirName), name+setApartLibrarySuffix)
	paths.DAGsDir = namespace.DAGsDir
	paths.SettingsDir = namespace.SettingsDir
	paths.WebhooksDir = namespace.WebhooksDir
	paths.EventStoreDir = namespace.EventStoreDir
	return paths, nil
}

// statePaths lays out the stores of a namespace's state directory stateDir.
// A path that the configuration sets apart goes to <root>/.namespaces/<setApart>
// instead.
func (c *Config) statePaths(stateDir, setApart string) NamespacePaths {
	otherDir := filepath.Join(stateDir, namespaceOtherStateDirName)
	// The paths settings that place these stores only tell migration where
	// v2 kept their data.
	paths := NamespacePaths{
		StateDir:        stateDir,
		EventStoreDir:   filepath.Join(otherDir, namespaceEventsDirName),
		SettingsDir:     filepath.Join(stateDir, namespaceSettingsDirName),
		OtherStateDir:   otherDir,
		DAGStateDir:     filepath.Join(otherDir, namespaceDAGStateDirName),
		QueueDir:        filepath.Join(otherDir, namespaceQueueDirName),
		ProcDir:         filepath.Join(otherDir, namespaceProcDirName),
		SuspendFlagsDir: filepath.Join(otherDir, namespaceSuspendDirName),
		ViewsDir:        filepath.Join(otherDir, namespaceViewsDirName),
		WebhooksDir:     filepath.Join(stateDir, namespaceSettingsDirName, namespaceWebhooksDirName),
	}
	place := func(explicit bool, root, inState string) string {
		if !explicit {
			return inState
		}
		return filepath.Join(root, setApartNamespacesDirName, setApart)
	}
	explicit := c.Paths.Explicit
	paths.LogDir = place(explicit.LogDir, c.Paths.LogDir,
		filepath.Join(stateDir, namespaceLogsDirName))
	paths.ArtifactDir = place(explicit.ArtifactDir, c.Paths.ArtifactDir,
		filepath.Join(stateDir, namespaceArtifactsDirName))
	paths.DAGRunsDir = place(explicit.DAGRunsDir, c.Paths.DAGRunsDir,
		filepath.Join(stateDir, namespaceRunsDirName))
	paths.DAGRunWorkDir = place(explicit.DAGRunWorkDir, c.Paths.DAGRunWorkDir,
		filepath.Join(otherDir, namespaceRunWorkDirName))
	return paths
}

// setApartDirs returns <root>/.namespaces/<setApart> for each root that the
// configuration sets apart.
func (c *Config) setApartDirs(setApart string) []string {
	var dirs []string
	explicit := c.Paths.Explicit
	for _, root := range []struct {
		set bool
		dir string
	}{
		{explicit.LogDir, c.Paths.LogDir},
		{explicit.ArtifactDir, c.Paths.ArtifactDir},
		{explicit.DAGRunsDir, c.Paths.DAGRunsDir},
		{explicit.DAGRunWorkDir, c.Paths.DAGRunWorkDir},
	} {
		if root.set {
			dirs = append(dirs, filepath.Join(root.dir, setApartNamespacesDirName, setApart))
		}
	}
	return dirs
}

// namespaceDirName returns the name of the namespace called name as its
// directories spell it.
func namespaceDirName(name string) (string, error) {
	if strings.EqualFold(name, defaultNamespaceName) {
		return defaultNamespaceName, nil
	}
	if !isPathElement(name) {
		return "", fmt.Errorf("namespace name %q is not a directory name", name)
	}
	return name, nil
}

// isPathElement reports whether name is a single directory name that stays
// inside its parent on every platform. The registry enforces the full name
// rules.
func isPathElement(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\:`)
}

// NamespaceBaseConfig returns the base config file of the namespace called
// name, "" naming the default namespace: paths.base_config for the default
// namespace, and base.yaml in the DAG directory of any other. A namespace whose
// file does not exist has no base config.
func (c *Config) NamespaceBaseConfig(name string) (string, error) {
	if name == "" || strings.EqualFold(name, defaultNamespaceName) {
		return c.Paths.BaseConfig, nil
	}
	paths, err := c.NamespacePaths(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.DAGsDir, namespaceBaseConfigFileName), nil
}

// NamespaceA2ADir returns the folder of the A2A publishing files of the
// namespace called name, "" naming the default namespace: paths.a2a_dir for the
// default namespace, and a2a in the DAG directory of any other.
func (c *Config) NamespaceA2ADir(name string) (string, error) {
	if name == "" || strings.EqualFold(name, defaultNamespaceName) {
		return c.Paths.A2ADir, nil
	}
	paths, err := c.NamespacePaths(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.DAGsDir, namespaceA2ADirName), nil
}

// WorkspaceBaseConfigDir returns the directory of the workspace base
// configs that a DAG's workspace label layers over its base config. It is
// empty while namespaces are on: a label then adds no layer.
func (c *Config) WorkspaceBaseConfigDir() string {
	if c.NamespacesEnabled {
		return ""
	}
	return workspace.BaseConfigDir(c.Paths.DAGsDir)
}

// DiscoverySkipRoots returns the directories that DAG discovery skips when it
// finds them below the directory it scans: paths.a2a_dir, which holds
// publishing files rather than DAGs, and, while namespaces are on,
// paths.dags_dir, paths.namespaces_dir, and paths.alt_dags_dir, so each DAG file
// belongs to one namespace or to the library.
func (c *Config) DiscoverySkipRoots() []string {
	var roots []string
	if c.NamespacesEnabled {
		for _, dir := range []string{c.Paths.DAGsDir, c.Paths.NamespacesDir, c.Paths.AltDAGsDir} {
			if dir != "" {
				roots = append(roots, dir)
			}
		}
	}
	if c.Paths.A2ADir != "" {
		roots = append(roots, c.Paths.A2ADir)
	}
	return roots
}

// DiscoverySkipRootsFor returns DiscoverySkipRoots for a scan of dagsDir. A
// namespace's DAG directory is not paths.dags_dir, and its Git sync writes
// publishing files to <dir>/a2a, so that folder is skipped too.
func (c *Config) DiscoverySkipRootsFor(dagsDir string) []string {
	roots := c.DiscoverySkipRoots()
	if dagsDir == "" || filepath.Clean(dagsDir) == filepath.Clean(c.Paths.DAGsDir) {
		return roots
	}
	return append(roots, filepath.Join(dagsDir, namespaceA2ADirName))
}

// NamespaceWarnings returns the warnings that a process serving namespaces logs
// at startup. It is empty while namespaces are off.
func (c *Config) NamespaceWarnings() []string {
	if !c.NamespacesEnabled {
		return nil
	}

	var warnings []string
	if c.Paths.NamespacesDir != "" && c.Paths.DAGsDir != "" {
		same, err := fileutil.SameFileSystem(c.Paths.NamespacesDir, c.Paths.DAGsDir)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf(
				"cannot tell whether paths.namespaces_dir and paths.dags_dir share a file system: %v", err))
		case !same:
			warnings = append(warnings, fmt.Sprintf(
				"paths.namespaces_dir %q and paths.dags_dir %q are on different file systems; a container that mounts only the DAGs directory loses every namespace's DAG files when it is recreated",
				c.Paths.NamespacesDir, c.Paths.DAGsDir))
		}
	}

	for _, setting := range []struct {
		key string
		set bool
	}{
		{"paths.queue_dir", c.Paths.Explicit.QueueDir},
		{"paths.suspend_flags_dir", c.Paths.Explicit.SuspendFlagsDir},
		{"paths.proc_dir", c.Paths.Explicit.ProcDir},
	} {
		if setting.set {
			warnings = append(warnings, fmt.Sprintf(
				"%s only tells migration where v2 kept this data; namespaces do not use it", setting.key))
		}
	}
	return warnings
}
