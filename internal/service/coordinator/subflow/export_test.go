// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// LoadInProcessDAG loads the child DAG of req as Local.Run does, and removes
// the workspace it extracted.
func LoadInProcessDAG(ctx context.Context, req executor.SubWorkflowRequest) (*ir.DAG, error) {
	dag, workspace, err := loadInProcessDAG(ctx, req)
	workspace.cleanup()
	return dag, err
}

// WithUnavailableLimit sets how long a wait keeps going while no coordinator
// can serve it.
func WithUnavailableLimit(limit time.Duration) Option {
	return func(r *Runner) {
		r.unavailableLimit = limit
	}
}
