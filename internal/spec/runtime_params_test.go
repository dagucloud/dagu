// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuntimeParamsRetainWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dag, err := LoadYAML(ctx, []byte("name: parent\nlabels: [workspace=ops]\nsteps:\n  - run: echo parent\n---\nname: child\nsteps:\n  - run: echo child\n"))
	require.NoError(t, err)
	child, err := ResolveRuntimeParams(ctx, dag.LocalDAGs["child"], "", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	baseDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(baseDir, "ops"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "ops", "base.yaml"), []byte("smtp:\n  host: ops.example\n"), 0600))
	child, err = RefreshBaseSMTP(child, WithWorkspaceBaseConfigDir(baseDir))
	require.NoError(t, err)
	child, err = RebuildFromYAML(ctx, child)
	require.NoError(t, err)
	require.NotNil(t, child.SMTP)
	assert.Equal(t, "ops.example", child.SMTP.Host)
}

func TestResolveRuntimeParams(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: count
    default: 3
    type: integer
    minimum: 1
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "region=us-west-2 count=5", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-west-2", "count=5"}, resolved.Params)
	assert.JSONEq(t, `{"region":"us-west-2","count":"5"}`, resolved.ParamsJSON)
}

func TestResolveRuntimeParams_ValidatesEmptyRuntimeInput(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - name: region
    type: string
    required: true
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "region")
}

func TestResolveRuntimeParams_RequiresSource(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "runtime-params"}

	_, err := ResolveRuntimeParams(context.Background(), dag, "", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "source")
}

func TestResolveRuntimeParams_RejectsInvalidEnum(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "region=eu-central-1", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "region")
}

func TestResolveRuntimeParams_RejectsCoercionError(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - name: count
    type: integer
    required: true
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "count=abc", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `cannot coerce "abc" to integer`)
}

func TestResolveRuntimeParams_RejectsBoundaryViolation(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - name: count
    type: integer
    minimum: 1
    maximum: 5
    required: true
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "count=6", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "count")
}

func TestResolveRuntimeParams_PrefersLocationOverYamlData(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "params.schema.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{
  "type": "object",
  "properties": {
    "region": {
      "type": "string",
      "enum": ["us-east-1", "us-west-2"]
    }
  },
  "required": ["region"]
}`), 0o600))

	dagPath := filepath.Join(dir, "runtime-params.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: runtime-params
params:
  schema: params.schema.json
`), 0o600))

	dag, err := Load(context.Background(), dagPath, WithoutEval())
	require.NoError(t, err)
	require.NotEmpty(t, dag.Location)
	require.NotEmpty(t, dag.YamlData)
	dag.SourceFile = filepath.Join(dir, "authored.yaml")

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "region=us-east-1", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-east-1"}, resolved.Params)
	assert.Equal(t, dag.SourceFile, resolved.SourceFile)
}

func TestResolveRuntimeParams_ReloadsCopyAgainstAuthoredFile(t *testing.T) {
	t.Parallel()

	// A local child is reloaded from a temporary copy when it is enqueued or
	// selects a worker. A schema next to the authored file is still found.
	authoredDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(authoredDir, "schemas"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(authoredDir, "children"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(authoredDir, "schemas", "run.json"), []byte(`{
  "type": "object",
  "properties": {
    "region": {"type": "string", "enum": ["us-east-1", "us-west-2"]}
  }
}`), 0o600))

	yaml := []byte(`
name: unit-a
params:
  schema: ../schemas/run.json
`)
	authored := filepath.Join(authoredDir, "children", "unit-a.yaml")
	require.NoError(t, os.WriteFile(authored, yaml, 0o600))
	copied := filepath.Join(t.TempDir(), "unit-a-1234.yaml")
	require.NoError(t, os.WriteFile(copied, yaml, 0o600))

	dag, err := Load(context.Background(), authored, WithoutEval())
	require.NoError(t, err)
	dag.Location = copied
	dag.SourceFile = authored
	dag.YamlData = nil

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "region=us-west-2", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-west-2"}, resolved.Params)
	assert.Equal(t, authored, resolved.SourceFile)

	snapshot, err := ReloadRuntimeSnapshot(context.Background(), dag, "region=us-east-1", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-east-1"}, snapshot.Params)
}

func TestResolveRuntimeParams_LegacyNamedParamsPreservePositionalOverrides(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-params
params:
  - TAG: ""
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(context.Background(), dag, []string{"simple"}, ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"TAG=", "1=simple"}, resolved.Params)
}

