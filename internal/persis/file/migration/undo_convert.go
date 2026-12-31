// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
)

// accountChange gives an account the access that v2 reads: its role in each
// namespace made from a workspace as its role in that workspace, and no
// namespace grant, which a second update would keep in place of the grants
// it derives.
type accountChange struct {
	// name says which account, as in "user alice".
	name string
	// disable reports an account limited to some namespaces, none of them
	// the default one: v2 shows every account the DAGs without a workspace,
	// so it goes disabled, and a key expires.
	disable bool
	apply   func(context.Context) error
}

func (u *Undo) accountChanges(ctx context.Context, known []namespace.Namespace) ([]accountChange, error) {
	workspaces := make(map[string]string, len(known))
	for _, ns := range known[1:] {
		workspaces[ns.ID] = ns.MigratedFrom
	}
	defaultID := known[0].ID
	// v2Access returns what v2 reads in place of access and grants, and
	// whether the account would see more there.
	v2Access := func(access *auth.WorkspaceAccess, grants []auth.NamespaceGrant) (*auth.WorkspaceAccess, bool) {
		if auth.NormalizeWorkspaceAccess(access).All {
			return access, false
		}
		limited := &auth.WorkspaceAccess{}
		onDefault := false
		for _, grant := range grants {
			if ws, ok := workspaces[grant.NamespaceID]; ok {
				limited.Grants = append(limited.Grants, auth.WorkspaceGrant{Workspace: ws, Role: grant.Role})
			}
			onDefault = onDefault || grant.NamespaceID == defaultID
		}
		return limited, !onDefault
	}

	server := persisfile.NewServerStores(u.cfg)
	var changes []accountChange
	if u.cfg.Paths.UsersDir != "" {
		users, err := server.UserStore()
		if err != nil {
			return nil, fmt.Errorf("open the users: %w", err)
		}
		list, err := users.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the users: %w", err)
		}
		for _, user := range list {
			if len(user.NamespaceGrants) == 0 {
				continue
			}
			access, disable := v2Access(user.WorkspaceAccess, user.NamespaceGrants)
			changes = append(changes, accountChange{
				name: "user " + user.Username, disable: disable && !user.IsDisabled,
				apply: func(ctx context.Context) error {
					user.WorkspaceAccess, user.NamespaceGrants = access, nil
					user.IsDisabled = user.IsDisabled || disable
					return users.Update(ctx, user)
				},
			})
		}
	}
	if u.cfg.Paths.APIKeysDir != "" {
		keys, err := server.APIKeyStore()
		if err != nil {
			return nil, fmt.Errorf("open the API keys: %w", err)
		}
		list, err := keys.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the API keys: %w", err)
		}
		now := u.m.now()
		for _, key := range list {
			if len(key.NamespaceGrants) == 0 {
				continue
			}
			access, disable := v2Access(key.WorkspaceAccess, key.NamespaceGrants)
			disable = disable && (key.ExpiresAt == nil || key.ExpiresAt.After(now))
			changes = append(changes, accountChange{
				name: "API key " + key.Name, disable: disable,
				apply: func(ctx context.Context) error {
					key.WorkspaceAccess, key.NamespaceGrants = access, nil
					if disable {
						key.ExpiresAt = &now
					}
					return keys.Update(ctx, key)
				},
			})
		}
	}
	accounts := server.ServiceAccountStore()
	list, err := accounts.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range list {
		if len(account.NamespaceGrants) == 0 {
			continue
		}
		access, disable := v2Access(account.WorkspaceAccess, account.NamespaceGrants)
		changes = append(changes, accountChange{
			name: "service account " + account.Name, disable: disable && !account.Disabled,
			apply: func(ctx context.Context) error {
				account.WorkspaceAccess, account.NamespaceGrants = access, nil
				account.Disabled = account.Disabled || disable
				// v3 does not accept an account limited to no workspace,
				// which v2 reads.
				return accounts.Replace(ctx, account)
			},
		})
	}
	return changes, nil
}

