// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const webhookPayloadFile = "WEBHOOK_PAYLOAD_FILE"

// stepPayload is what a webhook run's steps see of the request body.
type stepPayload struct {
	// params are the params the steps get as environment variables.
	params []string
	// fileEnv is the WEBHOOK_PAYLOAD_FILE entry, empty for a run without a
	// webhook body.
	fileEnv string
	// cleanup removes the payload file.
	cleanup func()
}

// webhookPayload gives a webhook run's steps the body as a file. A body that
// ir.WithheldParam withholds is left out of the steps' params too, so it
// reaches them only as the file. A run without a webhook body gets its params
// as they are.
func webhookPayload(params []string) (stepPayload, error) {
	prefix := ir.WebhookPayloadParam + "="
	i := slices.IndexFunc(params, func(p string) bool { return strings.HasPrefix(p, prefix) })
	if i < 0 {
		return stepPayload{params: params, cleanup: func() {}}, nil
	}
	dir, err := os.MkdirTemp("", "dagu-webhook-")
	if err != nil {
		return stepPayload{}, fmt.Errorf("failed to create webhook payload directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "payload")
	payload := strings.TrimPrefix(params[i], prefix)
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		cleanup()
		return stepPayload{}, fmt.Errorf("failed to write webhook payload file: %w", err)
	}
	result := stepPayload{params: params, fileEnv: webhookPayloadFile + "=" + path, cleanup: cleanup}
	if ir.WithheldParam(ir.WebhookPayloadParam, payload) {
		result.params = slices.Delete(slices.Clone(params), i, i+1)
	}
	return result, nil
}
