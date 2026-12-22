// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func marshalWebhookParamsJSON(t *testing.T, body string, arrayJSON bool) string {
	t.Helper()
	if arrayJSON {
		data, err := json.Marshal([]map[string]string{
			{"WEBHOOK_PAYLOAD": body},
			{"FOO": "bar"},
			{"OTHER": "value"},
		})
		require.NoError(t, err)
		return string(data)
	}
	data, err := json.Marshal(map[string]string{
		"FOO":             "bar",
		"WEBHOOK_PAYLOAD": body,
		"OTHER":           "value",
	})
	require.NoError(t, err)
	return string(data)
}

func TestWebhookPayload(t *testing.T) {
	t.Parallel()

	// paramsJSONEntryLen is the length of the longer environment entry the
	// run context sets the params JSON under.
	paramsJSONEntryLen := func(paramsJSON string) int {
		return len("DAGU_PARAMS_JSON=") + len(paramsJSON)
	}

	// A body of quotes grows past an environment entry in the params JSON
	// while the WEBHOOK_PAYLOAD entry still fits.
	oversizedParamsJSONBody := strings.Repeat(`"`, maxEnvEntry()/2)
	// A body of x's this long puts the params JSON entry exactly at the limit.
	atLimit := maxEnvEntry() - paramsJSONEntryLen(marshalWebhookParamsJSON(t, "", false))
	atLimitBody := strings.Repeat("x", atLimit)
	underLimitBody := strings.Repeat("x", atLimit-1)
	// The body alone is too big for the WEBHOOK_PAYLOAD entry.
	oversizedPayloadBody := strings.Repeat("x", maxEnvEntry())

	checkParamsJSONEntryOverflows := func(t *testing.T, params []string, paramsJSON string) {
		t.Helper()
		require.Less(t, len(params[1]), maxEnvEntry())
		require.GreaterOrEqual(t, paramsJSONEntryLen(paramsJSON), maxEnvEntry())
	}
	checkPayloadEntryOverflows := func(t *testing.T, params []string, _ string) {
		t.Helper()
		require.GreaterOrEqual(t, len(params[1]), maxEnvEntry())
	}

	tests := []struct {
		name        string
		body        string
		withPayload bool
		arrayJSON   bool
		check       func(t *testing.T, params []string, paramsJSON string)
		wantParams  []string
		// wantJSON is the params JSON the run keeps; empty means there is no
		// params JSON override.
		wantJSON string
	}{
		{
			name:        "oversized params JSON leaves the body out of params and params JSON",
			body:        oversizedParamsJSONBody,
			withPayload: true,
			check:       checkParamsJSONEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    `{"FOO":"bar","OTHER":"value"}`,
		},
		{
			name:        "oversized array-shaped params JSON leaves the body out too",
			body:        oversizedParamsJSONBody,
			withPayload: true,
			arrayJSON:   true,
			check:       checkParamsJSONEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    `[{},{"FOO":"bar"},{"OTHER":"value"}]`,
		},
		{
			name:        "params JSON entry at the limit leaves the body out",
			body:        atLimitBody,
			withPayload: true,
			check:       checkParamsJSONEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    `{"FOO":"bar","OTHER":"value"}`,
		},
		{
			name:        "params JSON entry under the limit keeps the body",
			body:        underLimitBody,
			withPayload: true,
			wantParams:  []string{"FOO=bar", webhookPayloadParam + "=" + underLimitBody, "OTHER=value"},
		},
		{
			name:        "small body keeps its params entry and params JSON",
			body:        `{"event":"push"}`,
			withPayload: true,
			wantParams:  []string{"FOO=bar", webhookPayloadParam + `={"event":"push"}`, "OTHER=value"},
		},
		{
			name:        "oversized payload entry leaves the body out of params and params JSON",
			body:        oversizedPayloadBody,
			withPayload: true,
			check:       checkPayloadEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    `{"FOO":"bar","OTHER":"value"}`,
		},
		{
			name:        "run without a webhook body keeps its params",
			withPayload: false,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			params := []string{"FOO=bar", "OTHER=value"}
			var paramsJSON string
			if tt.withPayload {
				params = []string{"FOO=bar", webhookPayloadParam + "=" + tt.body, "OTHER=value"}
				paramsJSON = marshalWebhookParamsJSON(t, tt.body, tt.arrayJSON)
			}
			if tt.check != nil {
				tt.check(t, params, paramsJSON)
			}

			got, err := webhookPayload(params, paramsJSON)
			require.NoError(t, err)
			t.Cleanup(got.cleanup)

			require.Equal(t, tt.wantParams, got.params)
			if tt.wantJSON == "" {
				assert.Nil(t, got.paramsJSON)
			} else {
				require.NotNil(t, got.paramsJSON)
				assert.JSONEq(t, tt.wantJSON, *got.paramsJSON)
				assert.Less(t, paramsJSONEntryLen(*got.paramsJSON), maxEnvEntry())
			}

			if !tt.withPayload {
				assert.Empty(t, got.file)
				return
			}
			assert.NotEmpty(t, got.file)
			written, err := os.ReadFile(got.file)
			require.NoError(t, err)
			assert.Equal(t, tt.body, string(written))
		})
	}
}