// The params resolve without their evals, which the run evaluates.
func TestResolveRuntimeParams_LeavesParamEvalToTheRun(t *testing.T) {
	t.Setenv("WORK_DIR", "/tmp/work")

	yaml := []byte(`
name: runtime-eval
params:
  - name: base_dir
    eval: "$WORK_DIR/pipeline"
  - name: output_dir
    eval: "$base_dir/output"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Empty(t, resolved.Params)
	assert.Equal(t, []string{"base_dir", "output_dir"}, resolved.DeferredParams)

	evaluated, err := EvaluateDeferredParams(context.Background(), resolved, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"base_dir=/tmp/work/pipeline",
		"output_dir=/tmp/work/pipeline/output",
	}, evaluated.Params)
}

func TestResolveRuntimeParams_OverrideBeatsEvalAndFeedsLaterParams(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: runtime-eval-override
params:
  - name: base_dir
    eval: "/default/base"
  - name: output_dir
    eval: "$base_dir/output"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "base_dir=/custom/base", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"base_dir=/custom/base"}, resolved.Params)
	assert.Equal(t, []string{"output_dir"}, resolved.DeferredParams)

	evaluated, err := EvaluateDeferredParams(context.Background(), resolved, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"base_dir=/custom/base",
		"output_dir=/custom/base/output",
	}, evaluated.Params)
	assert.JSONEq(t, `{"base_dir":"/custom/base","output_dir":"/custom/base/output"}`, evaluated.ParamsJSON)
}

// A run placed by a param's eval gets the params as its caller wrote them and
// the values that the load computed. Other runs get the params alone. A load
// with them resolves the same values.
func TestStartParams(t *testing.T) {
	t.Parallel()

	const queue = "queue: q-${params.zone}\n"
	const typed = "params:\n  - name: region\n    eval: us east\n  - name: count\n    type: integer\n    default: 3\n"
	const positional = "params:\n  - name: region\n    eval: us east\n  - bee\n"
	for _, tt := range []struct {
		name, yaml string
		params     any
		want       string
	}{
		{name: "NoParams", yaml: queue + typed, params: "", want: `region="us east" zone="a"`},
		{name: "Tokens", yaml: queue + typed, params: "count=5", want: `count="5" region="us east" zone="a"`},
		{name: "List", yaml: queue + typed, params: []string{`count="5"`, `region="eu west"`}, want: `count="5" region="eu west" zone="a"`},
		{name: "JSONInList", yaml: typed, params: []string{`{"count": 5}`, `region="eu west"`}, want: `count="5" region="eu west"`},
		{name: "OpenQuote", yaml: queue + positional, params: `"x`, want: `"x" zone="a"`},
		{name: "PositionalDefault", yaml: queue + positional, params: "", want: `region="us east" zone="a"`},
		{name: "JSONObject", yaml: queue + typed, params: `{"count": 5}`, want: `{"count": 5,"region":"us east","zone":"a"}`},
		{name: "JSONEmptyObject", yaml: queue + typed, params: `{}`, want: `{"region":"us east","zone":"a"}`},
		{name: "JSONArray", yaml: queue + positional, params: `["x"]`, want: `["x",{"zone":"a"}]`},
		{name: "JSONGivesTheParam", yaml: queue + typed, params: `{"zone":"<b>"}`, want: `{"zone":"<b>","region":"us east"}`},
		{name: "NoFieldReadsAParam", yaml: typed, params: `{"count": 5}`, want: `{"count": 5}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			base := filepath.Join(t.TempDir(), "base.yaml")
			require.NoError(t, os.WriteFile(base, []byte("params:\n  - name: zone\n    eval: a\n"), 0o600))
			load := func(params any) *ir.DAG {
				dag, err := LoadYAML(context.Background(), []byte(tt.yaml), WithParams(params), WithBaseConfig(base))
				require.NoError(t, err)
				return dag
			}

			dag := load(tt.params)
			started := StartParams(dag)
			assert.Equal(t, tt.want, started)
			assert.Equal(t, dag.Params, load(started).Params)
		})
	}
}

func TestResolveRuntimeParams_RejectsUnknownNamedParam_InlineTyped(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: reject-unknown
params:
  - name: region
    type: string
    required: true
steps:
  - name: echo
    run: echo "$region"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "region=us-west-2 regoin=typo", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regoin")
}

func TestResolveRuntimeParams_AcceptsKnownNamedParam_InlineTyped(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: accept-known
params:
  - name: region
    type: string
    required: true
steps:
  - name: echo
    run: echo "$region"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "region=us-west-2", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-west-2"}, resolved.Params)
}

func TestResolveRuntimeParams_AcceptsWebhookPayload_InlineTyped(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: accept-webhook-payload
params:
  - name: idea
    type: string
    required: true
steps:
  - name: echo
    run: echo "$idea"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(
		context.Background(),
		dag,
		`idea=ship WEBHOOK_PAYLOAD="{\"event\":\"push\"}"`,
		ResolveRuntimeParamsOptions{},
	)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"idea=ship",
		`WEBHOOK_PAYLOAD={"event":"push"}`,
	}, resolved.Params)
	assert.JSONEq(t, `{"idea":"ship","WEBHOOK_PAYLOAD":"{\"event\":\"push\"}"}`, resolved.ParamsJSON)
}

func TestResolveRuntimeParams_AcceptsWebhookHeaders_InlineTyped(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: accept-webhook-headers
params:
  - name: idea
    type: string
    required: true
steps:
  - name: echo
    run: echo "$idea"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	resolved, err := ResolveRuntimeParams(
		context.Background(),
		dag,
		`idea=ship WEBHOOK_HEADERS="{\"x-github-event\":[\"push\"]}"`,
		ResolveRuntimeParamsOptions{},
	)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"idea=ship",
		`WEBHOOK_HEADERS={"x-github-event":["push"]}`,
	}, resolved.Params)
	assert.JSONEq(t, `{"idea":"ship","WEBHOOK_HEADERS":"{\"x-github-event\":[\"push\"]}"}`, resolved.ParamsJSON)
}

func TestResolveLegacyRuntimePairs_InternalOverridesLastWriteWins(t *testing.T) {
	t.Parallel()

	pairs, err := resolveLegacyRuntimePairs(
		&dagParamPlan{},
		`WEBHOOK_PAYLOAD=first`,
		[]string{`WEBHOOK_PAYLOAD=second`},
	)
	require.NoError(t, err)
	assert.Equal(t, []paramPair{
		{Name: "WEBHOOK_PAYLOAD", Value: "second"},
	}, pairs)
}

func TestResolveLegacyRuntimePairs_WebhookHeadersInternalOverridesLastWriteWins(t *testing.T) {
	t.Parallel()

	pairs, err := resolveLegacyRuntimePairs(
		&dagParamPlan{},
		`WEBHOOK_HEADERS=first`,
		[]string{`WEBHOOK_HEADERS=second`},
	)
	require.NoError(t, err)
	assert.Equal(t, []paramPair{
		{Name: "WEBHOOK_HEADERS", Value: "second"},
	}, pairs)
}

func TestSplitPassThroughOverridePairs_DeclaredWebhookPayloadStaysUserParam(t *testing.T) {
	t.Parallel()

	userPairs, passThroughPairs := splitPassThroughOverridePairs(
		[]paramPair{{Name: "WEBHOOK_PAYLOAD", Value: "42"}},
		map[string]struct{}{"WEBHOOK_PAYLOAD": {}},
		nil,
	)

	assert.Equal(t, []paramPair{{Name: "WEBHOOK_PAYLOAD", Value: "42"}}, userPairs)
	assert.Empty(t, passThroughPairs)
}

func TestSplitPassThroughOverridePairs_DeclaredWebhookHeadersStaysUserParam(t *testing.T) {
	t.Parallel()

	userPairs, passThroughPairs := splitPassThroughOverridePairs(
		[]paramPair{{Name: "WEBHOOK_HEADERS", Value: "42"}},
		map[string]struct{}{"WEBHOOK_HEADERS": {}},
		nil,
	)

	assert.Equal(t, []paramPair{{Name: "WEBHOOK_HEADERS", Value: "42"}}, userPairs)
	assert.Empty(t, passThroughPairs)
}

func TestResolveRuntimeParams_RejectsUnknownNamedParam_LegacyNamed(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: reject-unknown-legacy
params:
  - region: us-east-1
steps:
  - name: echo
    run: echo "$region"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "region=us-west-2 regoin=typo", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regoin")
}

// A param becomes an environment variable of every step, so a DAG that
// declares no named params takes none.
func TestResolveRuntimeParams_RejectsNamedParamWhenNoneDeclared(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: no-params
steps:
  - name: echo
    run: echo hello
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, "foo=bar", ResolveRuntimeParamsOptions{})
	require.ErrorContains(t, err, `unknown parameter(s): "foo"; the DAG declares no named parameters`)

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "first second", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"1=first", "2=second"}, resolved.Params)
}

func TestResolveRuntimeParams_RejectsUnknownViaJSON_InlineTyped(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: reject-json-unknown
params:
  - name: region
    type: string
    required: true
steps:
  - name: echo
    run: echo "$region"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	dag.YamlData = yaml

	_, err = ResolveRuntimeParams(context.Background(), dag, `{"region":"us-west-2","regoin":"typo"}`, ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regoin")
}

func TestResolveRuntimeParams_ExternalSchemaRejectsUnknownWhenForbidden(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "params.schema.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{
  "type": "object",
  "properties": {
    "region": {
      "type": "string"
    }
  },
  "required": ["region"],
  "additionalProperties": false
}`), 0o600))

	dagPath := filepath.Join(dir, "external-reject.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: external-reject
params:
  schema: params.schema.json
`), 0o600))

	dag, err := Load(context.Background(), dagPath, WithoutEval())
	require.NoError(t, err)

	_, err = ResolveRuntimeParams(context.Background(), dag, "region=us-west-2 regoin=typo", ResolveRuntimeParamsOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "regoin")
}

func TestResolveRuntimeParams_ExternalSchemaAllowsExtraWhenPermitted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "params.schema.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{
  "type": "object",
  "properties": {
    "region": {
      "type": "string"
    }
  },
  "required": ["region"],
  "additionalProperties": true
}`), 0o600))

	dagPath := filepath.Join(dir, "external-allow.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: external-allow
params:
  schema: params.schema.json
`), 0o600))

	dag, err := Load(context.Background(), dagPath, WithoutEval())
	require.NoError(t, err)

	resolved, err := ResolveRuntimeParams(context.Background(), dag, "region=us-west-2 extra=ok", ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.NotNil(t, resolved)
}

func TestResolveRuntimeParams_ExternalSchemaAcceptsWebhookPayloadWhenClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "params.schema.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{
  "type": "object",
  "properties": {
    "idea": {
      "type": "string"
    }
  },
  "required": ["idea"],
  "additionalProperties": false
}`), 0o600))

	dagPath := filepath.Join(dir, "external-webhook-payload.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: external-webhook-payload
params:
  schema: params.schema.json
`), 0o600))

	dag, err := Load(context.Background(), dagPath, WithoutEval())
	require.NoError(t, err)

	resolved, err := ResolveRuntimeParams(
		context.Background(),
		dag,
		`idea=ship WEBHOOK_PAYLOAD="{\"event\":\"push\"}"`,
		ResolveRuntimeParamsOptions{},
	)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"idea=ship",
		`WEBHOOK_PAYLOAD={"event":"push"}`,
	}, resolved.Params)
	assert.JSONEq(t, `{"idea":"ship","WEBHOOK_PAYLOAD":"{\"event\":\"push\"}"}`, resolved.ParamsJSON)
}

// A value the schema does not type is decoded only to validate it, so the run,
// a rebuild from its saved params, and the start form all keep the text the
// caller supplied.
func TestLoad_ExternalSchemaKeepsUntypedValueText(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "params.schema.json"), []byte(`{
  "type": "object",
  "properties": {"BLOCKLIST_FN": {"type": "string", "default": "et_block.netset"}},
  "additionalProperties": true
}`), 0o600))
	dagPath := filepath.Join(dir, "untyped-text.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: untyped-text
params:
  schema: params.schema.json
  values:
    VERSION: "1.10"
    RATIOS: "[1.10, 2.50]"
`), 0o600))

	dag, err := Load(context.Background(), dagPath, WithParams("CUSTOMER_ID=12345678901234567"))
	require.NoError(t, err)
	want := []string{
		"BLOCKLIST_FN=et_block.netset",
		"CUSTOMER_ID=12345678901234567",
		"RATIOS=[1.10, 2.50]",
		"VERSION=1.10",
	}
	assert.Equal(t, want, dag.Params)

	rebuilt, err := ResolveRuntimeParams(context.Background(), dag, dag.Params, ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, want, rebuilt.Params)

	defaults := map[string]any{}
	for _, def := range dag.ParamDefs {
		defaults[def.Name] = def.Default
	}
	assert.Equal(t, "1.10", defaults["VERSION"])
	assert.Equal(t, "[1.10, 2.50]", defaults["RATIOS"])
}

