// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import "context"

type writeGuardKey struct{}

// WithWriteGuard returns ctx carrying guard. A [Collection] calls it in
// Create and CompareAndSwap under the record's lock, once the new record is
// staged, right before it becomes visible, and writes nothing when it
// fails, so a writer whose own lease lapsed meanwhile publishes nothing.
func WithWriteGuard(ctx context.Context, guard func() error) context.Context {
	return context.WithValue(ctx, writeGuardKey{}, guard)
}

// CheckWriteGuard calls the guard that ctx carries, if any.
func CheckWriteGuard(ctx context.Context) error {
	if guard, ok := ctx.Value(writeGuardKey{}).(func() error); ok {
		return guard()
	}
	return nil
}
