// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
)

// collectionProjectDispatchTasks holds the dispatch tasks and queue
// admissions of the runs of projects other than the default project's own
// DAGs, apart from the default ones. A coordinator that predates projects
// reads only the default collection, so it never claims such a task and
// hands it to a worker as a default-project task.
const collectionProjectDispatchTasks = "project_dispatch_tasks"

// splitDispatchTasks keeps the default project's own DAGs' dispatch tasks
// in one store and every other project's in another.
//
//	scope zero  -> defaults   <data>/distributed/{pending,claims,admissions}
//	other scope -> projects   <data>/distributed/projects/...
type splitDispatchTasks struct {
	defaults *store.DispatchTaskStore
	projects *store.DispatchTaskStore
	// claims alternates which store a worker with projects claims from
	// first, so neither store's tasks wait behind the other's.
	claims atomic.Uint64
}

var (
	_ dispatch.DispatchTaskStore      = (*splitDispatchTasks)(nil)
	_ dispatch.DispatchAdmissionStore = (*splitDispatchTasks)(nil)
)

// of returns the store of the tasks of scope's runs.
func (s *splitDispatchTasks) of(scope dispatch.ProjectScope) *store.DispatchTaskStore {
	if scope == (dispatch.ProjectScope{}) {
		return s.defaults
	}
	return s.projects
}

// both returns the two stores.
func (s *splitDispatchTasks) both() [2]*store.DispatchTaskStore {
	return [2]*store.DispatchTaskStore{s.defaults, s.projects}
}

func (s *splitDispatchTasks) Enqueue(ctx context.Context, task *dispatch.DispatchTask) error {
	return s.of(task.Project).Enqueue(ctx, task)
}

func (s *splitDispatchTasks) ClaimNext(ctx context.Context, claim dispatch.DispatchTaskClaim) (*dispatch.ClaimedDispatchTask, error) {
	if !claim.Projects {
		return s.defaults.ClaimNext(ctx, claim)
	}
	order := s.both()
	if s.claims.Add(1)%2 == 0 {
		order[0], order[1] = order[1], order[0]
	}
	for _, tasks := range order {
		claimed, err := tasks.ClaimNext(ctx, claim)
		if err != nil || claimed != nil {
			return claimed, err
		}
	}
	return nil, nil
}

// byToken calls fn with the store holding the claim or reservation token,
// trying the default store first. notFound is the error a store returns
// when it holds no such token.
func (s *splitDispatchTasks) byToken(notFound error, fn func(*store.DispatchTaskStore) error) error {
	err := fn(s.defaults)
	if errors.Is(err, notFound) {
		return fn(s.projects)
	}
	return err
}

func (s *splitDispatchTasks) GetClaim(ctx context.Context, claimToken string) (*dispatch.ClaimedDispatchTask, error) {
	var claimed *dispatch.ClaimedDispatchTask
	err := s.byToken(dispatch.ErrDispatchTaskNotFound, func(tasks *store.DispatchTaskStore) error {
		var err error
		claimed, err = tasks.GetClaim(ctx, claimToken)
		return err
	})
	return claimed, err
}

func (s *splitDispatchTasks) ReleaseClaim(ctx context.Context, claimToken string) error {
	return s.byToken(dispatch.ErrDispatchTaskNotFound, func(tasks *store.DispatchTaskStore) error {
		return tasks.ReleaseClaim(ctx, claimToken)
	})
}

func (s *splitDispatchTasks) DeleteClaim(ctx context.Context, claimToken string) error {
	for _, tasks := range s.both() {
		if err := tasks.DeleteClaim(ctx, claimToken); err != nil {
			return err
		}
	}
	return nil
}

func (s *splitDispatchTasks) MarkClaimLeasing(ctx context.Context, claimToken string) error {
	return s.byToken(dispatch.ErrDispatchTaskNotFound, func(tasks *store.DispatchTaskStore) error {
		return tasks.MarkClaimLeasing(ctx, claimToken)
	})
}

func (s *splitDispatchTasks) ListBundleDigests(ctx context.Context) ([]string, error) {
	var digests []string
	for _, tasks := range s.both() {
		listed, err := tasks.ListBundleDigests(ctx)
		if err != nil {
			return nil, err
		}
		digests = append(digests, listed...)
	}
	return digests, nil
}

func (s *splitDispatchTasks) CountOutstandingByQueue(ctx context.Context, scope dispatch.ProjectScope, queueName string, claimTimeout time.Duration) (int, error) {
	return s.of(scope).CountOutstandingByQueue(ctx, scope, queueName, claimTimeout)
}

