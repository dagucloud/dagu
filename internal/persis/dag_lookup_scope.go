// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"sync"
	"time"
)

type dagLookupScopeKey struct{}

// dagLookupScope holds what the DAG lookups of one scope read once.
type dagLookupScope struct {
	mu     sync.Mutex
	values map[any]any
}

// WithDAGLookupScope returns a context whose DAG lookups share what they
// read, such as a walk of the DAG directory, until the context is dropped.
// It is for a short read of several DAGs that writes none.
func WithDAGLookupScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, dagLookupScopeKey{}, &dagLookupScope{values: map[any]any{}})
}

// SharedDAGLookup returns what load reads for key, calling load once per
// DAG lookup scope of ctx. Without a scope, it calls load. A failed load is
// not kept.
func SharedDAGLookup[T any](ctx context.Context, key any, load func() (T, error)) (T, error) {
	scope, ok := ctx.Value(dagLookupScopeKey{}).(*dagLookupScope)
	if !ok {
		return load()
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if v, ok := scope.values[key]; ok {
		return v.(T), nil
	}
	v, err := load()
	if err == nil {
		scope.values[key] = v
	}
	return v, err
}

type recentDAGLookupsKey struct{}

// WithRecentDAGLookups lets frequent lookups share a DAG listing up to maxAge old, so they can miss a file added since.
func WithRecentDAGLookups(ctx context.Context, maxAge time.Duration) context.Context {
	return context.WithValue(ctx, recentDAGLookupsKey{}, maxAge)
}

// RecentDAGLookups returns the maxAge of WithRecentDAGLookups, or 0 when lookups need a current listing.
func RecentDAGLookups(ctx context.Context) time.Duration {
	maxAge, _ := ctx.Value(recentDAGLookupsKey{}).(time.Duration)
	return maxAge
}
