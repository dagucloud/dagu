// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	webhookPayloadParam = "WEBHOOK_PAYLOAD"
	webhookPayloadFile  = "WEBHOOK_PAYLOAD_FILE"
)

// stepPayload is what a webhook run's steps see of the request body.
type stepPayload struct {
	// dag is the DAG the steps run with.
	dag *ir.DAG
	// params are the params the steps get as environment variables.
	params []string
	// fileEnv is the WEBHOOK_PAYLOAD_FILE entry, empty for a run without a
	// webhook body.
	fileEnv string
	// cleanup removes the payload file.
	cleanup func()
}

// webhookPayload gives a webhook run's steps the body as a file, since one
// environment variable holds only so much, and no NUL byte. When the body
// would not fit in a variable, the steps get it by no other way: their params
// leave it out, a reference to it or to the params resolves without it, and
// a DAG env entry holding a NUL byte is emptied, since starting a step with
// it would fail. A run without a webhook body gets its DAG as it is.
func webhookPayload(dag *ir.DAG) (stepPayload, error) {
	params := dag.Params
	i := slices.IndexFunc(params, func(p string) bool { return strings.HasPrefix(p, webhookPayloadParam+"=") })
	if i < 0 {
		return stepPayload{dag: dag, params: params, cleanup: func() {}}, nil
	}
	dir, err := os.MkdirTemp("", "dagu-webhook-")
	if err != nil {
		return stepPayload{}, fmt.Errorf("failed to create webhook payload directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "payload")
	payload := strings.TrimPrefix(params[i], webhookPayloadParam+"=")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		cleanup()
		return stepPayload{}, fmt.Errorf("failed to write webhook payload file: %w", err)
	}
	result := stepPayload{dag: dag, params: params, fileEnv: webhookPayloadFile + "=" + path, cleanup: cleanup}
	if len(params[i]) < maxEnvEntry() && !strings.ContainsRune(payload, '\x00') {
		return result, nil
	}
	stepDAG := *dag
	stepDAG.Params = slices.Clone(params)
	stepDAG.Params[i] = webhookPayloadParam + "="
	if paramsJSON := withoutParam(dag.ParamsJSON, webhookPayloadParam); paramsJSON != nil {
		stepDAG.ParamsJSON = *paramsJSON
	}
	// Loading resolved the DAG's env, so an entry may already hold the body.
	// Emptying keeps the entries where the DAG's env span says they are.
	stepDAG.Env = slices.Clone(dag.Env)
	for j, entry := range stepDAG.Env {
		if key, value, ok := strings.Cut(entry, "="); ok && strings.ContainsRune(value, '\x00') {
			stepDAG.Env[j] = key + "="
		}
	}
	result.dag = &stepDAG
	result.params = slices.Delete(slices.Clone(params), i, i+1)
	return result, nil
}

// withoutParam returns params JSON without name, or nil when it is not an
// object holding name.
func withoutParam(paramsJSON, name string) *string {
	var params map[string]json.RawMessage
	if json.Unmarshal([]byte(paramsJSON), &params) != nil {
		return nil
	}
	if _, ok := params[name]; !ok {
		return nil
	}
	delete(params, name)
	data, err := json.Marshal(params)
	if err != nil {
		return nil
	}
	trimmed := string(data)
	return &trimmed
}

// maxEnvEntry bounds one NAME=VALUE environment entry: Linux refuses to start
// a process with an entry of 128 KiB or more, and Windows caps a variable at
// 32,767 characters. macOS is held to the Linux bound, well inside its limit
// on the whole environment.
func maxEnvEntry() int {
	if goruntime.GOOS == "windows" {
		return 32_767
	}
	return 128 << 10
}
