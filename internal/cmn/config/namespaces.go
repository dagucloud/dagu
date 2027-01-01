// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// Namespace layout:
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
//	    browser/ computer/ xlsx/    the recordings of steps (see RecordingsDir)
//	    browser/profiles/           the namespace's browser profiles
//	  library/                      the library DAGs that run in the namespace:
//	    logs/ artifacts/ runs/ state/   laid out as the namespace's own
//	<log_dir>/namespaces/<name>/     when paths.log_dir is set; likewise for
//	                                artifact_dir, dag_runs_dir, dag_run_work_dir
//	<log_dir>/namespaces/<name>.library/   the library DAGs' logs then
const (
	defaultNamespaceName       = "default"
	namespaceStatesDirName     = "namespaces"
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
	// Only the v2 directories that migration reads set it.
	LegacySuspendFlagsDir string
	ViewsDir              string
	// WebhooksDir holds the namespace's DAG webhooks.
	WebhooksDir string
	// RecordDirs lists the state directories that record the namespace's ID
	// and name: StateDir, then each directory above that a set path places
	// outside it.
	RecordDirs []string
}

// NamespacePaths returns the directories of the namespace called name, spelled
// as the registry stores it.
func (c *Config) NamespacePaths(name string) (NamespacePaths, error) {
	isDefault := strings.EqualFold(name, defaultNamespaceName)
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
// runs: library/ in its state directory, and namespaces/<name>.library/ under
// each path set apart. DAGsDir, SettingsDir, WebhooksDir, and EventStoreDir
// are the namespace's, and RecordDirs is empty.
func (c *Config) LibraryPaths(name string) (NamespacePaths, error) {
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

// RecordingsDir returns the directory of the recordings that steps replay on
// later runs. It has a subdirectory for each step type, such as browser/.
//
// Each namespace has two: one for its own DAGs, and one, with library set,
// for the library DAGs that run in it. The one for its own DAGs is also the
// namespace's data directory, where steps keep what the whole namespace
// shares, such as browser profiles. An empty name means the default
// namespace, whose own DAGs use paths.data_dir itself.
func (c *Config) RecordingsDir(name string, library bool) (string, error) {
	name = cmp.Or(name, defaultNamespaceName)
	pathsOf := c.NamespacePaths
	if library {
		pathsOf = c.LibraryPaths
	} else if strings.EqualFold(name, defaultNamespaceName) {
		return c.Paths.DataDir, nil
	}
	paths, err := pathsOf(name)
	if err != nil {
		return "", err
	}
	return paths.OtherStateDir, nil
}

// statePaths lays out the stores of a namespace's state directory stateDir.
// A path that the configuration sets apart goes to <root>/namespaces/<setApart>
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
		return filepath.Join(root, namespaceStatesDirName, setApart)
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

// setApartDirs returns <root>/namespaces/<setApart> for each root that the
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
			dirs = append(dirs, filepath.Join(root.dir, namespaceStatesDirName, setApart))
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

// DiscoverySkipRoots returns the directories that DAG discovery skips when it
// finds them below the directory it scans: paths.dags_dir, paths.namespaces_dir,
// and paths.alt_dags_dir, so each DAG file belongs to one namespace or to the
// library, and paths.a2a_dir, which holds publishing files rather than DAGs.
func (c *Config) DiscoverySkipRoots() []string {
	var roots []string
	for _, dir := range []string{c.Paths.DAGsDir, c.Paths.NamespacesDir, c.Paths.AltDAGsDir, c.Paths.A2ADir} {
		if dir != "" {
			roots = append(roots, dir)
		}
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
// at startup.
func (c *Config) NamespaceWarnings() []string {
	var warnings []string
	if c.Paths.NamespacesDir != "" && c.Paths.DAGsDir != "" {
		same, err := fileutil.SameFileSystem(c.Paths.NamespacesDir, c.Paths.DAGsDir)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf(
				"cannot tell whether paths.namespaces_dir and paths.dags_dir share a file system: %v", err))
		case !same:
			warnings = append(warnings, fmt.Sprintf(
				"paths.namespaces_dir %q and paths.dags_dir %q are on different file systems; a container that mounts only the DAGs directory loses the DAG files and the base config of every other namespace when it is recreated",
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
		{"paths.event_store_dir", c.Paths.Explicit.EventStoreDir},
	} {
		if setting.set {
			warnings = append(warnings, fmt.Sprintf(
				"%s only tells migration where v2 kept this data; namespaces do not use it", setting.key))
		}
	}
	return warnings
}