// Defaults the schema fills into an untyped object value reach the run without
// changing the numbers the caller wrote.
func TestLoad_ExternalSchemaFillsDefaultsIntoUntypedValue(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "params.schema.json"), []byte(`{
  "type": "object",
  "properties": {
    "CONFIG": {
      "type": "object",
      "properties": {"retries": {"type": "integer", "default": 2}}
    }
  }
}`), 0o600))
	dagPath := filepath.Join(dir, "untyped-defaults.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: untyped-defaults
params:
  schema: params.schema.json
  values:
    CONFIG: '{"ratio": 1.10, "id": 12345678901234567}'
`), 0o600))

	dag, err := Load(context.Background(), dagPath)
	require.NoError(t, err)
	assert.Equal(t, []string{`CONFIG={"id":12345678901234567,"ratio":1.10,"retries":2}`}, dag.Params)

	resolved, err := ResolveRuntimeParams(context.Background(), dag, []string{`CONFIG={"ratio": 0.50}`}, ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{`CONFIG={"ratio":0.50,"retries":2}`}, resolved.Params)
}

// The run receives untyped numbers as written, so validation must compare them
// at that exact value rather than at a rounded float.
func TestResolveRuntimeParams_ExternalSchemaValidatesUntypedNumbersExactly(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "params.schema.json"), []byte(`{
  "type": "object",
  "properties": {
    "LIMIT": {"maximum": 9007199254740992},
    "CONFIG": {
      "type": "object",
      "properties": {"id": {"type": "integer", "maximum": 9007199254740992}}
    }
  }
}`), 0o600))
	dagPath := filepath.Join(dir, "untyped-bounds.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
name: untyped-bounds
params:
  schema: params.schema.json
`), 0o600))
	dag, err := Load(context.Background(), dagPath, WithoutEval())
	require.NoError(t, err)

	for _, override := range []string{"LIMIT=9007199254740993", `CONFIG={"id": 9007199254740993}`} {
		_, err := ResolveRuntimeParams(context.Background(), dag, []string{override}, ResolveRuntimeParamsOptions{})
		require.ErrorContains(t, err, "maximum", override)
	}

	resolved, err := ResolveRuntimeParams(context.Background(), dag, []string{"LIMIT=9007199254740992", `CONFIG={"id": 9007199254740992}`}, ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{`CONFIG={"id": 9007199254740992}`, "LIMIT=9007199254740992"}, resolved.Params)
}

