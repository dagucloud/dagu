// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
)

const webhookPayloadParam = "WEBHOOK_PAYLOAD"

// stepPayload is what a webhook run's steps see of the request body.
type stepPayload struct {
	// params are the params the steps see.
	params []string
	// paramsJSON, when set, replaces DAG_PARAMS_JSON, which then leaves the
	// body out too.
	paramsJSON *string
	// file is the path of WEBHOOK_PAYLOAD_FILE, empty for a run without a
	// webhook body.
	file string
	// cleanup removes the payload file.
	cleanup func()
}

// webhookPayload gives a webhook run's steps the body as a file, since one
// environment variable holds only so much. When the body would not fit in a
// variable, or the params JSON that carries it would not, the steps' params
// and params JSON leave it out, since starting a step with it would fail. A
// run without a webhook body gets its params as they are.
func webhookPayload(params []string, paramsJSON string) (stepPayload, error) {
	i := slices.IndexFunc(params, func(p string) bool { return strings.HasPrefix(p, webhookPayloadParam+"=") })
	if i < 0 {
		return stepPayload{params: params, cleanup: func() {}}, nil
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
	result := stepPayload{params: params, file: path, cleanup: cleanup}
	if len(params[i]) >= maxEnvEntry() || paramsJSONEnvEntryLen(paramsJSON) >= maxEnvEntry() {
		result.params = slices.Delete(slices.Clone(params), i, i+1)
		result.paramsJSON = withoutParam(paramsJSON, webhookPayloadParam)
	}
	return result, nil
}

// paramsJSONEnvEntryLen is the length of the longer of the environment
// entries the run context sets the params JSON under.
func paramsJSONEnvEntryLen(paramsJSON string) int {
	keyLen := max(len(runenv.EnvKeyDAGParamsJSON), len(runenv.EnvKeyDAGParamsJSONCompat))
	return keyLen + len("=") + len(paramsJSON)
}

// withoutParam returns params JSON without name, or nil when name is in
// neither the object it holds nor an object item of the array it holds.
func withoutParam(paramsJSON, name string) *string {
	data, ok := withoutKey([]byte(paramsJSON), name)
	if !ok {
		data, ok = itemsWithoutKey([]byte(paramsJSON), name)
	}
	if !ok {
		return nil
	}
	out := string(data)
	return &out
}

// withoutKey returns the JSON object in data without key, and whether data
// is an object holding key.
func withoutKey(data []byte, key string) ([]byte, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return nil, false
	}
	if _, ok := obj[key]; !ok {
		return nil, false
	}
	delete(obj, key)
	out, err := json.Marshal(obj)
	return out, err == nil
}

// itemsWithoutKey returns the JSON array in data with key removed from its
// object items, and whether any of them held key.
func itemsWithoutKey(data []byte, key string) ([]byte, bool) {
	var items []json.RawMessage
	if json.Unmarshal(data, &items) != nil {
		return nil, false
	}
	found := false
	for i, item := range items {
		if trimmed, ok := withoutKey(item, key); ok {
			items[i] = trimmed
			found = true
		}
	}
	if !found {
		return nil, false
	}
	out, err := json.Marshal(items)
	return out, err == nil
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