// mergeSchedulerState gives v2's one scheduler state the latest tick of
// every known namespace and, for each DAG name, the latest watermark with
// the catch-up slots saved beside it, so v2 runs no slot again that v3 ran
// or skipped. What v2 holds there already takes part. The namespaces' own
// records go aside.
func (u *Undo) mergeSchedulerState(ctx context.Context, known []namespace.Namespace) error {
	v2 := store.NewSchedulerStateStore(persisfile.NewBackend(u.cfg.Paths).Collection(persis.CollectionSchedulerState))
	stores := []*store.SchedulerStateStore{v2}
	for _, ns := range known {
		paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		if err != nil {
			return err
		}
		stores = append(stores, schedulerStateStore(paths))
	}
	merged := &schedulerstate.State{DAGs: make(map[string]schedulerstate.DAGWatermark)}
	slots := make(map[string][]time.Time)
	// latest tells, by DAG name, when the watermark that merged holds came
	// due, and whether its store saved slots of the DAG.
	latest := make(map[string]time.Time)
	for _, s := range stores {
		state, err := s.Load(ctx)
		if err != nil {
			return err
		}
		saved, err := s.LoadCatchup(ctx)
		if err != nil {
			return err
		}
		if state.LastTick.After(merged.LastTick) {
			merged.LastTick = state.LastTick
		}
		for name, wm := range state.DAGs {
			at := wm.LastScheduledTime
			if wm.LastSlot != nil && wm.LastSlot.At.After(at) {
				at = wm.LastSlot.At
			}
			if have, ok := latest[name]; ok && !at.After(have) {
				continue
			}
			latest[name], merged.DAGs[name] = at, wm
			delete(slots, name)
			if saved[name] != nil {
				slots[name] = saved[name]
			}
		}
		for name, at := range saved {
			if _, ok := latest[name]; !ok && slots[name] == nil {
				slots[name] = at
			}
		}
	}
	if merged.LastTick.IsZero() && len(merged.DAGs) == 0 && len(slots) == 0 {
		return nil
	}
	if err := u.held(); err != nil {
		return err
	}
	// The slots go first: a merge stopped after the watermarks would find
	// v2's as late as the namespace's on its next run, and leave the
	// namespace's slots behind.
	if len(slots) > 0 {
		if err := v2.SaveCatchup(ctx, slots); err != nil {
			return err
		}
	}
	return v2.Save(ctx, merged)
}

// v2QueueItem is a queued item as v2 writes it.
type v2QueueItem struct {
	FileName  string          `json:"fileName"`
	DAGRun    ir.DAGRunRef    `json:"dagRun"`
	QueuedAt  time.Time       `json:"queuedAt"`
	Admission json.RawMessage `json:"admission,omitempty"`
}

// returnQueuedRuns puts each run of a known namespace that still waits in a
// server-wide queue back in v2's queue of the same name, under the ID that
// v2 gave it. A run that v3 started left the queue already. The index of a
// queue that gets an item goes, so v2 reads the queue from its items.
func (u *Undo) returnQueuedRuns(ctx context.Context, known []namespace.Namespace) error {
	server := persisfile.NewCollection(persisfile.SharedQueueDir(u.cfg.Paths))
	v2 := persisfile.NewBackend(u.cfg.Paths).Collection(persis.CollectionQueue)
	records, err := listRecords(ctx, server)
	if err != nil {
		return err
	}
	for _, rec := range records {
		queue, id, _ := strings.Cut(rec.ID, "/")
		var item struct {
			v2QueueItem
			Namespace string `json:"namespace"`
			Origin    string `json:"origin"`
		}
		if !strings.HasPrefix(id, "item_") || persis.Decode(rec, &item) != nil ||
			!slices.ContainsFunc(known, func(ns namespace.Namespace) bool {
				return item.Namespace == ns.ID || (item.Namespace == "" && ns.MigratedFrom == "")
			}) {
			continue
		}
		if _, origin, ok := strings.Cut(item.Origin, "/"); ok {
			id = origin
		}
		item.FileName = id + ".json"
		data, err := persis.Encode(item.v2QueueItem)
		if err != nil {
			return err
		}
		if err := u.held(); err != nil {
			return err
		}
		err = v2.Create(ctx, &persis.Record{ID: queue + "/" + id, Data: data, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt})
		if err != nil && !errors.Is(err, persis.ErrConflict) {
			return err
		}
		for _, drop := range []struct {
			col persis.Collection
			id  string
		}{{v2, queue + "/.queue-index"}, {server, rec.ID}} {
			if err := u.held(); err != nil {
				return err
			}
			if err := drop.col.Delete(ctx, drop.id); err != nil && !errors.Is(err, persis.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

// giveConnectionsWorkspace names, in each connection of the stores on paths,
// the workspace that v2 finds it under. v3 names the namespace in a
// connection that it makes or changes.
func (u *Undo) giveConnectionsWorkspace(ctx context.Context, paths config.NamespacePaths, workspace string) error {
	col := persisfile.NewCollection(persisfile.WorkspaceConnectionDirs(u.cfg, workspace, paths)[0].Dir, persisfile.WithIndentedJSON())
	records, err := listRecords(ctx, col)
	if err != nil {
		return err
	}
	want, _ := json.Marshal(workspace)
	for _, rec := range records {
		var fields map[string]json.RawMessage
		if json.Unmarshal(rec.Data, &fields) != nil || bytes.Equal(fields["workspace"], want) {
			continue
		}
		fields["workspace"] = want
		data, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if err := u.held(); err != nil {
			return err
		}
		if err := col.CompareAndSwap(ctx, rec.ID, rec.Data, data); err != nil {
			return err
		}
	}
	return nil
}
