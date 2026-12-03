// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// Spec 103, "Step secrets". The run context keeps the secrets of the run.
// Each step sees a copy of it whose scope holds only the secrets that the step
// gets, so that neither the expansion of ${NAME} nor the variables of a process
// reach another secret. Masking still uses every secret of the run.

// stepDAGContext returns the run context of the step with the scope that the
// step gets. It makes no request for a deferred registry secret.
func stepDAGContext(ctx context.Context, step ir.Step) Context {
	rCtx, _ := GetDAGContext(ctx).StepContextWithDeferred(ctx, step, false)
	return rCtx
}

// withStepSecretContext returns ctx with the run context of the step: the
// scope keeps only the secrets that the step gets, and the step fetches each
// deferred registry secret of its list. A failed fetch fails the step; the
// error names the step and the secret and has no value, and the returned
// context still keeps only the secrets that the step gets.
func withStepSecretContext(ctx context.Context, step ir.Step) (context.Context, error) {
	stepCtx, err := GetDAGContext(ctx).StepContextWithDeferred(ctx, step, true)
	return WithDAGContext(ctx, stepCtx), err
}

// withSharedSecretContext returns ctx with the run context for a DAG-level
// value that reaches a process outside any step, such as a DAG precondition:
// in a DAG with step scope its scope holds no secret (Spec 103).
func withSharedSecretContext(ctx context.Context) context.Context {
	rCtx := GetDAGContext(ctx)
	if !rCtx.DAG.HasSecretStepScope() {
		return ctx
	}
	ctx = WithDAGContext(ctx, rCtx.SharedContext())
	return WithEnv(ctx, NewEnv(ctx, ir.Step{}))
}

// dagOnlyEnv returns e with every secret of the run, for a DAG-level value
// that only Dagu reads and never hands to the step, such as the SMTP login
// (Spec 103).
func (e Env) dagOnlyEnv() Env {
	e.Scope = runctx.WithWithheldSecrets(e.Scope)
	return e
}
