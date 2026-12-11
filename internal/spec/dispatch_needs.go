// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// DispatchDefinition is the definition of a run as a dispatched task carries
// it.
type DispatchDefinition struct {
	// Name is the task's target.
	Name       string
	YAML       []byte
	BaseConfig []byte
	// Queue is the queue the run was admitted to; empty for none.
	Queue string
	// NodeStep is the command step with nodes that the run runs alone;
	// empty for a run of the whole definition.
	NodeStep string
}

// LoadDispatchDefinition loads d to read what its run needs of a worker. The
// load does no I/O and has no side effect: it runs no eval, fetches no
// schema, reads no skill and resolves no queue.
func LoadDispatchDefinition(ctx context.Context, d DispatchDefinition) (*ir.DAG, error) {
	opts := []LoadOption{
		WithName(d.Name), WithoutEval(), SkipSchemaValidation(), SkipSkillRead(),
		WithQueue(d.Queue), DeferQueue(),
	}
	if len(d.BaseConfig) > 0 {
		opts = append(opts, WithBaseConfigContent(d.BaseConfig))
	}
	return LoadYAML(ctx, d.YAML, opts...)
}

// RunNeedsSandbox reports whether a run of dag, or of its command step with
// nodes nodeStep when one is named, needs a worker with a sandbox mode (Spec
// 092). A step that dag does not hold counts as needing one.
func RunNeedsSandbox(dag *ir.DAG, nodeStep string) bool {
	if nodeStep == "" {
		return dag.NeedsSandbox()
	}
	child, err := dag.NodeStepChild(nodeStep)
	return err != nil || child.NeedsSandbox()
}

// DispatchNeedsSandbox reports whether the run of d needs a worker with a
// sandbox mode. A definition that does not load counts as needing one, so an
// unknown need never reads as trusted.
func DispatchNeedsSandbox(ctx context.Context, d DispatchDefinition) bool {
	dag, err := LoadDispatchDefinition(ctx, d)
	return err != nil || RunNeedsSandbox(dag, d.NodeStep)
}
