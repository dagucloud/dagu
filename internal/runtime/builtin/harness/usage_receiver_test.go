// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
)

// A CLI on its own sign-in exports a log event for each model request to the
// receiver of its attempt, and the step keeps the usage of each under the
// CLI's name. A CLI that exports none is not reported. The CLI exports
// uncompressed, whatever compression the operator set for OTLP. The export
// writes numbers as claude does, and as OTLP's JSON allows.
func TestOwnSignInUsage(t *testing.T) {
	t.Parallel()
	const export = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[
		{"attributes":[{"key":"event.name","value":{"stringValue":"user_prompt"}}]},
		{"attributes":[
			{"key":"event.name","value":{"stringValue":"api_request"}},
			{"key":"model","value":{"stringValue":"claude-haiku-5-5"}},
			{"key":"input_tokens","value":{"intValue":"2"}},
			{"key":"cache_read_tokens","value":{"intValue":12023}},
			{"key":"output_tokens","value":{"doubleValue":4}}
		]}
	]}]}]}`
	tests := map[string]struct {
		export string
		want   *ir.StepModelUsage
	}{
		"exported": {export: export, want: &ir.StepModelUsage{Models: []ir.ModelUsage{{
			Provider: "claude", Model: "claude-haiku-5-5", Calls: 1, InputTokens: 12025, CachedInputTokens: 12023, OutputTokens: 4,
		}}}},
		"none": {want: &ir.StepModelUsage{NotReported: "claude"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, err := setUpCLI(t, "claude", map[string]any{"provider": "claude"}, nil,
				runtime.WithEnvVars("OTEL_EXPORTER_OTLP_COMPRESSION=gzip"))
			require.NoError(t, err)
			meter := modelusage.NewMeter(nil)
			env, done := run.start(t, modelusage.WithMeter(run.ctx, meter))
			assert.Equal(t, "none", env["OTEL_EXPORTER_OTLP_LOGS_COMPRESSION"])
			if tt.export != "" {
				resp, err := http.Post(env["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"], "application/json", strings.NewReader(tt.export))
				require.NoError(t, err)
				_ = resp.Body.Close()
				assert.Equal(t, http.StatusOK, resp.StatusCode)
			}
			run.exit(t, "0")
			require.NoError(t, <-done)
			assert.Equal(t, tt.want, meter.Snapshot())
		})
	}
}

// The receiver takes an export only with the secret of its attempt, and bounds
// what an agent that exports what it likes adds to the record of the step.
func TestUsageReceiverBounds(t *testing.T) {
	t.Parallel()
	meter := modelusage.NewMeter(nil)
	r := startUsageReceiver(modelusage.WithMeter(t.Context(), meter), cliConfig(t, "claude"), io.Discard)
	t.Cleanup(r.close)
	post := func(address string, models ...string) int {
		t.Helper()
		records := make([]string, len(models))
		for i, model := range models {
			records[i] = fmt.Sprintf(`{"eventName":"api_request","attributes":[{"key":"model","value":{"stringValue":%q}},
				{"key":"input_tokens","value":{"intValue":"-5"}},{"key":"output_tokens","value":{"intValue":"7"}}]}`, model)
		}
		body := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`
		resp, err := http.Post(address, "application/json", strings.NewReader(body))
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	address, err := url.Parse(r.endpoint)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, post("http://"+address.Host+usageLogsPath, "no-secret"))
	assert.Nil(t, meter.Snapshot())

	models := []string{strings.Repeat("m", maxUsageModelName+1)}
	for i := range maxUsageModels + 1 {
		models = append(models, fmt.Sprintf("model-%02d", i))
	}
	assert.Equal(t, http.StatusOK, post(r.endpoint, models...))
	assert.Equal(t, http.StatusOK, post(r.endpoint, "model-00"))
	used := meter.Snapshot().Models
	require.Len(t, used, maxUsageModels)
	assert.Equal(t, ir.ModelUsage{Provider: "claude", Model: "model-00", Calls: 2, OutputTokens: 14}, used[0])
}
