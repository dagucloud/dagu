// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2apub

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ValidatingResolver resolves the DAG of a publishing file with load, and
// requires it to be valid.
func ValidatingResolver(load Resolver) Resolver {
	return func(ctx context.Context, name string) (*ir.DAG, error) {
		dag, err := load(ctx, name)
		if err != nil {
			return nil, err
		}
		if len(dag.Steps) == 0 {
			return nil, errors.New("DAG has no steps")
		}
		for name, local := range dag.LocalDAGs {
			if len(local.Steps) == 0 {
				return nil, fmt.Errorf("local DAG %q has no steps", name)
			}
		}
		if err := dag.Validate(); err != nil {
			return nil, fmt.Errorf("invalid DAG: %w", err)
		}
		return dag, nil
	}
}
