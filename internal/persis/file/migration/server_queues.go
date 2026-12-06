// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// serverQueuesPlanner returns the planner that moves the items of the
// queues defined in config.yaml from each project's own queues, where
// earlier versions left them, into the server-wide store, each as a run of
// the project that holds its run. The default project's items may be runs
// that a workspace's migration moved into another project. It writes while planning, each write
// after held confirms the lock, and removes an item only once the server
// store has it, so a killed attempt resumes with the same result. An item
// whose run no project holds stays where it is, and is logged with its
// file and why.
func serverQueuesPlanner(cfg *config.Config, held func() error) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		if !cfg.ProjectsEnabled || !cfg.Queues.Enabled || len(cfg.Queues.Config) == 0 {
			return nil, nil
		}
		server := persisfile.NewServerStores(cfg)
		owners, err := openRunOwners(ctx, cfg, server)
		if err != nil {
			return nil, err
		}
		// The default project's runs, and those migrated out of it. Each
		// other project's own items move first, so the default project's
		// item of a run ID that projects share goes to one that has none.
		fromDefault := slices.DeleteFunc(slices.Clone(owners), func(o runOwner) bool { return o.id != "" && !o.migrated })
		sources := slices.Concat(owners[1:], owners[:1])
		for _, from := range sources {
			candidates := []runOwner{from}
			if from.id == "" {
				candidates = fromDefault
			}
			for _, q := range cfg.Queues.Config {
				if err := moveServerQueue(ctx, q.Name, from, server.QueueStore, candidates, held); err != nil {
					return nil, fmt.Errorf("move the items of queue %s of project %s: %w", q.Name, from.name, err)
				}
			}
		}
		return nil, nil
	}
}

// runOwner is a project that may hold the run of a queued item, with its
// own queues.
type runOwner struct {
	// id is the project's ID, "" for the default project.
	id       string
	name     string
	migrated bool
	runs     *persis.DAGRunRepository
	queues   *store.QueueStore
	queueDir string
}

