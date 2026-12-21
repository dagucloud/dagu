// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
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

// cloudReportNamespaces lists the namespaces for reports to Dagu Console while
// namespaces are on: every registered namespace, with the stores of each one
// whose stores are open and that is not marked deleting. It returns nil
// while namespaces are off.
func cloudReportNamespaces(ctx *Context, cache *persisfile.NamespaceStoreCache) func() ([]cloudreport.Namespace, bool) {
	if cache == nil {
		return nil
	}
	p := &reportedNamespaces{
		ctx:      ctx,
		cache:    cache,
		events:   ctx.Config.EventStore.Enabled,
		readers:  make(map[string]eventstore.DAGRunReader),
		services: make(map[*persisfile.NamespaceStores]*cloudReportServices),
	}
	return p.list
}

// reportedNamespaces lists the namespaces for reports, opening each namespace's
// event store once.
type reportedNamespaces struct {
	ctx    *Context
	cache  *persisfile.NamespaceStoreCache
	events bool

	mu sync.Mutex
	// readers holds the event store of each listed namespace by its
	// directory, and warned the directories that failed to open.
	readers map[string]eventstore.DAGRunReader
	warned  map[string]bool
	// services holds the service DAGs of each listed namespace by its
	// stores, so that each keeps when it last read its DAG directory.
	services map[*persisfile.NamespaceStores]*cloudReportServices
}

func (p *reportedNamespaces) list() ([]cloudreport.Namespace, bool) {
	namespaces, ok := p.cache.Namespaces()
	if !ok {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	listed := make([]cloudreport.Namespace, 0, len(namespaces))
	readers := make(map[string]eventstore.DAGRunReader, len(namespaces))
	services := make(map[*persisfile.NamespaceStores]*cloudReportServices, len(namespaces))
	for _, ns := range namespaces {
		entry := cloudreport.Namespace{ID: ns.ID, Name: ns.Name, DisplayName: ns.DisplayName}
		// A namespace marked deleting stays listed without its stores, so a
		// refused delete resumes where its reports stood.
		if stores, ok := p.cache.Get(ns.ID); ok && !ns.Deleting {
			runs := namespaceRuns{stores: stores}
			entry.Statuses, entry.Runs = runs, runs
			entry.Schedules, entry.Procs = stores.SchedulerStateStore, stores.ProcRepository
			if queues := stores.OwnQueueStore(); queues != nil {
				entry.Queues = queues
			}
			read := p.services[stores]
			if read == nil {
				read = namespaceReportServices(p.ctx, ns, stores)
			}
			services[stores], entry.Services = read, read
			if p.events {
				dir := stores.Paths.EventStoreDir
				if reader := p.reader(ns.Name, dir); reader != nil {
					readers[dir], entry.Events = reader, reader
				}
			}
		}
		listed = append(listed, entry)
	}
	p.readers, p.services = readers, services
	return listed, true
}

// reader returns the event store in dir of the namespace called name, or nil
// when it cannot open, which is logged once.
func (p *reportedNamespaces) reader(name, dir string) eventstore.DAGRunReader {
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
			logger.Warn(p.ctx, "Failed to open a namespace's run events; reports to Dagu Console leave its new runs out",
				tag.Name(name), tag.Error(err))
		}
		return nil
	}
	delete(p.warned, dir)
	return store
}

// namespaceRuns reads the runs of a namespace, those of the library DAGs that
// run in it included.
type namespaceRuns struct {
	stores *persisfile.NamespaceStores
}

// ListStatuses lists the namespace's top-level runs, other than those of its
// service DAGs, which reports list as services.
func (r namespaceRuns) ListStatuses(ctx context.Context, options persis.DAGRunListOptions) ([]*ir.DAGRunStatus, error) {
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

// FindAttempt finds the latest attempt of a run of the namespace, or else of
// a library DAG that runs in it. Only an absent run falls through to the
// library; any other error, such as a run whose status is not written yet,
// speaks for the namespace.
func (r namespaceRuns) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	attempt, err := r.stores.DAGRunRepository.FindAttempt(ctx, ref)
	library, _ := r.stores.LibraryRuns()
	if err == nil || library == nil || !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return attempt, err
	}
	return library.FindAttempt(ctx, ref)
}
