// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// startBrowserReaper closes browsers that browser steps left open for input
// once no step can resume them, and browser sessions that went idle. It
// stops when ctx is cancelled. runs returns the run repository of a namespace.
func startBrowserReaper(ctx context.Context, dataDir string, runs func(name string, library bool) *persis.DAGRunRepository) {
	if dataDir == "" {
		return
	}
	go browserhost.RunReaper(ctx, filepath.Join(dataDir, browserhost.DataDirName), browserStepResumable(runs))
}

// runRepositoryOf returns the run repository of a namespace by name, or of
// its library DAGs when library is set: defaults for the default namespace's
// own runs and for a record that names none, and the stores that namespaces
// holds for any other. It returns nil for a namespace whose stores namespaces
// does not hold; namespaces is nil while namespaces are off.
func runRepositoryOf(defaults *persis.DAGRunRepository, namespaces *file.NamespaceStoreCache) func(string, bool) *persis.DAGRunRepository {
	return func(name string, library bool) *persis.DAGRunRepository {
		isDefault := name == "" || strings.EqualFold(name, namespace.DefaultName)
		if isDefault && !library {
			return defaults
		}
		if namespaces == nil {
			return nil
		}
		stores := namespaces.Default()
		if !isDefault {
			stores = nil
			listed, _ := namespaces.Namespaces()
			for _, p := range listed {
				if strings.EqualFold(p.Name, name) {
					stores, _ = namespaces.Get(p.ID)
					break
				}
			}
		}
		if stores == nil {
			return nil
		}
		if library {
			runs, _ := stores.LibraryRuns()
			return runs
		}
		return stores.DAGRunRepository
	}
}

// findRecordedRun returns the latest attempt of the run a browser's record
// names. A sub DAG-run is found under its root.
func findRecordedRun(ctx context.Context, repository *persis.DAGRunRepository, record browserhost.Record) (dagrun.Attempt, error) {
	if record.RootDAGRunID == "" || record.RootDAGRunID == record.DAGRunID {
		return repository.FindAttempt(ctx, ir.NewDAGRunRef(record.DAGName, record.DAGRunID))
	}
	return repository.FindSubAttempt(ctx, ir.NewDAGRunRef(record.RootDAGName, record.RootDAGRunID), record.DAGRunID)
}

// browserStepResumable keeps a browser while its step has not finished. It
// reads the run in the namespace and scope the browser's record names. A run whose
// status this process cannot read keeps its browser until the ask deadline.
func browserStepResumable(runs func(name string, library bool) *persis.DAGRunRepository) browserhost.ResumableFunc {
	if runs == nil {
		return nil
	}
	return func(ctx context.Context, record browserhost.Record) bool {
		repository := runs(record.Namespace, record.Library)
		if repository == nil {
			return true
		}
		attempt, err := findRecordedRun(ctx, repository, record)
		if err != nil {
			return true
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil || status == nil {
			return true
		}
		for _, node := range status.Nodes {
			if node != nil && node.Step.Name == record.StepName {
				return !node.Status.IsDone()
			}
		}
		return true
	}
}