// anyOf reports whether fn reports true for either store.
func (s *splitDispatchTasks) anyOf(fn func(*store.DispatchTaskStore) (bool, error)) (bool, error) {
	for _, tasks := range s.both() {
		found, err := fn(tasks)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func (s *splitDispatchTasks) HasOutstandingAttempt(ctx context.Context, attemptKey string, claimTimeout time.Duration) (bool, error) {
	return s.anyOf(func(tasks *store.DispatchTaskStore) (bool, error) {
		return tasks.HasOutstandingAttempt(ctx, attemptKey, claimTimeout)
	})
}

func (s *splitDispatchTasks) HasOutstandingAttemptUncached(ctx context.Context, attemptKey string) (bool, error) {
	return s.anyOf(func(tasks *store.DispatchTaskStore) (bool, error) {
		return tasks.HasOutstandingAttemptUncached(ctx, attemptKey)
	})
}

func (s *splitDispatchTasks) HasProjectTask(ctx context.Context, projectID string) (bool, error) {
	return s.projects.HasProjectTask(ctx, projectID)
}

// listBoth concatenates the tasks fn lists from each store.
func (s *splitDispatchTasks) listBoth(fn func(*store.DispatchTaskStore) ([]*dispatch.DispatchTask, error)) ([]*dispatch.DispatchTask, error) {
	var listed []*dispatch.DispatchTask
	for _, tasks := range s.both() {
		part, err := fn(tasks)
		if err != nil {
			return nil, err
		}
		listed = append(listed, part...)
	}
	return listed, nil
}

func (s *splitDispatchTasks) ListExpiredHeld(ctx context.Context, now time.Time) ([]*dispatch.DispatchTask, error) {
	return s.listBoth(func(tasks *store.DispatchTaskStore) ([]*dispatch.DispatchTask, error) {
		return tasks.ListExpiredHeld(ctx, now)
	})
}

func (s *splitDispatchTasks) ListStalePending(ctx context.Context, cutoff time.Time) ([]*dispatch.DispatchTask, error) {
	return s.listBoth(func(tasks *store.DispatchTaskStore) ([]*dispatch.DispatchTask, error) {
		return tasks.ListStalePending(ctx, cutoff)
	})
}

func (s *splitDispatchTasks) ListBoundPending(ctx context.Context, cutoff time.Time) ([]*dispatch.DispatchTask, error) {
	return s.listBoth(func(tasks *store.DispatchTaskStore) ([]*dispatch.DispatchTask, error) {
		return tasks.ListBoundPending(ctx, cutoff)
	})
}

func (s *splitDispatchTasks) ExpirePending(ctx context.Context, attemptKey, reason string, cutoff, now time.Time) (bool, error) {
	return s.anyOf(func(tasks *store.DispatchTaskStore) (bool, error) {
		return tasks.ExpirePending(ctx, attemptKey, reason, cutoff, now)
	})
}

func (s *splitDispatchTasks) DeletePending(ctx context.Context, attemptKey string) error {
	for _, tasks := range s.both() {
		if err := tasks.DeletePending(ctx, attemptKey); err != nil {
			return err
		}
	}
	return nil
}

func (s *splitDispatchTasks) ReserveAdmission(ctx context.Context, req dispatch.DispatchAdmissionRequest) (*dispatch.DispatchAdmissionDecision, error) {
	return s.of(req.Project).ReserveAdmission(ctx, req)
}

func (s *splitDispatchTasks) BindAdmission(ctx context.Context, req dispatch.DispatchAdmissionBindRequest) error {
	if req.Task == nil {
		return s.defaults.BindAdmission(ctx, req)
	}
	return s.of(req.Task.Project).BindAdmission(ctx, req)
}

func (s *splitDispatchTasks) ReleaseAdmissionToken(ctx context.Context, reservationToken string) error {
	return s.byToken(dispatch.ErrDispatchAdmissionNotFound, func(tasks *store.DispatchTaskStore) error {
		return tasks.ReleaseAdmissionToken(ctx, reservationToken)
	})
}

func (s *splitDispatchTasks) FinalizeAdmissionAttempt(ctx context.Context, attemptKey string) error {
	for _, tasks := range s.both() {
		if err := tasks.FinalizeAdmissionAttempt(ctx, attemptKey); err != nil {
			return err
		}
	}
	return nil
}

func (s *splitDispatchTasks) CleanupAdmissions(ctx context.Context, staleThreshold time.Duration) error {
	for _, tasks := range s.both() {
		if err := tasks.CleanupAdmissions(ctx, staleThreshold); err != nil {
			return err
		}
	}
	return nil
}

// newDispatchTaskStore returns the dispatch task store of the server: one
// store while projects are off, and the split store while they are on.
func newDispatchTaskStore(
	cfg *config.Config,
	backend *Backend,
	leases dispatch.DAGRunLeaseStore,
	activeRuns dispatch.ActiveDistributedRunStore,
	bundles *workspacebundle.Store,
) dispatch.DispatchTaskStore {
	open := func(collection string) *store.DispatchTaskStore {
		return store.NewDispatchTaskStore(
			backend.Collection(collection),
			store.WithDispatchAdmissionLiveness(leases, activeRuns),
			store.WithDispatchTransitionLock(bundles.WithLock),
		)
	}
	defaults := open(persis.CollectionDispatchTasks)
	if !cfg.ProjectsEnabled {
		return defaults
	}
	return &splitDispatchTasks{defaults: defaults, projects: open(collectionProjectDispatchTasks)}
}
