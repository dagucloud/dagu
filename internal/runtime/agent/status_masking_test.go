// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Artifact paths carry runtime-resolved text just like the prompt, so a secret
// reaches persisted status through either field.
func TestMaskNodeSecretsMasksHumanTask(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"DEPLOY_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	node := &ir.Node{
		Step: ir.Step{HumanTask: &ir.HumanTaskConfig{
			Prompt:    "Review very-secret-token",
			Artifacts: []string{"reports/very-secret-token.html", "changes.diff"},
		}},
	}

	maskNodeSecrets(masker, node)

	require.NotNil(t, node.Step.HumanTask)
	assert.NotContains(t, node.Step.HumanTask.Prompt, "very-secret-token")
	require.Len(t, node.Step.HumanTask.Artifacts, 2)
	assert.NotContains(t, node.Step.HumanTask.Artifacts[0], "very-secret-token")
	assert.Equal(t, "changes.diff", node.Step.HumanTask.Artifacts[1])
}

func TestMaskNodeSecretsMasksStatusDetailLabels(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"CUSTOMER_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	node := &ir.Node{StatusDetails: []ir.NodeStatusDetail{
		{Label: "customer (TOKEN=very-secret-token)", Status: ir.NodeFailed},
	}}

	maskNodeSecrets(masker, node)

	require.Len(t, node.StatusDetails, 1)
	assert.Contains(t, node.StatusDetails[0].Label, "customer")
	assert.NotContains(t, node.StatusDetails[0].Label, "very-secret-token")
	assert.Equal(t, ir.NodeFailed, node.StatusDetails[0].Status)
}

// The masked records are copies: the run keeps the ones it passed in. The step
// keeps what makes the IDs of its next child runs.
func TestMaskNodeSecretsMasksChildParams(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{`TOKEN=very"secret`})
	require.NotNil(t, masker)
	children := []ir.SubDAGRun{
		{DAGRunID: "child-1", DAGName: "child", Params: `TOKEN="very\"secret" REGION="eu"`, ParallelItem: `very"secret`},
		{DAGRunID: "child-2", DAGName: "child", Params: `REGION="us"`, ParallelItem: "us"},
	}
	replaced := &ir.ReplacedSubRuns{Iteration: 2, Restarts: 1, SubRuns: children}
	node := &ir.Node{SubRuns: children, SubRunsRepeated: children, ReplacedSubRuns: replaced}

	maskNodeSecrets(masker, node)

	want := []ir.SubDAGRun{
		{DAGRunID: "child-1", DAGName: "child", Params: `TOKEN="*******" REGION="eu"`, ParallelItem: "*******"},
		{DAGRunID: "child-2", DAGName: "child", Params: `REGION="us"`, ParallelItem: "us"},
	}
	assert.Equal(t, want, node.SubRuns)
	assert.Equal(t, want, node.SubRunsRepeated)
	assert.Equal(t, &ir.ReplacedSubRuns{Iteration: 2, Restarts: 1, SubRuns: want}, node.ReplacedSubRuns)
	assert.Contains(t, children[0].Params, "secret")
}

func TestMaskNodeSecretsMasksAgentSession(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"PORTAL_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	session := &ir.AgentSession{
		LastError: "login rejected very-secret-token",
		Events:    []ir.AgentSessionEvent{{Content: "typed very-secret-token"}},
	}
	node := &ir.Node{AgentSession: session}

	maskNodeSecrets(masker, node)

	require.NotNil(t, node.AgentSession)
	assert.NotContains(t, node.AgentSession.LastError, "very-secret-token")
	assert.NotContains(t, node.AgentSession.Events[0].Content, "very-secret-token")
	assert.Contains(t, session.Events[0].Content, "very-secret-token", "the live session is not modified")
}

