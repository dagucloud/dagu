// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/stretchr/testify/require"
)

// TestWebhookPayloadEnv tests that WEBHOOK_PAYLOAD environment variable
// is properly passed to DAG steps when triggered via webhook.
// Note: The actual webhook API integration tests require builtin auth mode
// with webhook store and are tested separately.
func TestWebhookPayloadEnv(t *testing.T) {
	t.Parallel()

	t.Run("AsEnvVar", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		// Create a DAG that uses WEBHOOK_PAYLOAD
		// Note: The shell echo command doesn't preserve JSON quotes,
		// so we just check that the env var content is passed correctly
		dag := th.DAG(t, `
name: webhook-payload-test

params:
  - WEBHOOK_PAYLOAD: 'test-payload-value'

steps:
  - name: process-webhook
    run: echo "$WEBHOOK_PAYLOAD"
    with:
      shell: bash
    output: PAYLOAD_OUTPUT
`)
		agent := dag.Agent()

		agent.RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PAYLOAD_OUTPUT": "test-payload-value",
		})
	})

	t.Run("WithJsonContent", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		// Create a DAG that processes JSON payload using shell command
		// This simulates how a real webhook would work
		dag := th.DAG(t, `
name: webhook-json-test

params:
  - WEBHOOK_PAYLOAD: '{"event":"push","repository":"dagu"}'

steps:
  - name: check-payload-contains-event
    run: |
      if echo "$WEBHOOK_PAYLOAD" | grep -q "event"; then
        echo "found"
      else
        echo "not-found"
      fi
    with:
      shell: bash
    output: CHECK_RESULT
`)
		agent := dag.Agent()

		agent.RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"CHECK_RESULT": "found",
		})
	})

	t.Run("AsFile", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-payload-file

params:
  - WEBHOOK_PAYLOAD: '{"event":"push"}'

steps:
  - name: compare-file
    run: |
      if [ "$(cat "$WEBHOOK_PAYLOAD_FILE")" = "$WEBHOOK_PAYLOAD" ]; then echo same; else echo differs; fi
    with:
      shell: bash
    output: FILE_RESULT
`)
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"FILE_RESULT": "same",
		})
	})

	// A body too large for one environment variable reaches steps only as a
	// file, which is removed when the run ends.
	t.Run("LargeOnlyAsFile", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, fmt.Sprintf(`
name: webhook-large-payload

params:
  - WEBHOOK_PAYLOAD: '%s'

env:
  - DAG_PAYLOAD: ${params.WEBHOOK_PAYLOAD}

steps:
  - name: payload-file
    run: echo "$WEBHOOK_PAYLOAD_FILE"
    with:
      shell: bash
    output: PAYLOAD_FILE
  - name: payload-sizes
    run: echo "${#WEBHOOK_PAYLOAD} ${#DAG_PAYLOAD} $(wc -c < "$WEBHOOK_PAYLOAD_FILE" | tr -d ' ')"
    with:
      shell: bash
    output: PAYLOAD_SIZES
  - name: params-json
    run: echo "$DAG_PARAMS_JSON"
    with:
      shell: bash
    output: PARAMS_JSON
  - name: longest-env-entry
    run: |
      env | awk '{ if (length($0) > max) max = length($0) } END { print (max < 131072 ? "fits" : "too long") }'
    with:
      shell: bash
    output: ENV_ENTRIES
`, strings.Repeat("a", 200_000)))
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PAYLOAD_SIZES": "0 0 200000",
			"PARAMS_JSON":   "{}",
			// Linux refuses to start a step with an entry this long.
			"ENV_ENTRIES": "fits",
		})

		status, err := dag.DAGRunMgr.GetLatestStatus(dag.Context, dag.DAG)
		require.NoError(t, err)
		value, ok := status.Nodes[0].OutputVariables.Load("PAYLOAD_FILE")
		require.True(t, ok)
		path := strings.TrimPrefix(value.(string), "PAYLOAD_FILE=")
		require.NotEmpty(t, path)
		_, err = os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist, "the payload file outlives the run")
	})

	// A body is withheld when an environment entry that would carry it would
	// not fit, measured with everything else in it: here the params JSON
	// entry, though the body would fit in an entry of its own.
	t.Run("WithheldWhenParamsJSONWouldNotFit", func(t *testing.T) {
		t.Parallel()

		for name, body := range map[string]string{
			// The params JSON spells each "<" in six bytes.
			"EscapedBody": strings.Repeat("<", 25_000),
			// The headers take the params JSON entry 10 bytes past 128 KiB.
			"BodyWithHeaders": strings.Repeat("a", 131_020),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				th := test.Setup(t)

				dag := th.DAG(t, `
name: webhook-params-json-too-long

steps:
  - name: payload-sizes
    run: echo "${#WEBHOOK_PAYLOAD} $(wc -c < "$WEBHOOK_PAYLOAD_FILE" | tr -d ' ') $DAG_PARAMS_JSON"
    with:
      shell: bash
    output: PAYLOAD_SIZES
  - name: longest-env-entry
    run: |
      env | awk '{ if (length($0) > max) max = length($0) } END { print (max < 131072 ? "fits" : "too long") }'
    with:
      shell: bash
    output: ENV_ENTRIES
`)
				params := intake.WebhookRuntimeParams(body, "{}")
				loaded, err := spec.Load(th.Context, dag.Location, spec.WithParams(params))
				require.NoError(t, err)
				dag.DAG = loaded
				dag.Agent().RunSuccess(t)
				dag.AssertOutputs(t, map[string]any{
					"PAYLOAD_SIZES": fmt.Sprintf(`0 %d {"WEBHOOK_HEADERS":"{}"}`, len(body)),
					"ENV_ENTRIES":   "fits",
				})
			})
		}
	})

	// Params given as JSON lose their whitespace with a withheld body, as
	// indentation could keep the params JSON from fitting in one entry.
	t.Run("CompactedJSONParamsWithoutBody", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-compacted-json-params

steps:
  - name: params-lengths
    run: echo "${#DAG_PARAMS_JSON} ${#DAGU_PARAMS_JSON}"
    with:
      shell: bash
    output: PARAMS_LENGTHS
`)
		// 20,000 zeros, one per indented line: some 140,000 bytes as given.
		options := strings.Repeat("\n    0,", 19_999) + "\n    0"
		params := "{\n  \"WEBHOOK_PAYLOAD\": \"a\\u0000b\",\n  \"options\": [" + options + "\n  ]\n}"
		loaded, err := spec.Load(th.Context, dag.Location, spec.WithParams(params))
		require.NoError(t, err)
		dag.DAG = loaded
		dag.Agent().RunSuccess(t)
		// {"options":[0,0,...,0]} holds the zeros and the commas between them.
		compacted := len(`{"options":[]}`) + 2*20_000 - 1
		dag.AssertOutputs(t, map[string]any{
			"PARAMS_LENGTHS": fmt.Sprintf("%d %d", compacted, compacted),
		})
	})

	// Withholding a body from params given as JSON leaves every other param
	// as it was written, an object still an object.
	t.Run("WithheldFromJSONParamsOnly", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-withheld-json-params

steps:
  - name: params
    run: echo "${#WEBHOOK_PAYLOAD} $DAG_PARAMS_JSON $DAGU_PARAMS_JSON"
    with:
      shell: bash
    output: PARAMS
`)
		params := `{"WEBHOOK_PAYLOAD":"` + strings.Repeat("a", 200_000) + `","options":{"dryRun":false}}`
		loaded, err := spec.Load(th.Context, dag.Location, spec.WithParams(params))
		require.NoError(t, err)
		dag.DAG = loaded
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PARAMS": `0 {"options":{"dryRun":false}} {"options":{"dryRun":false}}`,
		})
	})

	// No environment value can hold a NUL byte, so a body holding one reaches
	// steps only as a file, byte for byte.
	t.Run("NULOnlyAsFile", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-nul-payload

params:
  - WEBHOOK_PAYLOAD: "a\0b"

steps:
  - name: payload
    run: echo "${#WEBHOOK_PAYLOAD} $(od -An -tx1 "$WEBHOOK_PAYLOAD_FILE" | tr -d ' \n')"
    with:
      shell: bash
    output: PAYLOAD
  - name: params-json
    run: echo "$DAG_PARAMS_JSON"
    with:
      shell: bash
    output: PARAMS_JSON
`)
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PAYLOAD":     "0 610062",
			"PARAMS_JSON": "{}",
		})
	})

	// A reference to the params, in a step's env or the DAG's, leaves out a
	// body that only the file can carry, as the environment does.
	t.Run("NULNotThroughParamReferences", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-nul-param-references

params:
  - WEBHOOK_PAYLOAD: "a\0b"

env:
  - DAG_PAYLOAD: ${params.WEBHOOK_PAYLOAD}
  - DAG_PARAMS: ${params}

steps:
  - name: param
    env:
      - PAYLOAD: ${params.WEBHOOK_PAYLOAD}
    run: echo "${#PAYLOAD} ${#DAG_PAYLOAD}"
    with:
      shell: bash
    output: PAYLOAD_LENGTHS
  - name: params
    env:
      - ALL_PARAMS: ${params}
    run: echo "$ALL_PARAMS $DAG_PARAMS"
    with:
      shell: bash
    output: ALL_PARAMS
`)
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PAYLOAD_LENGTHS": "0 0",
			"ALL_PARAMS":      "{} {}",
		})
	})

	// A param derived from the body is resolved without it, so the body
	// reaches no step's environment through it.
	t.Run("NULNotThroughDerivedParams", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-nul-derived-params

params:
  - name: WEBHOOK_PAYLOAD
    default: "a\0b"
  - name: DERIVED
    eval: "${params.WEBHOOK_PAYLOAD}"

steps:
  - name: derived
    run: echo "${#DERIVED} $(od -An -tx1 "$WEBHOOK_PAYLOAD_FILE" | tr -d ' \n')"
    with:
      shell: bash
    output: DERIVED
`)
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"DERIVED": "0 610062",
		})
	})

	// Params given as JSON of any shape, here an array of objects, reach the
	// params JSON that steps see without the body and otherwise as written.
	t.Run("NULNotThroughJSONArrayParams", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, `
name: webhook-nul-json-array-params

params:
  - WEBHOOK_PAYLOAD: ""
  - options: ""

steps:
  - name: params
    env:
      - ALL_PARAMS: ${params}
    run: echo "$ALL_PARAMS $DAG_PARAMS_JSON $DAGU_PARAMS_JSON $(od -An -tx1 "$WEBHOOK_PAYLOAD_FILE" | tr -d ' \n')"
    with:
      shell: bash
    output: PARAMS
`)
		loaded, err := spec.Load(th.Context, dag.Location, spec.WithParams(`[{"WEBHOOK_PAYLOAD":"a\u0000b"},{"options":{"dryRun":false}}]`))
		require.NoError(t, err)
		dag.DAG = loaded
		dag.Agent().RunSuccess(t)
		dag.AssertOutputs(t, map[string]any{
			"PARAMS": `[{},{"options":{"dryRun":false}}] [{},{"options":{"dryRun":false}}] [{},{"options":{"dryRun":false}}] 610062`,
		})
	})
}