// Runtime overrides of an inline schema are validated the same way, so their
// untyped values keep the supplied text too.
func TestResolveRuntimeParams_InlineSchemaKeepsUntypedValueText(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
name: inline-untyped-text
params:
  type: object
  additionalProperties: true
  properties:
    CONFIG:
      type: object
      properties:
        retries:
          type: integer
          default: 2
steps:
  - run: echo ok
`))
	require.NoError(t, err)

	resolved, err := ResolveRuntimeParams(context.Background(), dag, []string{"VERSION=1.10", `CONFIG={"ratio": 1.10}`}, ResolveRuntimeParamsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{`CONFIG={"ratio":1.10,"retries":2}`, "VERSION=1.10"}, resolved.Params)
}

// Scheduled, queued, and retried runs rebuild a DAG from the params its run
// saved, which include the ones the base config declares. The rebuild must
// accept them whichever way the DAG declares its own params, keep the saved
// values, and list each name once in the order of the first build.
func TestResolveRuntimeParams_BaseConfigParams(t *testing.T) {
	t.Parallel()

	baseConfig := []byte(`
params:
  - name: DAY_OF_WEEK
    type: integer
    default: 3
  - name: BLOCKLIST_FN
    default: base.netset
`)
	schema := []byte(`{
  "type": "object",
  "properties": {
    "BLOCKLIST_FN": {"type": "string", "default": "et_block.netset"},
    "IPSET": {"type": "string", "default": "et_block"}
  },
  "additionalProperties": false
}`)

	tests := []struct {
		name   string
		params string
	}{
		{
			name: "InlineDefinition",
			params: `
  - name: BLOCKLIST_FN
    default: et_block.netset
  - name: IPSET
    default: et_block`,
		},
		{
			name: "LegacyNamed",
			params: `
  - BLOCKLIST_FN: et_block.netset
  - IPSET: et_block`,
		},
		{
			name: "InlineSchema",
			params: `
  type: object
  additionalProperties: false
  properties:
    BLOCKLIST_FN:
      type: string
      default: et_block.netset
    IPSET:
      type: string
      default: et_block`,
		},
		{
			name: "ExternalSchema",
			params: `
  schema: params.schema.json`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "params.schema.json"), schema, 0o600))
			dagPath := filepath.Join(dir, "refresh.yaml")
			require.NoError(t, os.WriteFile(dagPath, []byte("params:"+tt.params+"\nsteps:\n  - run: echo ok\n"), 0o600))

			dag, err := Load(ctx, dagPath, WithBaseConfigContent(baseConfig))
			require.NoError(t, err)
			assert.Equal(t, []string{"DAY_OF_WEEK=3", "BLOCKLIST_FN=et_block.netset", "IPSET=et_block"}, dag.Params)

			saved := []string{"DAY_OF_WEEK=5", "BLOCKLIST_FN=saved.netset", "IPSET=et_block"}
			resolved, err := ResolveRuntimeParams(ctx, dag, saved, ResolveRuntimeParamsOptions{})
			require.NoError(t, err)
			assert.Equal(t, saved, resolved.Params)

			rebuilt, err := RebuildFromYAML(ctx, resolved)
			require.NoError(t, err)
			assert.Equal(t, saved, rebuilt.Params)

			_, err = ResolveRuntimeParams(ctx, dag, []string{"TYPO=1"}, ResolveRuntimeParamsOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "TYPO")
		})
	}
}

// A run that reuses another takes the values that it computed, up to the first
// param whose value or definition differs.
func TestReusableValues(t *testing.T) {
	t.Parallel()

	const source = `params:
  - name: region
    default: us
  - name: stamp
    eval: "$(date +%s)-${params.region}"
  - name: label
    eval: "${params.stamp}!"
  - name: note
    default: none
steps:
  - run: echo step
`
	recorded := []string{"region=us", "stamp=1-us", "label=1-us!", "note=none"}
	for _, tt := range []struct {
		name     string
		edit     *strings.Replacer
		params   string
		recorded []string
		want     []string
	}{
		{name: "Unchanged", recorded: recorded, want: []string{"stamp=1-us", "label=1-us!"}},
		{name: "StepChanged", edit: strings.NewReplacer("echo step", "echo other"), recorded: recorded, want: []string{"stamp=1-us", "label=1-us!"}},
		{name: "LaterParamChanged", params: "note=new", recorded: recorded, want: []string{"stamp=1-us", "label=1-us!"}},
		{name: "EarlierParamChanged", params: "region=eu", recorded: recorded},
		{name: "OtherValueGiven", params: "stamp=2-us", recorded: recorded},
		{name: "SameValueGiven", params: "stamp=1-us", recorded: recorded, want: []string{"label=1-us!"}},
		{name: "DefinitionChanged", edit: strings.NewReplacer("}!", "}?"), recorded: recorded, want: []string{"stamp=1-us"}},
		{name: "TypeChanged", edit: strings.NewReplacer("name: stamp", "name: stamp\n    type: string"), recorded: recorded},
		{name: "NoValueRecorded", recorded: []string{"region=us"}},
		{name: "ReadsTheRun", edit: strings.NewReplacer("}!", "}-${context.run.id}"), recorded: recorded, want: []string{"stamp=1-us"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			earlier, err := LoadYAML(context.Background(), []byte(source), DeferAllParamEvals())
			require.NoError(t, err)
			text := source
			if tt.edit != nil {
				text = tt.edit.Replace(source)
			}
			dag, err := LoadYAML(context.Background(), []byte(text), DeferAllParamEvals(), WithParams(tt.params))
			require.NoError(t, err)
			assert.Equal(t, tt.want, ReusableValues(dag, earlier, tt.recorded))
		})
	}

	t.Run("BaseConfig", func(t *testing.T) {
		t.Parallel()
		load := func(eval string) *ir.DAG {
			dag, err := LoadYAML(context.Background(), []byte("steps:\n  - run: echo step\n"), DeferAllParamEvals(),
				WithBaseConfigContent([]byte("params:\n  - name: zone\n    eval: \""+eval+"\"\n")))
			require.NoError(t, err)
			return dag
		}
		assert.Equal(t, []string{"zone=z"}, ReusableValues(load("$(echo z)"), load("$(echo z)"), []string{"zone=z"}))
		assert.Empty(t, ReusableValues(load("$(echo y)"), load("$(echo z)"), []string{"zone=z"}))
	})
}

func TestToFloat64_RejectsUnsafeIntegerPrecision(t *testing.T) {
	t.Parallel()

	_, err := toFloat64(int64(maxSafeFloat64Integer + 1))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "safe range")
}

func TestInt64FromUint64_ConvertsDirectly(t *testing.T) {
	t.Parallel()

	value, err := int64FromUint64(maxInt64AsUint)
	require.NoError(t, err)
	assert.Equal(t, int64(maxInt64AsUint), value)
}

// A JSON-form params argument keeps each number as written and passes an
// object or array value on as JSON.
func TestLoad_JSONParamsKeepValueText(t *testing.T) {
	t.Parallel()

	schemaDAG := []byte(`
name: json-params-schema
params:
  schema:
    type: object
    properties:
      version: {}
      customer_id: {}
      config: {type: object}
`)
	dag, err := LoadYAML(context.Background(), schemaDAG, WithParams(`{"version": 1.10, "customer_id": 98765432109876543, "config": {"ratio": 1.10, "note": "<a&b>"}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{
		`config={"note":"<a&b>","ratio":1.10}`,
		"customer_id=98765432109876543",
		"version=1.10",
	}, dag.Params)

	legacyDAG := []byte(`
name: json-params-legacy
params:
  - ID: 0
  - TAGS: none
`)
	dag, err = LoadYAML(context.Background(), legacyDAG, WithParams(`{"ID": 98765432109876543, "TAGS": ["a", 1.10]}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"ID=98765432109876543", `TAGS=["a",1.10]`}, dag.Params)
}