// The image and the refused destinations of a sandbox are evaluated text,
// such as registry.example.com/${TOKEN}/img, so a secret reaches persisted
// status through them. An entry that allows a destination is written into
// the YAML as it is, so a destination that holds a secret keeps none, also
// where its entry holds only a part of the secret or none of it.
func TestMaskNodeSecretsMasksSandbox(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"TOKEN=s3cr3tvalue", "DB_ADDR=db.corp-secret.example:443"})
	require.NotNil(t, masker)
	sandbox := &ir.NodeSandbox{
		Name:    "dev",
		Image:   "registry.example.com/s3cr3tvalue/img",
		Digest:  "sha256:abc",
		Refused: []string{"s3cr3tvalue.example.com:443", "pypi.org:443", "db.corp-secret.example:443", "s3cr3tvalue.internal:5432"},
		AllowedBy: map[string]string{
			"s3cr3tvalue.example.com:443": "s3cr3tvalue.example.com",
			"pypi.org:443":                "pypi.org",
			"db.corp-secret.example:443":  "db.corp-secret.example",
			"s3cr3tvalue.internal:5432":   "host.internal:5432",
		},
		Limits: []string{"memory"},
	}
	node := &ir.Node{Sandbox: sandbox}

	maskNodeSecrets(masker, node)

	assert.Equal(t, &ir.NodeSandbox{
		Name:      "dev",
		Image:     "registry.example.com/*******/img",
		Digest:    "sha256:abc",
		Refused:   []string{"*******.example.com:443", "pypi.org:443", "*******", "*******.internal:5432"},
		AllowedBy: map[string]string{"pypi.org:443": "pypi.org"},
		Limits:    []string{"memory"},
	}, node.Sandbox)
	assert.Equal(t, "registry.example.com/s3cr3tvalue/img", sandbox.Image, "the record of the attempt is not modified")
}

// The host of a wait_for is evaluated text, such as tcp://${DB_HOST}:5432, so
// a secret reaches persisted status through it and through the reason.
func TestMaskNodeSecretsMasksWait(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"DB_HOST=db.corp-secret.example"})
	require.NotNil(t, masker)
	wait := &ir.StepWait{
		Kind:   ir.WaitService,
		Target: "db.corp-secret.example:5432",
		Reason: "dial tcp: lookup db.corp-secret.example: no such host",
		Since:  "2026-12-31T00:00:00.000Z",
	}
	node := &ir.Node{WaitingFor: wait}

	maskNodeSecrets(masker, node)

	assert.Equal(t, &ir.StepWait{
		Kind:   ir.WaitService,
		Target: "*******:5432",
		Reason: "dial tcp: lookup *******: no such host",
		Since:  "2026-12-31T00:00:00.000Z",
	}, node.WaitingFor)
	assert.Equal(t, "db.corp-secret.example:5432", wait.Target, "the record of the attempt is not modified")
}

// The status keeps 200 characters of a reason. The cut comes after the mask,
// since part of a secret is no longer found, and it drops a mask that it
// would split.
func TestMaskStatusSecretsCutsWaitReason(t *testing.T) {
	t.Parallel()

	secrets := []string{"DB_HOST=db.corp-secret.example"}
	padding := strings.Repeat("a", 195)
	for name, tc := range map[string]struct {
		agent  *Agent
		reason string
		want   string
	}{
		"short": {
			agent:  &Agent{},
			reason: "dial tcp 127.0.0.1:5432: connect: connection refused",
			want:   "dial tcp 127.0.0.1:5432: connect: connection refused",
		},
		"characters": {
			agent:  &Agent{},
			reason: strings.Repeat("é", 250),
			want:   strings.Repeat("é", 199) + "…",
		},
		"secret at the cut": {
			agent:  &Agent{statusSecrets: secrets, secretMasker: newStatusSecretMasker(secrets)},
			reason: padding + "db.corp-secret.example: no such host",
			want:   padding + "…",
		},
		"mask before the cut": {
			agent:  &Agent{statusSecrets: secrets, secretMasker: newStatusSecretMasker(secrets)},
			reason: padding[:190] + "db.corp-secret.example: no such host",
			want:   padding[:190] + "*******: …",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wait := &ir.StepWait{Kind: ir.WaitService, Reason: tc.reason}
			status := &ir.DAGRunStatus{Nodes: []*ir.Node{{WaitingFor: wait}}}

			tc.agent.maskStatusSecrets(status)

			assert.Equal(t, tc.want, status.Nodes[0].WaitingFor.Reason)
			assert.Equal(t, tc.reason, wait.Reason, "the record of the attempt is not modified")
		})
	}
}

// Outputs a step publishes, such as those written to DAGU_OUTPUT_FILE, are
// stored as JSON text, so a secret reaches persisted status through them too.
func TestMaskNodeSecretsMasksStepOutputs(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	live := `{"header":"Bearer very-secret-token","region":"us"}`
	node := &ir.Node{StepOutputsValue: &live}

	maskNodeSecrets(masker, node)

	require.NotNil(t, node.StepOutputsValue)
	assert.JSONEq(t, `{"header":"Bearer *******","region":"us"}`, *node.StepOutputsValue)
	assert.Equal(t, `{"header":"Bearer very-secret-token","region":"us"}`, live, "the live outputs are not modified")
}