func TestWebhookHMACOnlyTriggerExecutesSignedRequest(t *testing.T) {
	parallelUnlessWindows(t)

	server := setupWebhookBuiltinAuthServer(t)
	adminToken := getWebhookBuiltinAdminToken(t, server)

	const (
		dagName = "intg_webhook_hmac_only_signed"
		runID   = "signed_hmac_run"
	)

	payloadFile := t.TempDir() + "/webhook-payload.json"
	spec := fmt.Sprintf(`name: %s
params:
  - name: idea
    type: string
    default: existing-default
steps:
  - name: capture-payload
%s    command: |
%s
`, dagName, webhookCaptureShellYAML(), indentTestScript(writeWebhookPayloadCommand(payloadFile), 6))

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/dags/"+dagName+"/webhook", nil).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).Send(t)

	enforcementMode := api.WebhookHMACEnforcementModeStrict
	enableResp := server.Client().Post("/api/v1/dags/"+dagName+"/webhook/hmac/enable", api.WebhookHMACConfigureRequest{
		AuthMode:        api.WebhookHMACConfigureRequestAuthModeHmacOnly,
		EnforcementMode: &enforcementMode,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	var enableBody api.WebhookHMACSecretResponse
	enableResp.Unmarshal(t, &enableBody)
	require.NotEmpty(t, enableBody.HmacSecret)

	payload := map[string]any{
		"event":      "push",
		"repository": "dagu",
	}
	dagRunID := api.DAGRunId(runID)
	body := api.WebhookRequest{
		DagRunId: &dagRunID,
		Payload:  &payload,
	}
	signature := signWebhookRequestBody(t, enableBody.HmacSecret, body)

	triggerResp := server.Client().Post("/api/v1/webhooks/"+dagName, body).
		WithHeader("X-Dagu-Signature", signature).
		ExpectStatus(http.StatusOK).Send(t)

	var triggerBody api.WebhookResponse
	triggerResp.Unmarshal(t, &triggerBody)
	require.Equal(t, dagName, triggerBody.DagName)
	require.Equal(t, api.DAGRunId(runID), triggerBody.DagRunId)

	// Webhook triggers enqueue DAG runs; execute the queued item in this
	// server-only integration harness before asserting the stored status.
	test.ProcessQueuedInlineRun(t, server, dagName)
	waitForWebhookRunStatus(t, server, dagName, runID, ir.Succeeded)

	expectedPayload, err := json.Marshal(payload)
	require.NoError(t, err)

	actualPayload, err := os.ReadFile(payloadFile)
	require.NoError(t, err)
	require.Equal(t, string(expectedPayload), string(actualPayload))
}

func setupWebhookBuiltinAuthServer(t *testing.T) test.Server {
	t.Helper()

	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		}),
		test.WithServerOptions(
			frontend.WithLicenseManager(
				license.NewTestManager(license.FeatureRBAC, license.FeatureAudit),
			),
		),
	)

	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	return server
}

