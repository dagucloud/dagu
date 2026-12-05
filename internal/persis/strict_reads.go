// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import "context"

type strictReadsKey struct{}

// WithStrictReads returns ctx under which a store's list that otherwise
// leaves out a record it cannot read fails instead.
func WithStrictReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, strictReadsKey{}, true)
}

// StrictReads reports whether ctx asks a list to fail on a record it
// cannot read.
func StrictReads(ctx context.Context) bool {
	strict, _ := ctx.Value(strictReadsKey{}).(bool)
	return strict
}
