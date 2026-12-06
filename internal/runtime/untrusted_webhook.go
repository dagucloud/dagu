// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

const (
	webhookPayloadFileEnv  = "WEBHOOK_PAYLOAD_FILE"
	webhookPayloadCopyName = "webhook-payload"
)

func shareUntrustedWebhookPayload(ctx context.Context, session *untrusted.Step) (context.Context, error) {
	if !session.Isolated() {
		return ctx, nil
	}
	workerPath := GetDAGContext(ctx).WebhookPayloadFile
	if workerPath == "" {
		return ctx, nil
	}
	env, ok := LookupEnv(ctx)
	if !ok {
		return ctx, nil
	}
	updated, changed, err := remapUntrustedWebhookPayloadEnv(env, workerPath, session.ShareReadOnlyCopy)
	if err != nil {
		return ctx, errors.Join(err, session.End(ctx))
	}
	if !changed {
		return ctx, nil
	}
	return WithEnv(ctx, updated), nil
}

func remapUntrustedWebhookPayloadEnv(
	env Env,
	workerPath string,
	shareCopy func(name, path string) (string, error),
) (Env, bool, error) {
	if workerPath == "" || env.Scope == nil {
		return env, false, nil
	}
	// Bind sharing strictly to the worker-created WebhookPayloadFile path from
	// the run context so workflow env vars or untrusted step outputs cannot
	// point WEBHOOK_PAYLOAD_FILE at another worker file.
	current, ok := env.Scope.Get(webhookPayloadFileEnv)
	if !ok || current != workerPath {
		return env, false, nil
	}
	copied, err := shareCopy(webhookPayloadCopyName, workerPath)
	if err != nil {
		return env, false, err
	}
	if copied == "" || copied == workerPath {
		return env, false, nil
	}
	env.Scope = env.Scope.WithEntry(webhookPayloadFileEnv, copied, cmnvalue.EnvSourceStepEnv)
	return env, true, nil
}
