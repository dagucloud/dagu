// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
)

// cloudReportProjects lists the projects for reports to Dagu Console while
// projects are on: every registered project, with the stores of each one
// whose stores are open and that is not marked deleting. It returns nil
// while projects are off.
func cloudReportProjects(ctx *Context, cache *persisfile.ProjectStoreCache) func() ([]cloudreport.Project, bool) {
	if cache == nil {
		return nil
	}
	p := &reportedProjects{
		ctx:     ctx,
		cache:   cache,
		events:  ctx.Config.EventStore.Enabled,
		readers: make(map[string]eventstore.DAGRunReader),
	}
	return p.list
}

// reportedProjects lists the projects for reports, opening each project's
// event store once.
type reportedProjects struct {
	ctx    context.Context
	cache  *persisfile.ProjectStoreCache
	events bool

	mu sync.Mutex
	// readers holds the event store of each listed project by its
	// directory, and warned the directories that failed to open.
	readers map[string]eventstore.DAGRunReader
	warned  map[string]bool
}

func (p *reportedProjects) list() ([]cloudreport.Project, bool) {
	projects, ok := p.cache.Projects()
	if !ok {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	listed := make([]cloudreport.Project, 0, len(projects))
	readers := make(map[string]eventstore.DAGRunReader, len(projects))
	for _, proj := range projects {
		entry := cloudreport.Project{ID: proj.ID, Name: proj.Name, DisplayName: proj.DisplayName}
		// A project marked deleting stays listed without its stores, so a
		// refused delete resumes where its reports stood.
		if stores, ok := p.cache.Get(proj.ID); ok && !proj.Deleting {
			runs := projectRuns{stores: stores}
			entry.Statuses, entry.Runs = runs, runs
			entry.Schedules, entry.Procs = stores.SchedulerStateStore, stores.ProcRepository
			entry.DAGs = cloudReportDAGs{dags: stores.DAGRepository}
			if queues := stores.OwnQueueStore(); queues != nil {
				entry.Queues = queues
			}
			if p.events {
				dir := stores.Paths.EventStoreDir
				if reader := p.reader(proj.Name, dir); reader != nil {
					readers[dir], entry.Events = reader, reader
				}
			}
		} else if !proj.Deleting {
			// Stores that failed to open leave the project's DAGs unknown,
			// which reports must not take for none.
			entry.DAGs = closedProjectDAGs{}
		}
		listed = append(listed, entry)
	}
	p.readers = readers
	return listed, true
}

// reader returns the event store in dir of the project called name, or nil
// when it cannot open, which is logged once.
func (p *reportedProjects) reader(name, dir string) eventstore.DAGRunReader {
	if reader, ok := p.readers[dir]; ok {
		return reader
	}
	store, err := fileeventstore.New(dir)
	if err != nil {
		if !p.warned[dir] {
			if p.warned == nil {
				p.warned = make(map[string]bool)
			}
			p.warned[dir] = true
			logger.Warn(p.ctx, "Failed to open a project's run events; reports to Dagu Console leave its new runs out",
				tag.Name(name), tag.Error(err))
		}
		return nil
	}
	delete(p.warned, dir)
	return store
}

// projectRuns reads the runs of a project, those of the library DAGs that
// run in it included.
type projectRuns struct {
	stores *persisfile.ProjectStores
}

// ListStatuses lists the project's top-level runs, other than those of its
// service DAGs, which reports list as services.
func (r projectRuns) ListStatuses(ctx context.Context, options persis.DAGRunListOptions) ([]*ir.DAGRunStatus, error) {
	statuses, err := r.stores.DAGRunRepository.ListStatuses(ctx, options)
	if err != nil {
		return nil, err
	}
	if library, _ := r.stores.LibraryRuns(); library != nil {
		more, err := library.ListStatuses(ctx, options)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, more...)
	}
	names, err := r.stores.DAGRepository.ServiceDAGNames(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(statuses, func(s *ir.DAGRunStatus) bool { return slices.Contains(names, s.Name) }), nil
}

// FindAttempt finds the latest attempt of a run of the project, or else of
// a library DAG that runs in it.
func (r projectRuns) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	attempt, err := r.stores.DAGRunRepository.FindAttempt(ctx, ref)
	library, _ := r.stores.LibraryRuns()
	if err == nil || library == nil {
		return attempt, err
	}
	return library.FindAttempt(ctx, ref)
}
