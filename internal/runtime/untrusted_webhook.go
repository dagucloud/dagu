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
	env, ok := LookupEnv(ctx)
	if !ok {
		return ctx, nil
	}
	updated, changed, err := remapUntrustedWebhookPayloadEnv(env, session.ShareReadOnlyCopy)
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
	shareCopy func(name, path string) (string, error),
) (Env, bool, error) {
	if env.Scope == nil {
		return env, false, nil
	}
	entry, ok := env.Scope.GetEntry(webhookPayloadFileEnv)
	if !ok || entry.Value == "" {
		return env, false, nil
	}
	// Only share payload paths supplied via DAG or step configuration (such as
	// agent webhook triggers), not inherited host env or untrusted step outputs.
	if entry.Source != cmnvalue.EnvSourceDAGEnv && entry.Source != cmnvalue.EnvSourceStepEnv {
		return env, false, nil
	}
	copied, err := shareCopy(webhookPayloadCopyName, entry.Value)
	if err != nil {
		return env, false, err
	}
	if copied == "" || copied == entry.Value {
		return env, false, nil
	}
	env.Scope = env.Scope.WithEntry(webhookPayloadFileEnv, copied, cmnvalue.EnvSourceStepEnv)
	return env, true, nil
}
