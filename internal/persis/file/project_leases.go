// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

// Collections of the leases and active-run records of the runs of projects
// other than the default project's own DAGs. A coordinator that predates
// projects reads only the default collections, so it never looks such a
// run up among the default project's runs, finds it missing, and drops its
// lease.
const (
	collectionProjectDAGRunLeases          = "project_dag_run_leases"
	collectionProjectActiveDistributedRuns = "project_active_distributed_runs"
)

// newLeaseStores returns the lease and active-run stores of the server:
// one of each while projects are off, and split ones while they are on.
func newLeaseStores(cfg *config.Config, backend *Backend) (dispatch.DAGRunLeaseStore, dispatch.ActiveDistributedRunStore) {
	leases := store.NewDAGRunLeaseStore(backend.Collection(persis.CollectionDAGRunLeases))
	activeRuns := store.NewActiveDistributedRunStore(backend.Collection(persis.CollectionActiveDistributedRuns))
	if !cfg.ProjectsEnabled {
		return leases, activeRuns
	}
	splitLeaseStore := &splitLeases{
		defaults: leases,
		projects: store.NewDAGRunLeaseStore(backend.Collection(collectionProjectDAGRunLeases)),
	}
	splitActiveRunStore := &splitActiveRuns{
		defaults: activeRuns,
		projects: store.NewActiveDistributedRunStore(backend.Collection(collectionProjectActiveDistributedRuns)),
	}
	return splitLeaseStore, splitActiveRunStore
}

// splitLeases keeps the leases of the default project's own DAGs' runs in
// one store and every other project's in another. Attempt keys name the
// attempt ID, so a key is in one store at most.
type splitLeases struct {
	defaults, projects dispatch.DAGRunLeaseStore
}

var _ dispatch.DAGRunLeaseStore = (*splitLeases)(nil)

func (s *splitLeases) of(scope dispatch.ProjectScope) dispatch.DAGRunLeaseStore {
	if scope == (dispatch.ProjectScope{}) {
		return s.defaults
	}
	return s.projects
}

func (s *splitLeases) Upsert(ctx context.Context, lease dispatch.DAGRunLease) error {
	return s.of(lease.Project).Upsert(ctx, lease)
}

func (s *splitLeases) Touch(ctx context.Context, attemptKey string, observedAt time.Time) error {
	err := s.defaults.Touch(ctx, attemptKey, observedAt)
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return s.projects.Touch(ctx, attemptKey, observedAt)
	}
	return err
}

func (s *splitLeases) Delete(ctx context.Context, attemptKey string) error {
	return deleteBoth(s.defaults.Delete(ctx, attemptKey), func() error { return s.projects.Delete(ctx, attemptKey) })
}

func (s *splitLeases) Get(ctx context.Context, attemptKey string) (*dispatch.DAGRunLease, error) {
	lease, err := s.defaults.Get(ctx, attemptKey)
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return s.projects.Get(ctx, attemptKey)
	}
	return lease, err
}

func (s *splitLeases) ListByQueue(ctx context.Context, queueName string) ([]dispatch.DAGRunLease, error) {
	return listBoth(s.defaults, s.projects, func(leases dispatch.DAGRunLeaseStore) ([]dispatch.DAGRunLease, error) {
		return leases.ListByQueue(ctx, queueName)
	})
}

func (s *splitLeases) ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error) {
	return listBoth(s.defaults, s.projects, func(leases dispatch.DAGRunLeaseStore) ([]dispatch.DAGRunLease, error) {
		return leases.ListAll(ctx)
	})
}

func (s *splitLeases) RequestStop(ctx context.Context, attemptKey, certificateID string) (bool, error) {
	stopped, err := s.defaults.RequestStop(ctx, attemptKey, certificateID)
	if err != nil || stopped {
		return stopped, err
	}
	return s.projects.RequestStop(ctx, attemptKey, certificateID)
}

// splitActiveRuns keeps the active-run records of the default project's
// own DAGs' runs in one store and every other project's in another.
type splitActiveRuns struct {
	defaults, projects dispatch.ActiveDistributedRunStore
}

var _ dispatch.ActiveDistributedRunStore = (*splitActiveRuns)(nil)

func (s *splitActiveRuns) Upsert(ctx context.Context, record dispatch.ActiveDistributedRun) error {
	if record.Project == (dispatch.ProjectScope{}) {
		return s.defaults.Upsert(ctx, record)
	}
	return s.projects.Upsert(ctx, record)
}

func (s *splitActiveRuns) Delete(ctx context.Context, attemptKey string) error {
	return deleteBoth(s.defaults.Delete(ctx, attemptKey), func() error { return s.projects.Delete(ctx, attemptKey) })
}

func (s *splitActiveRuns) Get(ctx context.Context, attemptKey string) (*dispatch.ActiveDistributedRun, error) {
	record, err := s.defaults.Get(ctx, attemptKey)
	if errors.Is(err, dispatch.ErrActiveRunNotFound) {
		return s.projects.Get(ctx, attemptKey)
	}
	return record, err
}

func (s *splitActiveRuns) ListAll(ctx context.Context) ([]dispatch.ActiveDistributedRun, error) {
	return listBoth(s.defaults, s.projects, func(records dispatch.ActiveDistributedRunStore) ([]dispatch.ActiveDistributedRun, error) {
		return records.ListAll(ctx)
	})
}

// deleteBoth finishes a delete from two stores, the first of which
// answered first: it fails as a store does only when the record is in
// neither, or a store failed otherwise.
func deleteBoth(first error, second func() error) error {
	if first != nil && !errors.Is(first, persis.ErrNotFound) {
		return first
	}
	err := second()
	if errors.Is(err, persis.ErrNotFound) && first == nil {
		return nil
	}
	return err
}

// listBoth concatenates what list returns for each of two stores.
func listBoth[S, T any](first, second S, list func(S) ([]T, error)) ([]T, error) {
	firstItems, err := list(first)
	if err != nil {
		return nil, err
	}
	secondItems, err := list(second)
	if err != nil {
		return nil, err
	}
	return append(firstItems, secondItems...), nil
}
