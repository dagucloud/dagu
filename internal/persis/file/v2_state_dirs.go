// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	filebackfill "github.com/dagucloud/dagu/v3/internal/persis/file/backfill"
)

// V2StateDir is a directory where v2 keeps state that a store now keeps in
// Dir.
type V2StateDir struct {
	V2  string
	Dir string
	// Holds, when set, reports whether an entry of V2 is state that belongs
	// in Dir. The other entries are not this store's.
	Holds func(entry fs.DirEntry) bool
}

// DefaultNamespaceV2StateDirs returns each directory, or file, where v2 keeps
// state of the default namespace, paired with where its store keeps it. The
// items of every queue, those defined in config.yaml included, stay with
// the default namespace's queue; a later step moves those of config.yaml's
// queues into the server-wide store.
func DefaultNamespaceV2StateDirs(cfg *config.Config) []V2StateDir {
	// The default namespace always resolves.
	to, _ := NamespaceStorePaths(cfg, namespace.DefaultName)
	return NamespaceV2StateDirs(cfg, to)
}

// NamespaceV2StateDirs returns DefaultNamespaceV2StateDirs for the stores
// on to, the paths of another namespace.
func NamespaceV2StateDirs(cfg *config.Config, to config.NamespacePaths) []V2StateDir {
	v2 := v2NamespacePaths(cfg.Paths)
	var dirs []V2StateDir
	add := func(from, dir string, holds func(fs.DirEntry) bool) {
		if from != "" && dir != "" && filepath.Clean(from) != filepath.Clean(dir) {
			dirs = append(dirs, V2StateDir{V2: from, Dir: dir, Holds: holds})
		}
	}
	add(v2.DAGRunsDir, to.DAGRunsDir, nil)
	add(EphemeralDAGRunsDir(v2.DAGRunsDir), filepath.Join(to.OtherStateDir, ephemeralRunsDirName), nil)
	add(v2.DAGRunWorkDir, to.DAGRunWorkDir, nil)
	add(v2.LogDir, to.LogDir, holdsRunLogs)
	add(v2.ArtifactDir, to.ArtifactDir, nil)
	add(v2.EventStoreDir, to.EventStoreDir, nil)
	add(v2.ProcDir, to.ProcDir, nil)
	// With a legacy directory, the flags of both directories move one by
	// one into the same directory.
	var primaryFlags func(fs.DirEntry) bool
	if v2.LegacySuspendFlagsDir != "" {
		primaryFlags = func(fs.DirEntry) bool { return true }
	}
	add(v2.SuspendFlagsDir, to.SuspendFlagsDir, primaryFlags)
	// A legacy flag that v2 copied into the primary directory is left
	// behind; namespaces read no legacy directory.
	add(v2.LegacySuspendFlagsDir, to.SuspendFlagsDir, func(entry fs.DirEntry) bool {
		_, err := os.Lstat(filepath.Join(v2.SuspendFlagsDir, entry.Name()))
		return !entry.IsDir() && strings.HasSuffix(entry.Name(), ".suspend") && err != nil
	})
	add(filepath.Join(v2.OtherStateDir, slotIndexDirName), filepath.Join(to.OtherStateDir, slotIndexDirName), nil)
	add(filebackfill.Dir(v2.OtherStateDir), filebackfill.Dir(to.OtherStateDir), nil)
	add(filepath.Join(v2.OtherStateDir, materializationsDirName), filepath.Join(to.OtherStateDir, materializationsDirName), nil)
	add(dagIndexDir(v2.OtherStateDir), dagIndexDir(to.OtherStateDir), nil)
	for _, dir := range []string{notificationsDirName, incidentsDirName} {
		add(filepath.Join(v2.OtherStateDir, dir, monitorStateFileName), filepath.Join(to.OtherStateDir, dir, monitorStateFileName), nil)
	}

	v2Specs, toSpecs := namespaceCollectionSpecs(v2), namespaceCollectionSpecs(to)
	for _, name := range slices.Sorted(maps.Keys(v2Specs)) {
		spec := v2Specs[name]
		var holds func(fs.DirEntry) bool
		if len(spec.idPrefixes) > 0 {
			// The directory also holds server-wide records.
			holds = holdsRecords(spec.idPrefixes)
		}
		add(spec.dir, toSpecs[name].dir, holds)
	}
	return dirs
}

// holdsRunLogs reports whether an entry of the log directory holds the logs of
// runs: a directory, or the log of a sub-DAG run that ran in the process of its
// parent, named for the run. Another file is not Dagu's, such as
// dagu-service.err.log, which the wrapper of the Windows service holds open.
func holdsRunLogs(entry fs.DirEntry) bool {
	runID, isLog := strings.CutSuffix(entry.Name(), ".log")
	return !entry.Type().IsRegular() || (isLog && ir.ValidateDAGRunID(runID) == nil)
}

// V2RecordsDir returns the directory where v2 keeps the default namespace's
// records of the collection called name whose IDs begin with prefix, a
// segment and "/", or the collection's directory when prefix is empty. It
// returns "" for a collection that the configuration gives no directory.
func V2RecordsDir(cfg *config.Config, name, prefix string) string {
	dir := namespaceCollectionSpecs(v2NamespacePaths(cfg.Paths))[name].dir
	if dir == "" || prefix == "" {
		return dir
	}
	return filepath.Join(dir, escapeSegment(strings.TrimSuffix(prefix, "/"), true))
}

// holdsRecords reports whether an entry of a collection directory holds
// records whose IDs begin with one of prefixes.
func holdsRecords(prefixes []string) func(fs.DirEntry) bool {
	return func(entry fs.DirEntry) bool {
		var id string
		switch {
		case entry.IsDir():
			id = segmentFromName(entry.Name(), true) + "/"
		case strings.HasSuffix(entry.Name(), ".json"):
			id = relPathToID(entry.Name())
		default:
			return false
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(id, prefix) {
				return true
			}
		}
		return false
	}
}

// NamespaceCollectionDir returns the directory of the collection name in the
// stores on p.
func NamespaceCollectionDir(p config.NamespacePaths, name string) string {
	return namespaceCollectionSpecs(p)[name].dir
}
