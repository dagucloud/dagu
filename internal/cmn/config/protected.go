// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// CheckNamespaceDAGsDir returns an error wrapping namespace.ErrProtectedPath
// that names each protected path that dir, the DAG directory of a namespace
// other than the default one, would be or contain. The protected paths are
// the paths that a paths setting other than paths.namespaces_dir names,
// whether set or defaulted, the default namespace's wiki directory,
// paths.base_config, and config.yaml, so removing the directory never
// removes the files of the server, the library, or another namespace.
func (c *Config) CheckNamespaceDAGsDir(dir string) error {
	fs := newLookups()
	located := locateDir(dir, fs)
	var hits []string
	holds := func(other dirLocation) bool {
		rel := located.relation(other)
		return rel == relationIs || rel == relationContains
	}
	// A link met on the way to a path lies in the link's directory,
	// wherever it points, and removing dir removes the link.
	reachedThrough := func(path string) bool {
		return slices.ContainsFunc(linkDirs(path), func(linkDir string) bool {
			return holds(locateDir(linkDir, fs))
		})
	}
	for _, protected := range locatePaths(c.protectedPaths(), fs) {
		if holds(protected.dir) || reachedThrough(protected.path) {
			hits = append(hits, fmt.Sprintf("%s %q", protected.name, protected.path))
		}
	}
	if len(hits) == 0 {
		return nil
	}
	return fmt.Errorf("%w %q: %s", namespace.ErrProtectedPath, dir, strings.Join(hits, ", "))
}

func (c *Config) protectedPaths() []namedPath {
	p := c.Paths
	paths := []namedPath{
		{"paths.dags_dir", p.DAGsDir},
		{"paths.alt_dags_dir", p.AltDAGsDir},
		{"paths.data_dir", p.DataDir},
		{"paths.log_dir", p.LogDir},
		{"paths.artifact_dir", p.ArtifactDir},
		{"paths.dag_runs_dir", p.DAGRunsDir},
		{"paths.dag_run_work_dir", p.DAGRunWorkDir},
		{"paths.dag_state_dir", p.DAGStateDir},
		{"paths.event_store_dir", p.EventStoreDir},
		{"paths.suspend_flags_dir", p.SuspendFlagsDir},
		{"paths.queue_dir", p.QueueDir},
		{"paths.proc_dir", p.ProcDir},
		{"paths.service_registry_dir", p.ServiceRegistryDir},
		{"paths.users_dir", p.UsersDir},
		{"paths.api_keys_dir", p.APIKeysDir},
		{"paths.webhooks_dir", p.WebhooksDir},
		{"paths.contexts_dir", p.ContextsDir},
		{"paths.remote_nodes_dir", p.RemoteNodesDir},
		{"paths.workspaces_dir", p.WorkspacesDir},
		{"paths.views_dir", p.ViewsDir},
		{"paths.calendars_dir", p.CalendarsDir},
		{"paths.a2a_dir", p.A2ADir},
		{"paths.admin_logs_dir", p.AdminLogsDir},
		{"paths.tools_dir", p.ToolsDir},
		{"paths.executable", p.Executable},
		{"the default namespace's wiki", p.WikiDir},
		{"paths.base_config", p.BaseConfig},
	}
	for _, file := range p.ConfigFilesUsed {
		paths = append(paths, namedPath{"config.yaml", file})
	}
	if p.ConfigFileUsed != "" {
		paths = append(paths, namedPath{"config.yaml", p.ConfigFileUsed})
	}
	return paths
}

// maxLinkDirHops bounds the links linkDirs follows, as a loop of links
// would never end.
const maxLinkDirHops = 40

// linkDirs returns the directory that holds each link met while path is
// resolved one entry at a time, following each link where it leads. It
// stops at the first entry that does not exist.
func linkDirs(path string) []string {
	var dirs []string
	// Not cleaned first: a ".." after a link climbs from where the link
	// leads, not from the link.
	current, rest := splitRooted(filepath.FromSlash(path))
	for hops := 0; len(rest) > 0; {
		switch rest[0] {
		case "", ".":
			rest = rest[1:]
			continue
		case "..":
			current, rest = filepath.Dir(current), rest[1:]
			continue
		}
		next := filepath.Join(current, rest[0])
		info, err := os.Lstat(next)
		if err != nil {
			return dirs
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current, rest = next, rest[1:]
			continue
		}
		target, err := os.Readlink(next)
		if err != nil || hops >= maxLinkDirHops {
			return dirs
		}
		hops++
		dirs = append(dirs, current)
		if !filepath.IsAbs(target) && current != "" {
			target = current + string(filepath.Separator) + target
		}
		var parts []string
		current, parts = splitRooted(target)
		rest = append(parts, rest[1:]...)
	}
	return dirs
}

// splitRooted splits a path into its root, the volume name and the
// separator after it when the path is absolute, and its entries, which may
// hold empty ones, "." and "..".
func splitRooted(path string) (string, []string) {
	sep := string(filepath.Separator)
	root := filepath.VolumeName(path)
	rest := path[len(root):]
	if strings.HasPrefix(rest, sep) {
		root += sep
		rest = strings.TrimLeft(rest, sep)
	}
	if rest == "" {
		return root, nil
	}
	return root, strings.Split(rest, sep)
}
