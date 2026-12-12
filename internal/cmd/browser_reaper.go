// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// startBrowserReaper closes browsers that browser steps left open for input
// once no step can resume them, and browser sessions that went idle. It
// stops when ctx is cancelled. runs returns the run repository of a project.
func startBrowserReaper(ctx context.Context, dataDir string, runs func(name string, library bool) *persis.DAGRunRepository) {
	if dataDir == "" {
		return
	}
	go browserhost.RunReaper(ctx, filepath.Join(dataDir, browserhost.DataDirName), browserStepResumable(runs))
}

// runRepositoryOf returns the run repository of a project by name, or of
// its library DAGs when library is set: defaults for the default project's
// own runs and for a record that names none, and the stores that projects
// holds for any other. It returns nil for a project whose stores projects
// does not hold; projects is nil while projects are off.
func runRepositoryOf(defaults *persis.DAGRunRepository, projects *file.ProjectStoreCache) func(string, bool) *persis.DAGRunRepository {
	return func(name string, library bool) *persis.DAGRunRepository {
		isDefault := name == "" || strings.EqualFold(name, project.DefaultName)
		if isDefault && !library {
			return defaults
		}
		if projects == nil {
			return nil
		}
		stores := projects.Default()
		if !isDefault {
			stores = nil
			listed, _ := projects.Projects()
			for _, p := range listed {
				if strings.EqualFold(p.Name, name) {
					stores, _ = projects.Get(p.ID)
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

// browserStepResumable keeps a browser while its step has not finished. It
// reads the run in the project and scope the browser's record names. A run whose
// status this process cannot read keeps its browser until the ask deadline.
func browserStepResumable(runs func(name string, library bool) *persis.DAGRunRepository) browserhost.ResumableFunc {
	if runs == nil {
		return nil
	}
	return func(ctx context.Context, record browserhost.Record) bool {
		repository := runs(record.Project, record.Library)
		if repository == nil {
			return true
		}
		attempt, err := repository.FindAttempt(ctx, ir.NewDAGRunRef(record.DAGName, record.DAGRunID))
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