// Human-task outputs are operator input, and a resumed run reads them back
// from status, so they are stored as entered.
func TestMaskNodeSecretsKeepsHumanTaskOutputs(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	entered := `{"note":"very-secret-token"}`
	node := &ir.Node{
		Step:             ir.Step{HumanTask: &ir.HumanTaskConfig{Prompt: "Confirm"}},
		StepOutputsValue: &entered,
	}

	maskNodeSecrets(masker, node)

	require.NotNil(t, node.StepOutputsValue)
	assert.Equal(t, `{"note":"very-secret-token"}`, *node.StepOutputsValue)
}

// A secret can match a JSON number, boolean, or null, where plain replacement
// would leave the stored outputs unreadable for a run that reuses them.
func TestMaskNodeSecretsKeepsOutputsValidJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		secret   string
		outputs  string
		expected string
	}{
		{
			name:     "Number",
			secret:   "4242",
			outputs:  `{"count":4242,"note":"pin 4242","region":"us"}`,
			expected: `{"count":"*******","note":"pin *******","region":"us"}`,
		},
		{
			name:     "Boolean",
			secret:   "true",
			outputs:  `{"enabled":true,"note":"true story"}`,
			expected: `{"enabled":"*******","note":"******* story"}`,
		},
		{
			name:     "Null",
			secret:   "null",
			outputs:  `{"note":"null value","parent":null}`,
			expected: `{"note":"******* value","parent":"*******"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			masker := newStatusSecretMasker([]string{"SECRET=" + tt.secret})
			require.NotNil(t, masker)
			outputs := tt.outputs
			node := &ir.Node{OutputsValue: &outputs, StepOutputsValue: &outputs}

			maskNodeSecrets(masker, node)

			require.NotNil(t, node.OutputsValue)
			assert.JSONEq(t, tt.expected, *node.OutputsValue)
			require.NotNil(t, node.StepOutputsValue)
			assert.JSONEq(t, tt.expected, *node.StepOutputsValue)
		})
	}
}

// A secret can span JSON values, so no single decoded value holds it. Keeping
// the document valid must not store the secret again.
func TestMaskNodeSecretsMasksSecretAcrossOutputValues(t *testing.T) {
	t.Parallel()

	const secret = `x","b`
	masker := newStatusSecretMasker([]string{"SECRET=" + secret})
	require.NotNil(t, masker)
	outputs := `{"a":"x","b":"y"}`
	node := &ir.Node{OutputsValue: &outputs, StepOutputsValue: &outputs}

	maskNodeSecrets(masker, node)

	require.NotNil(t, node.OutputsValue)
	assert.NotContains(t, *node.OutputsValue, secret)
	require.NotNil(t, node.StepOutputsValue)
	assert.NotContains(t, *node.StepOutputsValue, secret)
}

// Stored outputs are JSON text, written both with and without HTML escaping,
// so a secret with a quote, a backslash, a control character, or <, >, and &
// appears there only in escaped form.
func TestMaskNodeSecretsMasksEscapedSecret(t *testing.T) {
	t.Parallel()

	const secret = "q\"b\\s\n\x01<a>& z"
	masker := newStatusSecretMasker([]string{"API_TOKEN=" + secret})
	require.NotNil(t, masker)

	for name, escapeHTML := range map[string]bool{"HTMLEscaped": true, "Unescaped": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			encoder := json.NewEncoder(&buf)
			encoder.SetEscapeHTML(escapeHTML)
			require.NoError(t, encoder.Encode(map[string]string{"token": "Bearer " + secret}))
			stored := strings.TrimSuffix(buf.String(), "\n")
			require.NotContains(t, stored, secret)
			node := &ir.Node{OutputsValue: &stored, StepOutputsValue: &stored}

			maskNodeSecrets(masker, node)

			require.NotNil(t, node.OutputsValue)
			assert.JSONEq(t, `{"token":"Bearer *******"}`, *node.OutputsValue)
			require.NotNil(t, node.StepOutputsValue)
			assert.JSONEq(t, `{"token":"Bearer *******"}`, *node.StepOutputsValue)
		})
	}
}

// A retry cannot get the original text back, so masking records which outputs
// it changed. An output it left alone is not listed.
func TestMaskNodeSecretsRecordsMaskedOutputs(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	variables := &collections.SyncMap{}
	variables.Store("TOKEN", "TOKEN=very-secret-token")
	variables.Store("REGION", "REGION=us")
	value := "very-secret-token"
	outputs := `{"header":"Bearer very-secret-token","region":"us"}`
	stepOutputs := `{"user":"alice","key":"very-secret-token"}`
	node := &ir.Node{
		Step:             ir.Step{Name: "fetch", Output: "TOKEN"},
		OutputVariables:  variables,
		OutputValue:      &value,
		OutputsValue:     &outputs,
		StepOutputsValue: &stepOutputs,
	}

	maskNodeSecrets(masker, node)

	want := &ir.MaskedOutputs{Variables: []string{"TOKEN"}, Published: []string{"key"}, Captured: true}
	assert.Equal(t, want, node.MaskedOutputs)

	// A second pass sees only masked text and keeps what the first one found.
	maskNodeSecrets(masker, node)
	assert.Equal(t, want, node.MaskedOutputs)
}

// A restore reads an output variable's value from after the first "=", so a
// secret that masking replaced only in the name leaves the value intact.
func TestMaskNodeSecretsRecordsVariableByValue(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"PIN=4242"})
	require.NotNil(t, masker)
	variables := &collections.SyncMap{}
	variables.Store("BUILD_4242", "BUILD_4242=release")
	variables.Store("CODE", "CODE=4242")
	node := &ir.Node{Step: ir.Step{Name: "fetch"}, OutputVariables: variables}

	maskNodeSecrets(masker, node)

	assert.Equal(t, &ir.MaskedOutputs{Variables: []string{"CODE"}}, node.MaskedOutputs)
}

func TestMaskNodeSecretsRecordsNothingForCleanOutputs(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	outputs := `{"region":"us"}`
	node := &ir.Node{Step: ir.Step{Name: "fetch"}, OutputsValue: &outputs}

	maskNodeSecrets(masker, node)

	assert.Nil(t, node.MaskedOutputs)
}

// Keeping a document valid re-encodes it, which reorders and respaces the
// values masking left alone. Only the value masking changed is recorded.
func TestMaskNodeSecretsRecordsOnlyMaskedValuesAfterReencoding(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"SECRET=4242"})
	require.NotNil(t, masker)
	outputs := `{"count":4242,"region":{"zone": "b", "name": "us"}}`
	node := &ir.Node{Step: ir.Step{Name: "fetch"}, StepOutputsValue: &outputs}

	maskNodeSecrets(masker, node)

	assert.Equal(t, &ir.MaskedOutputs{Published: []string{"count"}}, node.MaskedOutputs)
}

// An output_schema step captures output without an output: variable, so the
// captured output is recorded even with no name to record.
func TestMaskNodeSecretsRecordsCapturedOutputWithoutName(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	value := `"very-secret-token"`
	node := &ir.Node{Step: ir.Step{Name: "fetch"}, OutputValue: &value}

	maskNodeSecrets(masker, node)

	assert.Equal(t, &ir.MaskedOutputs{Captured: true}, node.MaskedOutputs)
}

// A per-name list cannot be trusted when masking changed a key or masked the
// document as text, so every published output is marked.
func TestMaskNodeSecretsMarksWholeOutput(t *testing.T) {
	t.Parallel()

	masker := newStatusSecretMasker([]string{"API_TOKEN=very-secret-token"})
	require.NotNil(t, masker)
	tests := []struct {
		name   string
		output string
	}{
		{"secret in a key", `{"very-secret-token":"x","region":"us"}`},
		{"not an object", `["very-secret-token"]`},
		{"not JSON", `plain very-secret-token text`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			output := tt.output
			node := &ir.Node{Step: ir.Step{Name: "fetch"}, StepOutputsValue: &output}

			maskNodeSecrets(masker, node)

			assert.Equal(t, &ir.MaskedOutputs{AllPublished: true}, node.MaskedOutputs)
			assert.NotContains(t, *node.StepOutputsValue, "very-secret-token")
		})
	}
}

// A caller of Run matches the cause of the error while its text holds the
// secret only masked.
func TestMaskRunErrorKeepsCause(t *testing.T) {
	t.Parallel()

	secrets := []string{"DB_PASSWORD=very-secret-token"}
	a := &Agent{statusSecrets: secrets, secretMasker: newStatusSecretMasker(secrets)}
	cause := context.Canceled
	err := a.maskRunError(fmt.Errorf("connect with very-secret-token: %w", cause))

	assert.Equal(t, "connect with *******: context canceled", err.Error())
	assert.ErrorIs(t, err, cause)
}
