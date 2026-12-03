// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func outputsTestParallel(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "windows" || !raceEnabled() {
		t.Parallel()
	}
}

func TestLargeOutput_128KB(t *testing.T) {
	parallelUnlessWindows(t)

	th := test.Setup(t)

	// Load DAG that reads a 128KB file
	textFilePath := test.TestdataPath(t, "integration/large-output-128kb.txt")
	dagSpec := `steps:
  - name: read-128kb-file
    run: ` + fmt.Sprintf("cat %s", test.PosixQuote(textFilePath)) + `
    output: OUTPUT_128KB
`
	if runtime.GOOS == "windows" {
		dagSpec = fmt.Sprintf(`steps:
  - name: read-128kb-file
    run: cmd /d /c type %s
    output: OUTPUT_128KB
`, `"`+textFilePath+`"`)
	}
	dag := th.DAG(t, dagSpec)
	agent := dag.Agent()

	// Run with timeout to detect hanging
	ctx, cancel := context.WithTimeout(agent.Context, intgTestTimeout(45*time.Second))
	defer cancel()

	err := agent.Run(ctx)
	require.NoError(t, err, "DAG should complete without hanging with large output")

	// Verify successful completion
	dag.AssertLatestStatus(t, ir.Succeeded)

	// Get the latest status
	dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.NotNil(t, dagRunStatus)

	// Verify the step completed successfully
	require.Len(t, dagRunStatus.Nodes, 1)
	assert.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
	assert.Equal(t, "read-128kb-file", dagRunStatus.Nodes[0].Step.Name)
}

type outputsCollectionCase struct {
	dagYAML         string
	runFunc         func(*testing.T, context.Context, *test.Agent)
	validateFunc    func(*testing.T, ir.DAGRunStatus)
	validateOutputs func(*testing.T, map[string]string)
}

type namedOutputsCollectionCase struct {
	name string
	outputsCollectionCase
}

var outputsCollectionCases = []namedOutputsCollectionCase{
	{
		name: "SimpleStringOutput",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - name: produce-output
    run: echo "RESULT=42"
    output: RESULT
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
				require.Len(t, status.Nodes, 1)
				require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Equal(t, "RESULT=42", outputs["result"])
			},
		},
	},
	{
		name: "StructuredObjectOutputCollected",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - id: publish
    output:
      version: v1.2.3
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
				require.Len(t, status.Nodes, 1)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Equal(t, "v1.2.3", outputs["version"])
			},
		},
	},
	{
		name: "MultipleStepsWithOutputs",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - name: step1
    run: echo "COUNT=10"
    output: COUNT

  - name: step2
    run: echo "TOTAL=100"
    output: TOTAL

  - name: step3
    run: echo "STATUS=completed"
    output: STATUS
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
				require.Len(t, status.Nodes, 3)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Len(t, outputs, 3)
				assert.Equal(t, "COUNT=10", outputs["count"])
				assert.Equal(t, "TOTAL=100", outputs["total"])
				assert.Equal(t, "STATUS=completed", outputs["status"])
			},
		},
	},
	{
		name: "LastOneWinsForDuplicateKeys",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
type: graph
steps:
  - name: step1
    run: echo "VALUE=first"
    output: VALUE

  - name: step2
    depends: [step1]
    run: echo "VALUE=second"
    output: VALUE
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Equal(t, "VALUE=second", outputs["value"])
			},
		},
	},
	{
		name: "NoOutputsProduced",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - name: step1
    run: echo "hello"
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				assert.Nil(t, outputs)
			},
		},
	},
	{
		name: "OutputWithDollarPrefix",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - name: step1
    run: echo "MY_VAR=value123"
    output: $MY_VAR
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Equal(t, "MY_VAR=value123", outputs["myVar"])
			},
		},
	},
	{
		name: "MixedStringAndStructuredOutputs",
		outputsCollectionCase: outputsCollectionCase{
			dagYAML: `
steps:
  - name: simple
    run: echo "SIMPLE_OUT=simple_value"
    output: SIMPLE_OUT

  - id: publish
    output:
      version: v1.2.3
`,
			runFunc: func(t *testing.T, _ context.Context, agent *test.Agent) {
				agent.RunSuccess(t)
			},
			validateFunc: func(t *testing.T, status ir.DAGRunStatus) {
				require.Equal(t, ir.Succeeded, status.Status)
			},
			validateOutputs: func(t *testing.T, outputs map[string]string) {
				require.NotNil(t, outputs)
				assert.Len(t, outputs, 2)
				assert.Equal(t, "SIMPLE_OUT=simple_value", outputs["simpleOut"])
				assert.Equal(t, "v1.2.3", outputs["version"])
			},
		},
	},
}

