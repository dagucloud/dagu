// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deniedStepSecrets struct{}

func (deniedStepSecrets) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return "", errors.New("PermissionDenied")
}

// Spec 103, "Resolution": a failed fetch fails the step closed. The context
// that the step keeps holds no secret that the step does not get.
func TestStepSecretFetchFailsClosed(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		Name:            "fetch",
		SecretStepScope: true,
		Secrets:         []secretref.Ref{{Name: "REG", Ref: "prod/reg"}, {Name: "OTHER", Provider: "env", Key: "X"}},
		Steps:           []ir.Step{{Name: "push", Secrets: []string{"REG"}}},
	}
	runSecrets := runctx.NewRunSecrets(nil, []secretref.Ref{dag.Secrets[0]}, deniedStepSecrets{})
	ctx := NewContext(context.Background(), dag, "run-1", "",
		WithSecrets([]string{"OTHER=other-value"}), WithRunSecrets(runSecrets))

	stepCtx, err := withStepSecretContext(ctx, dag.Steps[0])
	require.Error(t, err)
	assert.Contains(t, err.Error(), `step "push": secret "REG"`)
	_, held := GetDAGContext(stepCtx).EnvScope.Get("OTHER")
	assert.False(t, held, "the step does not list OTHER")
}
