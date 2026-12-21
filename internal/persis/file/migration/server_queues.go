// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// serverQueuesPlanner returns the planner that moves the items of the
// queues defined in config.yaml from each namespace's own queues, where
// earlier versions left them, into the server-wide store, each as a run of
// the namespace that holds its run. The default namespace's items may be runs
// that a workspace's migration moved into another namespace; with queues
// off, no queue is shared, and those move to that namespace's own queue. It
// writes while planning, each write after held confirms the lock, and
// removes an item only once its destination has it, so a killed attempt
// resumes with the same result. An item whose run no namespace holds stays
// where it is, and is logged with its file and why.
func serverQueuesPlanner(cfg *config.Config, held func() error) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		if !cfg.NamespacesEnabled {
			return nil, nil
		}
		server := persisfile.NewServerStores(cfg)
		owners, err := openRunOwners(ctx, cfg, server)
		if err != nil {
			return nil, err
		}
		// The default namespace's runs, and those migrated out of it. Each
		// other namespace's own items move first, so the default namespace's
		// item of a run ID that namespaces share goes to one that has none.
		fromDefault := slices.DeleteFunc(slices.Clone(owners), func(o runOwner) bool { return o.id != "" && !o.migrated })
		sources := slices.Concat(owners[1:], owners[:1])
		// Besides the queues config.yaml defines, the default namespace's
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
			} else {
				dest.copied = make(map[string]string)
				for _, o := range owners {
					copied, err := copiesOf(ctx, o.own, name)
					if err != nil {
						return nil, err
					}
					for from := range copied {
						dest.copied[from] = o.id
					}
				}
			}
			for _, from := range sources {
				candidates := []runOwner{from}
				if from.id == "" {
					candidates = fromDefault
				} else if !dest.shared {
					// Unshared, a namespace's own items are where they belong.
					continue
				}
				if err := moveServerQueue(ctx, name, from, dest, candidates, held); err != nil {
					return nil, fmt.Errorf("move the items of queue %s of namespace %s: %w", name, from.name, err)
				}
			}
		}
		return nil, nil
	}
}

// runOwner is a namespace that may hold the run of a queued item, with its
// own queues.
type runOwner struct {
	// id is the namespace's ID, "" for the default namespace.
	id       string
	name     string
	migrated bool
	// runs opens the namespace's run store, once, when an item's run is
	// looked up, so a migration with no item to move opens none.
	runs func() (*persis.DAGRunRepository, error)
	// own holds the namespace's own queues; queues is its QueueStore.
	own      *store.ServerQueueStore
	queues   *store.QueueStore
	queueDir string
}

// queueDest is where the items of a queue move.
type queueDest struct {
	// shared reports that queues are on, so the items move to server, each
	// recording its namespace; else each moves to its namespace's own queue.
	shared bool
	server *store.ServerQueueStore
	// copied holds, by where each copy in server came from, as
	// "<namespace>/<item>", the namespace of the copy an earlier attempt made.
	copied map[string]string
}

// to returns the store an item of owner's run moves to and the namespace it
// records there, or false when the item is there already.
func (d queueDest) to(from, owner *runOwner) (*store.ServerQueueStore, string, bool) {
	if d.shared {
		return d.server, owner.id, true
	}
	return owner.own, "", owner.id != from.id
}

// copiesOf returns, by where each moved item in the queue name of s came
// from, as "<namespace>/<item>", the namespace the item records.
func copiesOf(ctx context.Context, s *store.ServerQueueStore, name string) (map[string]string, error) {
	items, err := s.List(ctx, name)
	if err != nil {
		return nil, err
	}
	copied := make(map[string]string, len(items))
	for _, item := range items {
		p, ok := item.(queue.NamespaceItem)
		origin, moved := item.(interface{ MovedFrom() string })
		if ok && moved && origin.MovedFrom() != "" {
			copied[origin.MovedFrom()] = p.NamespaceID()
		}
	}
	return copied, nil
}