func runOutputsCollectionCase(t *testing.T, tc outputsCollectionCase) {
	t.Helper()
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, tc.dagYAML)
	agent := dag.Agent()

	tc.runFunc(t, agent.Context, agent)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	tc.validateFunc(t, status)

	outputs := readOutputsFile(t, th, dag.DAG)
	tc.validateOutputs(t, outputs)
}

func TestOutputsCollection(t *testing.T) {
	parallelUnlessWindows(t)

	for _, tc := range outputsCollectionCases {
		t.Run(tc.name, func(t *testing.T) {
			runOutputsCollectionCase(t, tc.outputsCollectionCase)
		})
	}
}

func TestOutputsCollection_FailedDAG(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
type: graph
steps:
  - name: step1
    run: echo "BEFORE_FAIL=collected"
    output: BEFORE_FAIL

  - name: step2
    depends: [step1]
    run: exit 1

  - name: step3
    depends: [step2]
    run: echo "AFTER_FAIL=not_collected"
    output: AFTER_FAIL
`)
	agent := dag.Agent()

	err := agent.Run(agent.Context)
	require.Error(t, err)

	status := agent.Status(agent.Context)
	require.Equal(t, ir.Failed, status.Status)

	// Outputs from successful steps should still be collected
	outputs := readOutputsFile(t, th, dag.DAG)
	require.NotNil(t, outputs)
	assert.Equal(t, "BEFORE_FAIL=collected", outputs["beforeFail"])
	_, hasAfterFail := outputs["afterFail"]
	assert.False(t, hasAfterFail, "output from step after failure should not be collected")
}

func runOutputsCollectionCamelCaseConversion(t *testing.T, envVarName, expectedKey, expectedValue string) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - name: step1
    run: echo "`+envVarName+`=test_value"
    output: `+envVarName+`
`)
	agent := dag.Agent()
	agent.RunSuccess(t)

	outputs := readOutputsFile(t, th, dag.DAG)
	require.NotNil(t, outputs)
	assert.Equal(t, expectedValue, outputs[expectedKey])
}

func TestOutputsCollection_CamelCaseConversion_Simple(t *testing.T) {
	runOutputsCollectionCamelCaseConversion(t, "SIMPLE", "simple", "SIMPLE=test_value")
}

func TestOutputsCollection_CamelCaseConversion_TwoWords(t *testing.T) {
	runOutputsCollectionCamelCaseConversion(t, "TWO_WORDS", "twoWords", "TWO_WORDS=test_value")
}

func TestOutputsCollection_CamelCaseConversion_MultipleWordName(t *testing.T) {
	runOutputsCollectionCamelCaseConversion(t, "MULTIPLE_WORD_NAME", "multipleWordName", "MULTIPLE_WORD_NAME=test_value")
}

func TestOutputsCollection_CamelCaseConversion_AlreadyCamelCase(t *testing.T) {
	runOutputsCollectionCamelCaseConversion(t, "ALREADY_CAMEL_Case", "alreadyCamelCase", "ALREADY_CAMEL_Case=test_value")
}

func TestOutputsCollection_LifecycleHandlerReachesCaller(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `steps:
  - action: dag.run
    with:
      dag: handler_outputs_child
    output: CHILD
  - run: echo "${CHILD.outputValues.from_step}|${CHILD.outputValues.from_handler}"
    depends: dag_1
    output: RESULT
---
name: handler_outputs_child
handler_on:
  exit:
    run: echo '{"value":"from-handler"}'
    stdout:
      outputs:
        fields:
          from_handler:
            decode: json
            select: .value
steps:
  - name: emit-from-step
    run: echo '{"value":"from-step"}'
    stdout:
      outputs:
        fields:
          from_step:
            decode: json
            select: .value
`)
	dag.Agent().RunSuccess(t)

	dag.AssertOutputs(t, map[string]any{
		"RESULT": "from-step|from-handler",
	})
}

