// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemapUntrustedWebhookPayloadEnv(t *testing.T) {
	t.Parallel()

	t.Run("RemapsDAGAndStepPayloadPaths", func(t *testing.T) {
		t.Parallel()

		for name, source := range map[string]cmnvalue.EnvSource{
			"dag":  cmnvalue.EnvSourceDAGEnv,
			"step": cmnvalue.EnvSourceStepEnv,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				scope := cmnvalue.NewEnvScope(nil, false).
					WithEntry("WEBHOOK_PAYLOAD_FILE", "/tmp/dagu-webhook-1/payload", source).
					WithEntry("OTHER", "kept", cmnvalue.EnvSourceDAGEnv)

				var gotName, gotPath string
				updated, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: scope}, func(name, path string) (string, error) {
					gotName, gotPath = name, path
					return "/tmp/dagu-untrusted-1/webhook-payload", nil
				})
				require.NoError(t, err)
				assert.True(t, changed)
				assert.Equal(t, webhookPayloadCopyName, gotName)
				assert.Equal(t, "/tmp/dagu-webhook-1/payload", gotPath)

				got, ok := updated.Scope.Get(webhookPayloadFileEnv)
				require.True(t, ok)
				assert.Equal(t, "/tmp/dagu-untrusted-1/webhook-payload", got)
				assert.Contains(t, updated.AllEnvs(), "WEBHOOK_PAYLOAD_FILE=/tmp/dagu-untrusted-1/webhook-payload")
				assert.Contains(t, updated.AllEnvs(), "OTHER=kept")
			})
		}
	})

	t.Run("SkipsUnsetOrNonWorkflowSources", func(t *testing.T) {
		t.Parallel()

		failIfCalled := func(_, _ string) (string, error) {
			return "", errors.New("should not share")
		}

		for name, scope := range map[string]*cmnvalue.EnvScope{
			"nil scope":   nil,
			"missing":     cmnvalue.NewEnvScope(nil, false),
			"empty":       cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "", cmnvalue.EnvSourceDAGEnv),
			"os env":      cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/host/file", cmnvalue.EnvSourceOS),
			"step output": cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/etc/passwd", cmnvalue.EnvSourceOutput),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: scope}, failIfCalled)
				require.NoError(t, err)
				assert.False(t, changed)
			})
		}
	})

	t.Run("ReturnsShareErrorWithoutMutatingScope", func(t *testing.T) {
		t.Parallel()

		scope := cmnvalue.NewEnvScope(nil, false).
			WithEntry(webhookPayloadFileEnv, "/tmp/dagu-webhook-1/payload", cmnvalue.EnvSourceDAGEnv)
		shareErr := errors.New("copy failed")

		updated, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: scope}, func(_, _ string) (string, error) {
			return "", shareErr
		})
		require.ErrorIs(t, err, shareErr)
		assert.False(t, changed)
		got, _ := updated.Scope.Get(webhookPayloadFileEnv)
		assert.Equal(t, "/tmp/dagu-webhook-1/payload", got)
	})
}

func TestShareUntrustedWebhookPayloadNoOpWithoutIsolation(t *testing.T) {
	t.Parallel()

	session, err := untrusted.Begin(context.Background(), untrusted.Request{
		StepName: "verify",
		Config:   config.UntrustedConfig{IsolationOff: true},
		Log:      io.Discard,
	})
	require.NoError(t, err)
	defer func() { _ = session.End(context.Background()) }()

	scope := cmnvalue.NewEnvScope(nil, false).
		WithEntry(webhookPayloadFileEnv, "/tmp/dagu-webhook-1/payload", cmnvalue.EnvSourceDAGEnv)
	ctx := WithEnv(context.Background(), Env{Scope: scope})

	gotCtx, err := shareUntrustedWebhookPayload(ctx, session)
	require.NoError(t, err)
	got, ok := GetEnv(gotCtx).Scope.Get(webhookPayloadFileEnv)
	require.True(t, ok)
	assert.Equal(t, "/tmp/dagu-webhook-1/payload", got)
}