func getWebhookBuiltinAdminToken(t *testing.T, server test.Server) string {
	t.Helper()

	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	var body api.LoginResponse
	resp.Unmarshal(t, &body)
	require.NotEmpty(t, body.Token)
	return body.Token
}

func webhookCaptureShellYAML() string {
	return test.ForOS("    shell: /bin/sh\n", "    shell: powershell\n")
}

func writeWebhookPayloadCommand(path string) string {
	return test.ForOS(
		test.JoinLines(
			`test -n "${WEBHOOK_PAYLOAD}"`,
			fmt.Sprintf(`printf '%%s' "$WEBHOOK_PAYLOAD" > %s`, test.PosixQuote(path)),
		),
		test.JoinLines(
			"if ($null -eq $env:WEBHOOK_PAYLOAD) { throw 'WEBHOOK_PAYLOAD not set' }",
			fmt.Sprintf("[System.IO.File]::WriteAllText(%s, $env:WEBHOOK_PAYLOAD)", test.PowerShellQuote(path)),
		),
	)
}

func signWebhookRequestBody(t *testing.T, secret string, body any) string {
	t.Helper()

	raw, err := json.Marshal(body)
	require.NoError(t, err)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(raw)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func waitForWebhookRunStatus(
	t *testing.T,
	server test.Server,
	dagName, runID string,
	expected ir.Status,
) {
	t.Helper()

	h := intgharness.New(t, server.Helper)
	h.Run(ir.NewDAGRunRef(dagName, runID), "").RequireStatusWithin(expected, test.SubprocessRunTimeout(30*time.Second))
}