// openRunOwners opens the run stores and own queues of every project, the
// default project first.
func openRunOwners(ctx context.Context, cfg *config.Config, server *persisfile.ServerStores) ([]runOwner, error) {
	projects, err := projectregistry.New(cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(projects, func(p project.Project) bool { return strings.EqualFold(p.Name, project.DefaultName) }) {
		projects = append(projects, project.Project{Name: project.DefaultName})
	}
	var owners []runOwner
	for _, p := range projects {
		if p.Deleting {
			continue
		}
		isDefault := strings.EqualFold(p.Name, project.DefaultName)
		stores, err := persisfile.NewProjectStores(ctx, cfg, server, p, persisfile.ProjectStoreOptions{})
		if err != nil {
			return nil, fmt.Errorf("open the runs of project %s: %w", p.Name, err)
		}
		owner := runOwner{
			id: p.ID, name: p.Name, migrated: p.MigratedFrom != "", runs: stores.DAGRunRepository,
			queues:   store.NewQueueStore(persisfile.NewProjectBackend(stores.Paths).Collection(persis.CollectionQueue)),
			queueDir: stores.Paths.QueueDir,
		}
		if isDefault {
			owner.id = ""
		}
		owners = append(owners, owner)
	}
	slices.SortStableFunc(owners, func(a, b runOwner) int {
		switch {
		case a.id == "" && b.id != "":
			return -1
		case a.id != "" && b.id == "":
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	return owners, nil
}

// moveServerQueue moves the items of the queue name in from's own queues,
// oldest first, each to the candidate that holds its run. A run that more
// than one candidate holds queued, which a migrated project's shared run
// IDs allow, gives its items to those projects in turn.
func moveServerQueue(
	ctx context.Context,
	name string,
	from runOwner,
	server *store.ServerQueueStore,
	candidates []runOwner,
	held func() error,
) error {
	items, err := from.queues.List(ctx, name)
	if err != nil || len(items) == 0 {
		return err
	}
	// The items an earlier, killed attempt moved count as given, so a
	// resumed attempt gives a shared run's next item to the next project,
	// and an item it copied but did not remove is only removed.
	given := make(map[ir.DAGRunRef]map[string]bool)
	// copied holds, by copyKey, the project of each item's copy.
	copied := make(map[string]string)
	moved, err := server.List(ctx, name)
	if err != nil {
		return err
	}
	for _, item := range moved {
		ref, err := item.Data()
		p, ok := item.(queue.ProjectItem)
		if err != nil || !ok {
			continue
		}
		if given[*ref] == nil {
			given[*ref] = make(map[string]bool)
		}
		given[*ref][p.ProjectID()] = true
		copied[copyKey(item, *ref)] = p.ProjectID()
	}
	for _, item := range items {
		file := filepath.Join(from.queueDir, name, item.ID()+".json")
		ref, err := item.Data()
		if err != nil {
			logger.Warn(ctx, "Left an unreadable item of a queue defined in config.yaml in its project's own queue; it will not run. Remove the file, and queue the run again if it is still wanted",
				tag.Queue(name), slog.String("project", from.name), tag.File(file), tag.Error(err))
			continue
		}
		if project, ok := copied[copyKey(item, *ref)]; ok && slices.ContainsFunc(candidates, func(o runOwner) bool { return o.id == project }) {
			// Restoring the copy again indexes it, in case the killed
			// attempt stopped before it did.
			if _, err := server.Restore(ctx, name, item, project); err != nil {
				return fmt.Errorf("move %s: %w", file, err)
			}
			if _, err := from.queues.DeleteByItemIDs(ctx, name, []string{item.ID()}); err != nil {
				return fmt.Errorf("remove %s: %w", file, err)
			}
			continue
		}
		owner, err := ownerOf(ctx, name, item, *ref, candidates, given[*ref])
		if err != nil {
			return err
		}
		if owner == nil {
			logger.Warn(ctx, "Left an item of a queue defined in config.yaml in its project's own queue: no project holds its run, so it will not run. Remove the file, and queue the DAG again if it is still wanted",
				tag.Queue(name), slog.String("project", from.name), tag.File(file), tag.DAG(ref.Name), tag.RunID(ref.ID))
			continue
		}
		if given[*ref] == nil {
			given[*ref] = make(map[string]bool)
		}
		given[*ref][owner.id] = true
		if err := held(); err != nil {
			return err
		}
		if _, err := server.Restore(ctx, name, item, owner.id); err != nil {
			return fmt.Errorf("move %s: %w", file, err)
		}
		if _, err := from.queues.DeleteByItemIDs(ctx, name, []string{item.ID()}); err != nil {
			return fmt.Errorf("remove %s: %w", file, err)
		}
	}
	return nil
}

// copyKey identifies an item and the copy a move makes of it: by its ID,
// or, for a resumed run's item, whose ID a move may change, by its
// admission and run.
func copyKey(item queue.QueuedItemData, ref ir.DAGRunRef) string {
	if a, ok := item.(queue.RetryAdmissionItem); ok {
		if identity := a.RetryAdmission(); identity != nil {
			return "admission\x00" + identity.ID + "\x00" + ref.Name + "\x00" + ref.ID
		}
	}
	return "item\x00" + item.ID()
}

// ownerOf returns the project whose run ref is: the first, by owners'
// order, that holds it queued in queueName for item, a resumed run's item
// matching its admission, and has no item of it yet, else the first that
// holds it at all. It returns nil when none holds it.
func ownerOf(ctx context.Context, queueName string, item queue.QueuedItemData, ref ir.DAGRunRef, owners []runOwner, given map[string]bool) (*runOwner, error) {
	var holder *runOwner
	for i := range owners {
		owner := &owners[i]
		attempt, err := owner.runs.FindAttempt(ctx, ref)
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("find run %s of %s in project %s: %w", ref.ID, ref.Name, owner.name, err)
		}
		if holder == nil {
			holder = owner
		}
		status, err := attempt.ReadStatus(ctx)
		inQueue := status != nil && (status.ProcGroup == "" || status.ProcGroup == queueName)
		if err == nil && inQueue && status.Status == ir.Queued && queue.MatchesRetryAdmission(item, status) && !given[owner.id] {
			return owner, nil
		}
	}
	return holder, nil
}
