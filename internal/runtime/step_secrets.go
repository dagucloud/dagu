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
// step gets.
func stepDAGContext(ctx context.Context, step ir.Step) Context {
	return GetDAGContext(ctx).StepContext(step)
}

// withStepSecretContext returns ctx with the run context of the step: the
// scope keeps only the secrets that the step gets.
func withStepSecretContext(ctx context.Context, step ir.Step) context.Context {
	return WithDAGContext(ctx, stepDAGContext(ctx, step))
}

// dagOnlyEnv returns e with every secret of the run, for a DAG-level value
// that only Dagu reads and never hands to the step, such as the SMTP login
// (Spec 103).
func (e Env) dagOnlyEnv() Env {
	e.Scope = runctx.WithWithheldSecrets(e.Scope)
	return e
}