// openRunOwners opens the own queues of every namespace, the default namespace
// first.
func openRunOwners(ctx context.Context, cfg *config.Config, server *persisfile.ServerStores) ([]runOwner, error) {
	namespaces, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return strings.EqualFold(p.Name, namespace.DefaultName) }) {
		namespaces = append(namespaces, namespace.Namespace{Name: namespace.DefaultName})
	}
	var owners []runOwner
	for _, p := range namespaces {
		if p.Deleting {
			continue
		}
		isDefault := strings.EqualFold(p.Name, namespace.DefaultName)
		paths, err := persisfile.NamespaceStorePaths(cfg, p.Name)
		if err != nil {
			return nil, fmt.Errorf("find the queues of namespace %s: %w", p.Name, err)
		}
		own := store.NewServerQueueStore(persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionQueue))
		owner := runOwner{
			id: p.ID, name: p.Name, migrated: p.MigratedFrom != "",
			runs: sync.OnceValues(func() (*persis.DAGRunRepository, error) {
				stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
				if err != nil {
					return nil, fmt.Errorf("open the runs of namespace %s: %w", p.Name, err)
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
// namespace's shared run IDs allow, gives its items to those namespaces in
// turn.
func moveServerQueue(
	ctx context.Context,
	name string,
	from runOwner,
	dest queueDest,
	candidates []runOwner,
	held func() error,
) (err error) {
	items, err := from.queues.List(ctx, name)
	if err != nil || len(items) == 0 {
		return err
	}
	// The sources go in one removal at the end, so a large backlog rewrites
	// the queue's index once; a copy whose source stays is recognised by
	// its origin when the migration resumes.
	var moved []string
	defer func() {
		if _, delErr := from.queues.DeleteByItemIDs(ctx, name, moved); delErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the moved items of queue %s of namespace %s: %w", name, from.name, delErr))
		}
	}()
	// The items already moved count as given, so a shared run's next item
	// goes to the next namespace.
	given := make(map[ir.DAGRunRef]map[string]bool)
	give := func(ref ir.DAGRunRef, namespace string) {
		if given[ref] == nil {
			given[ref] = make(map[string]bool)
		}
		given[ref][namespace] = true
	}
	if dest.shared {
		moved, err := dest.server.List(ctx, name)
		if err != nil {
			return err
		}
		for _, item := range moved {
			ref, err := item.Data()
			if p, ok := item.(queue.NamespaceItem); err == nil && ok {
				give(*ref, p.NamespaceID())
			}
		}
	} else {
		// Unshared, a namespace's item sits in its own queue.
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
			logger.Warn(ctx, "Left an unreadable queued item in its namespace's own queue; it will not run. Remove the file, and queue the run again if it is still wanted",
				tag.Queue(name), slog.String("namespace", from.name), tag.File(file), tag.Error(err))
			continue
		}
		namespace, copied := dest.copied[from.id+"/"+item.ID()]
		at := slices.IndexFunc(candidates, func(o runOwner) bool { return o.id == namespace })
		if copied && at >= 0 {
			// An earlier attempt copied it; restoring the copy again
			// indexes it, in case that attempt stopped before it did.
			if err := held(); err != nil {
				return err
			}
			to, recorded, _ := dest.to(&from, &candidates[at])
			if _, err := to.Restore(ctx, name, item, recorded, from.id); err != nil {
				return fmt.Errorf("move %s: %w", file, err)
			}
			moved = append(moved, item.ID())
			continue
		}
		owner, err := ownerOf(ctx, name, item, *ref, candidates, given[*ref])
		if err != nil {
			return err
		}
		if owner == nil {
			logger.Warn(ctx, "A queued item's run is in no namespace, so it will not run and the scheduler drops it; queue the DAG again if the run is still wanted",
				tag.Queue(name), slog.String("namespace", from.name), tag.File(file), tag.DAG(ref.Name), tag.RunID(ref.ID))
			continue
		}
		give(*ref, owner.id)
		to, namespace, move := dest.to(&from, owner)
		if !move {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		if _, err := to.Restore(ctx, name, item, namespace, from.id); err != nil {
			return fmt.Errorf("move %s: %w", file, err)
		}
		moved = append(moved, item.ID())
	}
	return nil
}

// ownerOf returns the namespace whose run ref is: the first, by owners'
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
			// A run record that cannot be read holds no run to place the
			// item with; one stale record must not stop the migration.
			logger.Warn(ctx, "Skipped a run record that cannot be read while placing a queued item",
				slog.String("namespace", owner.name), tag.DAG(ref.Name), tag.RunID(ref.ID), tag.Error(err))
			continue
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