// The wait handler runs after the steps that already finished, so its value for
// a key a step also published is the one that survives.
func TestOutputsCollection_WaitHandlerOverridesEarlierStep(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
handler_on:
  wait:
    run: echo '{"value":"from-wait-handler"}'
    stdout:
      outputs:
        fields:
          shared:
            decode: json
            select: .value

steps:
  - name: emit
    run: echo '{"value":"from-step"}'
    stdout:
      outputs:
        fields:
          shared:
            decode: json
            select: .value
  - name: wait-step
    run: "true"
    depends: [emit]
    approval: {}
`)
	agent := dag.Agent()
	_ = agent.Run(agent.Context)

	status := agent.Status(agent.Context)
	require.Equal(t, ir.Waiting, status.Status)
	require.NotNil(t, status.OnWait, "wait handler should have been executed")

	outputs := readOutputsFile(t, th, dag.DAG)
	require.NotNil(t, outputs)
	assert.Equal(t, "from-wait-handler", outputs["shared"])
}

func TestOutputsCollection_SecretsMasked(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)

	// Create a temporary secret file
	secretValue := "super-secret-api-token-xyz123"
	secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))

	dag := th.DAG(t, `
secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+`

steps:
  - name: output-secret
    run: echo "TOKEN=${API_TOKEN}"
    output: TOKEN
`)
	agent := dag.Agent()
	agent.RunSuccess(t)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, status.Status)

	// Read outputs.json
	outputs := readOutputsFile(t, th, dag.DAG)
	require.NotNil(t, outputs)

	// The output value should contain the masked secret, not the actual value
	tokenOutput := outputs["token"]
	require.NotEmpty(t, tokenOutput)
	assert.NotContains(t, tokenOutput, secretValue, "secret value should be masked in outputs")
	assert.Contains(t, tokenOutput, "*******", "masked placeholder should appear in outputs")
}

func TestOutputsCollection_MetadataIncluded(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - name: step1
    run: echo "RESULT=42"
    output: RESULT
`)
	agent := dag.Agent()
	agent.RunSuccess(t)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)

	// Read full outputs including metadata
	fullOutputs := readFullOutputsFile(t, th, dag.DAG)
	require.NotNil(t, fullOutputs)

	// Validate metadata
	assert.Equal(t, dag.Name, fullOutputs.Metadata.DAGName)
	assert.Equal(t, status.DAGRunID, fullOutputs.Metadata.DAGRunID)
	assert.NotEmpty(t, fullOutputs.Metadata.AttemptID)
	assert.Equal(t, "succeeded", fullOutputs.Metadata.Status)
	assert.NotEmpty(t, fullOutputs.Metadata.CompletedAt)

	// Validate outputs are still present
	assert.Equal(t, "RESULT=42", fullOutputs.Outputs["result"])
}

func TestSubDAGPublishesDeclaredOutputsToCaller(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - name: call
    action: dag.run
    with:
      dag: declaring_child
---
name: declaring_child
steps:
  - id: load
    run: echo scratch-value
    output: SCRATCH
  - id: publish
    depends: [load]
    action: outputs.write
    with:
      values:
        verdict: clean
`)
	dag.Agent().RunSuccess(t)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Len(t, status.Nodes, 1)
	require.NotNil(t, status.Nodes[0].OutputsValue)
	// The child declared one output, so that is the whole surface the caller
	// sees. SCRATCH stays internal to the child run.
	require.JSONEq(t, `{"verdict":"clean"}`, *status.Nodes[0].OutputsValue)
}

// decisionRequest is one call the fake decision provider received.
type decisionRequest struct {
	body []byte
	err  error
	auth string
}

