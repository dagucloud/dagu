// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// CreateNamespaceWithLock lets tests control when the lifecycle lock is lost.
var CreateNamespaceWithLock = createNamespace

// WatchedRegistry calls OnCreate as soon as Create registers a namespace,
// the moment the registry watch of a server may first see it.
type WatchedRegistry struct {
	namespace.Registry
	OnCreate func()
}

func (r WatchedRegistry) Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	created, err := r.Registry.Create(ctx, in)
	if err == nil {
		r.OnCreate()
	}
	return created, err
}

// SetOpenRetryForTest sets the first wait before c opens failed stores
// again; each later wait doubles. It must be called before Run.
func (c *NamespaceStoreCache) SetOpenRetryForTest(wait time.Duration) {
	c.retryMin = wait
}

// SetReleaseWait sets how long and how often a delete waits for processes
// to release a namespace, until t ends.
func SetReleaseWait(t *testing.T, timeout, poll time.Duration) {
	t.Helper()
	prevTimeout, prevPoll := releaseTimeout, releasePollInterval
	releaseTimeout, releasePollInterval = timeout, poll
	t.Cleanup(func() { releaseTimeout, releasePollInterval = prevTimeout, prevPoll })
}

// SetLifecycleLockWait sets how long a create or delete waits for another
// one, until t ends.
func SetLifecycleLockWait(t *testing.T, wait time.Duration) {
	t.Helper()
	prev := lifecycleLockWait
	lifecycleLockWait = wait
	t.Cleanup(func() { lifecycleLockWait = prev })
}

// VisitRecordIDs calls visit with the ID of each record that a listing of
// prefix reaches, in the order it reaches them.
func (c *Collection) VisitRecordIDs(prefix string, visit func(id string)) error {
	return c.walkRecords(prefix, func(_, _, id string) error {
		visit(id)
		return nil
	})
}
