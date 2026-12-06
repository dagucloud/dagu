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
	"sync"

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
// that a workspace's migration moved into another project; with queues
// off, no queue is shared, and those move to that project's own queue. It
// writes while planning, each write after held confirms the lock, and
// removes an item only once its destination has it, so a killed attempt
// resumes with the same result. An item whose run no project holds stays
// where it is, and is logged with its file and why.
func serverQueuesPlanner(cfg *config.Config, held func() error) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		if !cfg.ProjectsEnabled {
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
		// Besides the queues config.yaml defines, the default project's
		// queues may hold items of runs a workspace's migration moved out,
		// such as those of a queue since removed from config.yaml.
		names, err := owners[0].queues.QueueList(ctx)
		if err != nil {
			return nil, err
		}
		inConfig := func(name string) bool {
			return slices.ContainsFunc(cfg.Queues.Config, func(q config.QueueConfig) bool { return q.Name == name })
		}
		for _, q := range cfg.Queues.Config {
			if !slices.Contains(names, q.Name) {
				names = append(names, q.Name)
			}
		}
		for _, name := range names {
			dest := queueDest{shared: cfg.Queues.Enabled && inConfig(name), server: server.QueueStore}
			// Copies an earlier, killed attempt made; those this attempt
			// makes are told apart from them.
			if dest.shared {
				if dest.copied, err = copiesOf(ctx, server.QueueStore, name); err != nil {
					return nil, err
				}
			}
			for _, from := range sources {
				candidates := []runOwner{from}
				if from.id == "" {
					candidates = fromDefault
				} else if !dest.shared {
					// Unshared, a project's own items are where they belong.
					continue
				}
				if err := moveServerQueue(ctx, name, from, dest, candidates, held); err != nil {
					return nil, fmt.Errorf("move the items of queue %s of project %s: %w", name, from.name, err)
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
	// runs opens the project's run store, once, when an item's run is
	// looked up, so a migration with no item to move opens none.
	runs func() (*persis.DAGRunRepository, error)
	// own holds the project's own queues; queues is its QueueStore.
	own      *store.ServerQueueStore
	queues   *store.QueueStore
	queueDir string
}

// queueDest is where the items of a queue move.
type queueDest struct {
	// shared reports that queues are on, so the items move to server, each
	// recording its project; else each moves to its project's own queue.
	shared bool
	server *store.ServerQueueStore
	// copied holds, by the ID of the project whose own queue held it and its
	// copyKey, the project of each copy in server that an earlier attempt
	// made.
	copied map[string]string
}

// to returns the store an item of owner's run moves to and the project it
// records there, or false when the item is there already.
func (d queueDest) to(from, owner *runOwner) (*store.ServerQueueStore, string, bool) {
	if d.shared {
		return d.server, owner.id, true
	}
	return owner.own, "", owner.id != from.id
}

// copiesOf returns, by the ID of the project whose own queue held it and
// its copyKey, the project of each item in the queue name of server.
func copiesOf(ctx context.Context, server *store.ServerQueueStore, name string) (map[string]string, error) {
	items, err := server.List(ctx, name)
	if err != nil {
		return nil, err
	}
	copied := make(map[string]string, len(items))
	for _, item := range items {
		ref, err := item.Data()
		p, ok := item.(queue.ProjectItem)
		origin, moved := item.(interface{ OriginID() string })
		if err == nil && ok && moved {
			copied[origin.OriginID()+"\x00"+copyKey(item, *ref)] = p.ProjectID()
		}
	}
	return copied, nil
}

// openRunOwners opens the own queues of every project, the default project
// first.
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
		paths, err := persisfile.ProjectStorePaths(cfg, p.Name)
		if err != nil {
			return nil, fmt.Errorf("find the queues of project %s: %w", p.Name, err)
		}
		own := store.NewServerQueueStore(persisfile.NewProjectBackend(paths).Collection(persis.CollectionQueue))
		owner := runOwner{
			id: p.ID, name: p.Name, migrated: p.MigratedFrom != "",
			runs: sync.OnceValues(func() (*persis.DAGRunRepository, error) {
				stores, err := persisfile.NewProjectStores(ctx, cfg, server, p, persisfile.ProjectStoreOptions{})
				if err != nil {
					return nil, fmt.Errorf("open the runs of project %s: %w", p.Name, err)
				}
				return stores.DAGRunRepository, nil
			}),
			own: own, queues: own.QueueStore, queueDir: paths.QueueDir,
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
// oldest first, each to where dest puts the candidate that holds its run.
// A run that more than one candidate holds queued, which a migrated
// project's shared run IDs allow, gives its items to those projects in
// turn.
func moveServerQueue(
	ctx context.Context,
	name string,
	from runOwner,
	dest queueDest,
	candidates []runOwner,
	held func() error,
) error {
	items, err := from.queues.List(ctx, name)
	if err != nil || len(items) == 0 {
		return err
	}
	// The items already moved count as given, so a shared run's next item
	// goes to the next project.
	given := make(map[ir.DAGRunRef]map[string]bool)
	give := func(ref ir.DAGRunRef, project string) {
		if given[ref] == nil {
			given[ref] = make(map[string]bool)
		}
		given[ref][project] = true
	}
	if dest.shared {
		moved, err := dest.server.List(ctx, name)
		if err != nil {
			return err
		}
		for _, item := range moved {
			ref, err := item.Data()
			if p, ok := item.(queue.ProjectItem); err == nil && ok {
				give(*ref, p.ProjectID())
			}
		}
	} else {
		// Unshared, a project's item sits in its own queue.
		for _, c := range candidates {
			if c.id == from.id {
				continue
			}
			own, err := c.queues.List(ctx, name)
			if err != nil {
				return err
			}
			for _, item := range own {
				if ref, err := item.Data(); err == nil {
					give(*ref, c.id)
				}
			}
		}
	}
	for _, item := range items {
		file := filepath.Join(from.queueDir, name, item.ID()+".json")
		ref, err := item.Data()
		if err != nil {
			logger.Warn(ctx, "Left an unreadable queued item in its project's own queue; it will not run. Remove the file, and queue the run again if it is still wanted",
				tag.Queue(name), slog.String("project", from.name), tag.File(file), tag.Error(err))
			continue
		}
		if project, ok := dest.copied[from.id+"\x00"+copyKey(item, *ref)]; ok && slices.ContainsFunc(candidates, func(o runOwner) bool { return o.id == project }) {
			// An earlier attempt copied it; restoring the copy again
			// indexes it, in case that attempt stopped before it did.
			if err := held(); err != nil {
				return err
			}
			if _, err := dest.server.Restore(ctx, name, item, project, from.id); err != nil {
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
			logger.Warn(ctx, "Left a queued item in its project's own queue: no project holds its run, so it will not run. Remove the file, and queue the DAG again if it is still wanted",
				tag.Queue(name), slog.String("project", from.name), tag.File(file), tag.DAG(ref.Name), tag.RunID(ref.ID))
			continue
		}
		give(*ref, owner.id)
		to, project, move := dest.to(&from, owner)
		if !move {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		if _, err := to.Restore(ctx, name, item, project, from.id); err != nil {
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
		runs, err := owner.runs()
		if err != nil {
			return nil, err
		}
		attempt, err := runs.FindAttempt(ctx, ref)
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