func TestDecisionOutputs(t *testing.T) {
	outputsTestParallel(t)
	for _, mode := range []string{"success", "failure", "retry", "retry_limit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const response = `{"model":"jev-test","id":"decision-secret","answers":{"refund":{"type":"noul","noul":0.9}},"usage":{"input_tokens":10,"output_tokens":2,"cost":0.0000042,"sequence":9007199254740993,"estimate":1.2300e+19}}`
			var (
				mu       sync.Mutex
				requests []decisionRequest
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A loopback port freed by another test or process can be handed
				// to this server while a client still targets it, so only the
				// decision endpoint is answered and recorded.
				if r.Method != http.MethodPost || r.URL.Path != "/decisions" {
					http.NotFound(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				mu.Lock()
				requests = append(requests, decisionRequest{body: body, err: err, auth: r.Header.Get("Authorization")})
				call := len(requests)
				mu.Unlock()
				if mode == "retry_limit" && call == 1 {
					_, _ = fmt.Fprint(w, `{"padding":"`+strings.Repeat("x", 1024)+`",`+response[1:])
					return
				}
				if mode == "failure" || (mode == "retry" && call == 1) {
					_, _ = fmt.Fprint(w, `{}`)
					return
				}
				_, _ = fmt.Fprint(w, response)
			}))
			defer server.Close()
			th := test.Setup(t)
			dag := th.DAG(t, `
max_output_size: 512
env:
  DECISION_KEY: decision-secret
  MESSAGE: Refund please
steps:
  - id: classify
    action: decision.evaluate
    retry_policy:
      limit: 1
      interval_sec: 0
    with:
      provider: openrouter
      base_url: `+server.URL+`
      api_key_name: DECISION_KEY
      model: jev-test
      state:
        message: ["${env.MESSAGE}", 2]
        secret: ${env.DECISION_KEY}
      questions:
        refund:
          type: noul
          instructions: {message: "${env.MESSAGE}"}
`)
			agent := dag.Agent()
			err := agent.Run(agent.Context)
			if mode == "failure" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			wantCalls := 2
			if mode == "success" {
				wantCalls = 1
			}
			mu.Lock()
			recorded := requests
			mu.Unlock()
			require.Len(t, recorded, wantCalls)
			for _, req := range recorded {
				require.NoError(t, req.err)
				var body map[string]any
				require.NoError(t, json.Unmarshal(req.body, &body))
				// The authored state reaches the provider verbatim, credential
				// included: the same endpoint already receives it as a bearer token.
				assert.Equal(t, map[string]any{"message": []any{"Refund please", float64(2)}, "secret": "decision-secret"}, body["state"])
				assert.Equal(t, "Bearer decision-secret", req.auth)
			}
			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.Len(t, status.Nodes, 1)
			node := status.Nodes[0]
			if mode == "failure" {
				assert.Equal(t, ir.NodeFailed, node.Status)
				assert.Nil(t, node.StepOutputsValue)
				assert.Nil(t, node.OutputValue)
				return
			}
			assert.Equal(t, ir.NodeSucceeded, node.Status)
			require.NotNil(t, node.OutputValue)
			assert.NotContains(t, *node.OutputValue, "decision-secret")
			require.NotNil(t, node.StepOutputsValue)
			var outputs map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(*node.StepOutputsValue), &outputs))
			assert.JSONEq(t, `"*******"`, string(outputs["id"]))
			assert.JSONEq(t, `{"refund":{"type":"noul","noul":0.9}}`, string(outputs["answers"]))
			var usage map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(outputs["usage"], &usage))
			assert.Equal(t, "0.0000042", string(usage["cost"]))
			assert.Equal(t, "9007199254740993", string(usage["sequence"]))
			assert.Equal(t, "12300000000000000000", string(usage["estimate"]))
			if mode == "retry" || mode == "retry_limit" {
				assert.Equal(t, 1, node.RetryCount)
			}
		})
	}
}

func TestSubDAGWithoutDeclaredOutputsPublishesNothing(t *testing.T) {
	outputsTestParallel(t)

	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - name: call
    action: dag.run
    with:
      dag: plain_child
---
name: plain_child
steps:
  - id: load
    run: echo scratch-value
    output: SCRATCH
`)
	dag.Agent().RunSuccess(t)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Len(t, status.Nodes, 1)
	assert.Nil(t, status.Nodes[0].OutputsValue)
}

// readOutputsFile reads the outputs.json file for a given DAG run
// Returns just the outputs map for backward compatibility with existing tests
func readOutputsFile(t *testing.T, th test.Helper, dag *ir.DAG) map[string]string {
	t.Helper()

	fullOutputs := readFullOutputsFile(t, th, dag)
	if fullOutputs == nil {
		return nil
	}
	return fullOutputs.Outputs
}

// readFullOutputsFile reads the full outputs.json file including metadata
func readFullOutputsFile(t *testing.T, th test.Helper, dag *ir.DAG) *ir.DAGRunOutputs {
	t.Helper()

	// Find the attempt directory
	dagRunsDir := th.Config.Paths.DAGRunsDir
	dagRunDir := filepath.Join(dagRunsDir, dag.Name, "dag-runs")

	// Walk to find the outputs.json file
	var outputsPath string
	_ = filepath.Walk(dagRunDir, func(path string, info os.FileInfo, err error) error {
		require.NoError(t, err)
		if info.Name() == filedagrun.OutputsFile {
			outputsPath = path
			return filepath.SkipAll
		}
		return nil
	})

	if outputsPath == "" {
		return nil
	}

	data, err := os.ReadFile(outputsPath)
	require.NoError(t, err)

	var outputs ir.DAGRunOutputs
	require.NoError(t, json.Unmarshal(data, &outputs))

	// Return nil if old format (no metadata)
	require.NotEmpty(t, outputs.Metadata.DAGRunID)
	return &outputs
}
