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

func marshalWebhookParamsJSON(t *testing.T, body string) string {
	t.Helper()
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

	// A body of quotes grows past an environment entry in the params JSON
	// while the WEBHOOK_PAYLOAD entry still fits.
	oversizedParamsJSONBody := strings.Repeat(`"`, maxEnvEntry()/2)
	// The body alone is too big for the WEBHOOK_PAYLOAD entry.
	oversizedPayloadBody := strings.Repeat("x", maxEnvEntry())

	checkParamsJSONEntryOverflows := func(t *testing.T, params []string, paramsJSON string) {
		t.Helper()
		require.Less(t, len(params[1]), maxEnvEntry())
		require.GreaterOrEqual(t, paramsJSONEnvEntryLen(paramsJSON), maxEnvEntry())
	}
	checkPayloadEntryOverflows := func(t *testing.T, params []string, _ string) {
		t.Helper()
		require.GreaterOrEqual(t, len(params[1]), maxEnvEntry())
	}

	withheld := map[string]string{"FOO": "bar", "OTHER": "value"}

	tests := []struct {
		name        string
		body        string
		withPayload bool
		check       func(t *testing.T, params []string, paramsJSON string)
		wantParams  []string
		wantJSON    map[string]string
	}{
		{
			name:        "oversized params JSON leaves the body out of params and params JSON",
			body:        oversizedParamsJSONBody,
			withPayload: true,
			check:       checkParamsJSONEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    withheld,
		},
		{
			name:        "small body keeps its params entry and params JSON",
			body:        `{"event":"push"}`,
			withPayload: true,
			wantParams:  []string{"FOO=bar", webhookPayloadParam + `={"event":"push"}`, "OTHER=value"},
			wantJSON:    nil,
		},
		{
			name:        "oversized payload entry leaves the body out of params and params JSON",
			body:        oversizedPayloadBody,
			withPayload: true,
			check:       checkPayloadEntryOverflows,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    withheld,
		},
		{
			name:        "run without a webhook body keeps its params",
			withPayload: false,
			wantParams:  []string{"FOO=bar", "OTHER=value"},
			wantJSON:    nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			params := []string{"FOO=bar", "OTHER=value"}
			var paramsJSON string
			if tt.withPayload {
				params = []string{"FOO=bar", webhookPayloadParam + "=" + tt.body, "OTHER=value"}
				paramsJSON = marshalWebhookParamsJSON(t, tt.body)
			}
			if tt.check != nil {
				tt.check(t, params, paramsJSON)
			}

			got, err := webhookPayload(params, paramsJSON)
			require.NoError(t, err)
			t.Cleanup(got.cleanup)

			require.Equal(t, tt.wantParams, got.params)
			if tt.wantJSON == nil {
				assert.Nil(t, got.paramsJSON)
			} else {
				require.NotNil(t, got.paramsJSON)
				var gotJSON map[string]string
				require.NoError(t, json.Unmarshal([]byte(*got.paramsJSON), &gotJSON))
				assert.Equal(t, tt.wantJSON, gotJSON)
				assert.Less(t, paramsJSONEnvEntryLen(*got.paramsJSON), maxEnvEntry())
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
