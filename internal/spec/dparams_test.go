// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInlineParamDefs_EvalFailureReportedOnce(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell snippet")
	}

	yaml := []byte(`
params:
  - name: v
    type: string
    eval: "` + "`exit 3`" + `"
steps:
  - name: ok
    command: "true"
`)

	_, err := LoadYAML(context.Background(), yaml, WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.Error(t, err)
	assert.Equal(t, 1, strings.Count(err.Error(), "field 'params'"),
		"one failing eval must be reported exactly once, got: %s", err)
}

func TestInlineParamDefs_MetadataAndExecution(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: inline-params
params:
  - name: region
    description: AWS region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: instance_count
    default: 3
    type: integer
    minimum: 1
    maximum: 10
  - name: debug
    default: false
    type: boolean
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 3)
	assert.Equal(t, "region", dag.ParamDefs[0].Name)
	assert.Equal(t, ir.ParamDefTypeString, dag.ParamDefs[0].Type)
	assert.True(t, dag.ParamDefs[0].Required)
	assert.Nil(t, dag.ParamDefs[0].Default)
	assert.Equal(t, int64(3), dag.ParamDefs[1].Default)
	assert.Equal(t, false, dag.ParamDefs[2].Default)
	assert.Equal(t, `instance_count="3" debug="false"`, dag.DefaultParams)
	assert.JSONEq(t, `{"instance_count":"3","debug":"false"}`, dag.ParamsJSON)

	_, err = LoadYAML(context.Background(), yaml, WithoutEval(), WithParams(""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "region")

	dag, err = LoadYAML(
		context.Background(),
		yaml,
		WithoutEval(),
		WithParams(`[{"region":"us-west-2"},{"instance_count":"5"},{"debug":"true"}]`),
	)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"region=us-west-2",
		"instance_count=5",
		"debug=true",
	}, dag.Params)
	assert.JSONEq(t, `[{"region":"us-west-2"},{"instance_count":"5"},{"debug":"true"}]`, dag.ParamsJSON)
}

func TestInlineParamDefs_MixedLegacyAndInline(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: mixed-params
params:
  - name: environment
    type: string
    enum: [dev, staging, prod]
    default: staging
  - TAG: latest
  - DRY_RUN: "true"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 3)

	assert.Equal(t, "environment", dag.ParamDefs[0].Name)
	assert.Equal(t, ir.ParamDefTypeString, dag.ParamDefs[0].Type)
	assert.Equal(t, "staging", dag.ParamDefs[0].Default)

	assert.Equal(t, "TAG", dag.ParamDefs[1].Name)
	assert.Equal(t, ir.ParamDefTypeString, dag.ParamDefs[1].Type)
	assert.Equal(t, "latest", dag.ParamDefs[1].Default)

	assert.Equal(t, "DRY_RUN", dag.ParamDefs[2].Name)
	assert.Equal(t, "true", dag.ParamDefs[2].Default)
	assert.Equal(t, `environment="staging" TAG="latest" DRY_RUN="true"`, dag.DefaultParams)
}

func TestInlineParamDefs_StringDefaultInDecimalForm(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: decimal-default
params:
  - name: limit
    type: string
    default: 1500000.5
`)

	dag, err := LoadYAML(context.Background(), yaml)
	require.NoError(t, err)
	assert.Equal(t, []string{"limit=1500000.5"}, dag.Params)
}

// A default written with no value is empty text, as in the short form.
func TestInlineParamDefs_NullDefault(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: null-default
params:
  - name: notes
    default:
  - region:
`)

	dag, err := LoadYAML(context.Background(), yaml)
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 2)
	assert.Equal(t, "", dag.ParamDefs[0].Default)
	assert.Equal(t, []string{"notes=", "region="}, dag.Params)
}

func TestInlineParamDefs_DescriptionOnlyDefaultsToString(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: described-inline-param
params:
  - name: notes
    description: Free-form operator notes
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 1)
	assert.Equal(t, "notes", dag.ParamDefs[0].Name)
	assert.Equal(t, ir.ParamDefTypeString, dag.ParamDefs[0].Type)
	assert.Equal(t, "Free-form operator notes", dag.ParamDefs[0].Description)
	assert.Nil(t, dag.ParamDefs[0].Default)
	assert.Empty(t, dag.Params)
	assert.Empty(t, dag.DefaultParams)
}

// A title labels the parameter in start forms while the name stays the
// identifier, so both the definition and the rendered schema carry it.
func TestInlineParamDefs_Title(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: titled-inline-param
params:
  - name: region
    title: AWS region
    description: Region the instances are launched in.
    enum: [us-east-1, us-west-2]
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 1)
	assert.Equal(t, "region", dag.ParamDefs[0].Name)
	assert.Equal(t, "AWS region", dag.ParamDefs[0].Title)

	var schema struct {
		Properties map[string]struct {
			Title string `json:"title"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(dag.ParamSchema, &schema))
	assert.Equal(t, "AWS region", schema.Properties["region"].Title)
}

func TestInlineParamDefs_RejectDuplicateNames(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: duplicate-inline-params
params:
  - region=us-east-1
  - name: region
    type: string
    default: us-west-2
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `duplicate parameter name "region"`)
}

func TestInlineParamDefs_RejectDefaultPatternMismatch(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-inline-default
params:
  - name: project_name
    type: string
    default: INVALID_NAME
    pattern: "^[a-z][a-z0-9-]*$"
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `default does not match pattern`)
}

func TestInlineParamDefs_RejectNonStringText(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"title", "description"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			yaml := []byte(`
name: invalid-inline-text
params:
  - name: notes
    ` + field + `: 123
`)

			_, err := LoadYAML(context.Background(), yaml, WithoutEval())
			require.Error(t, err)
			assert.Contains(t, err.Error(), field+` must be a string`)
		})
	}
}

func TestInlineParamDefs_EvalResolvesForTheRun(t *testing.T) {
	t.Setenv("WORK_DIR", "/tmp/work")
	ctx := context.Background()
	if runtime.GOOS == "windows" {
		ctx = config.WithConfig(ctx, &config.Config{
			Core: config.Core{DefaultShell: "cmd"},
		})
	}

	yaml := []byte(`
name: eval-params
params:
  - name: base_dir
    eval: "$WORK_DIR/pipeline"
  - name: output_dir
    eval: "$base_dir/output"
  - name: parallelism
    type: integer
    eval: "` + "`echo 7`" + `"
`)

	dag, err := LoadYAML(ctx, yaml, WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"base_dir=/tmp/work/pipeline",
		"output_dir=/tmp/work/pipeline/output",
		"parallelism=7",
	}, dag.Params)
	assert.Equal(t, `base_dir="/tmp/work/pipeline" output_dir="/tmp/work/pipeline/output" parallelism="7"`, dag.DefaultParams)
	assert.JSONEq(t, `{"base_dir":"/tmp/work/pipeline","output_dir":"/tmp/work/pipeline/output","parallelism":"7"}`, dag.ParamsJSON)
	require.Len(t, dag.ParamDefs, 3)
	assert.Nil(t, dag.ParamDefs[0].Default)
	assert.Nil(t, dag.ParamDefs[1].Default)
	assert.Nil(t, dag.ParamDefs[2].Default)
}

func TestInlineParamDefs_EvalOverrideWinsAndFeedsLaterParams(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-override
params:
  - name: base_dir
    eval: "/default/base"
  - name: output_dir
    eval: "$base_dir/output"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(`base_dir=/custom/base`), WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"base_dir=/custom/base",
		"output_dir=/custom/base/output",
	}, dag.Params)
	assert.Equal(t, `base_dir="/custom/base" output_dir="/custom/base/output"`, dag.DefaultParams)
	assert.JSONEq(t, `{"base_dir":"/custom/base","output_dir":"/custom/base/output"}`, dag.ParamsJSON)
}

func TestInlineParamDefs_EvalExplicitEmptyOverrideWins(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-empty-override
params:
  - name: base_dir
    eval: "/default/base"
  - name: output_dir
    eval: "$base_dir/output"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(`base_dir=""`), WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"base_dir=",
		"output_dir=/output",
	}, dag.Params)
	assert.Equal(t, `base_dir="" output_dir="/output"`, dag.DefaultParams)
	assert.JSONEq(t, `{"base_dir":"","output_dir":"/output"}`, dag.ParamsJSON)
}

func TestInlineParamDefs_EvalOverrideDoesNotReexecuteUnchangedParams(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell semantics")
	}

	countFile := filepath.Join(t.TempDir(), "eval-count")
	t.Setenv("EVAL_COUNT_FILE", countFile)

	yaml := []byte(`
name: eval-single-execution
params:
  - name: token
    eval: "` + "`sh -c 'n=0; [ -f $EVAL_COUNT_FILE ] && n=$(cat $EVAL_COUNT_FILE); n=$((n+1)); printf %s $n > $EVAL_COUNT_FILE; printf token-%s $n'`" + `"
  - name: mode
    default: default
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(`mode=override`), WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"token=token-1",
		"mode=override",
	}, dag.Params)
	assert.Equal(t, `token="token-1" mode="override"`, dag.DefaultParams)

	data, err := os.ReadFile(countFile)
	require.NoError(t, err)
	assert.Equal(t, "1", string(data))
}

func TestInlineParamDefs_EvalFailureFallsBackToDefault(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-fallback
params:
  - name: run_date
    eval: "` + "`command_that_does_not_exist_12345`" + `"
    default: fallback-date
`)

	dag, err := LoadYAML(context.Background(), yaml, WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{"run_date=fallback-date"}, dag.Params)
	assert.Equal(t, `run_date="fallback-date"`, dag.DefaultParams)
}

func TestInlineParamDefs_EvalFailureWithoutDefaultFails(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-failure
params:
  - name: run_date
    eval: "` + "`command_that_does_not_exist_12345`" + `"
`)

	_, err := LoadYAML(context.Background(), yaml, WithRunValues(nil, cmnvalue.BuiltinContext{}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `parameter "run_date" eval failed`)
}

func TestInlineParamDefs_EvalRespectsWithoutEval(t *testing.T) {
	t.Setenv("WORK_DIR", "/tmp/work")

	yaml := []byte(`
name: eval-noeval
params:
  - name: work_dir
    eval: "$WORK_DIR/pipeline"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	assert.Empty(t, dag.Params)
	assert.Empty(t, dag.DefaultParams)
	assert.Empty(t, dag.ParamsJSON)
}

func TestInlineParamDefs_RejectNonStringEval(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-inline-eval
params:
  - name: run_date
    eval: 123
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `eval must be a string`)
}

func TestInlineParamDefs_RejectBlankEval(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-inline-eval
params:
  - name: run_date
    eval: "   "
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `eval must not be empty`)
}

func TestInlineParamDefs_RejectLegacyNestedMapSyntax(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-inline-shape
params:
  - region:
      type: string
      default: us-west-2
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must use object form with name")
	assert.Contains(t, err.Error(), "rewrite")
}

func TestInlineParamDefs_RejectNameOnlyEntry(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-inline-name-only
params:
  - name: foo
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `must define at least one field in addition to name`)
}

func TestLegacyParamsMap_AllowsSchemaKey(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: legacy-schema-key
params:
  schema: prod
  region: us
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us", "schema=prod"}, dag.Params)
	assert.Equal(t, `region="us" schema="prod"`, dag.DefaultParams)
}

func TestLegacyParamsMap_AllowsBooleanSchemaKeyWithoutValues(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: legacy-boolean-schema-key
params:
  schema: true
  debug: false
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	assert.Equal(t, []string{"debug=false", "schema=true"}, dag.Params)
	assert.Equal(t, `debug="false" schema="true"`, dag.DefaultParams)
}

func TestInlineParamDefs_RejectNegativeStringLengthConstraint(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: invalid-negative-length
params:
  - name: project
    type: string
    min_length: -1
`)

	_, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `min_length must be non-negative`)
}

func TestInlineParamDefs_LocalDAGYamlReload(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: inline-subdag-parent
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: inline-subdag-child

---
name: inline-subdag-child
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: count
    type: integer
    minimum: 1
    maximum: 10
    required: true
  - name: debug
    type: boolean
    required: true
steps:
  - name: shell-values
    run: echo "region=$region count=$count debug=$debug"
`)

	dir := t.TempDir()
	path := filepath.Join(dir, "inline-subdag.yaml")
	require.NoError(t, os.WriteFile(path, yaml, 0o600))

	dag, err := Load(context.Background(), path, WithoutEval())
	require.NoError(t, err)

	child, ok := dag.LocalDAGs["inline-subdag-child"]
	require.True(t, ok)
	require.NotEmpty(t, child.YamlData)

	tempFile, err := fileutil.CreateTempDAGFile("spec-tests", child.Name, child.YamlData)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(tempFile) })

	reloaded, err := Load(
		context.Background(),
		tempFile,
		WithoutEval(),
		WithName(child.Name),
		WithParams("region=us-west-2 count=5 debug=true"),
	)
	require.NoError(t, err)
	require.Equal(t, []string{"region=us-west-2", "count=5", "debug=true"}, reloaded.Params)
}

// The schema library decodes enum members and defaults as float64, which
// rounds integers above 2^53. A number param keeps float64 members and
// defaults, an integer param keeps exact ones in every branch, and a boolean
// property schema and an object default still load.
func TestExternalSchemaParams_KeepLargeIntegers(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: schema-large-integers
params:
  schema:
    type: object
    properties:
      unused: false
      serial:
        type: integer
        enum: [9007199254740993]
      limit:
        type: integer
        enum: [9007199254740993]
        default: 9007199254740993
      weight:
        type: number
        enum: [9007199254740993]
      scale:
        type: number
        enum: [9007199254740993]
        default: 9007199254740993
      level:
        type: integer
        default: 9007199254740993
        oneOf:
          - type: number
            const: 9007199254740993
      config:
        type: object
        properties:
          id:
            type: integer
            enum: [9007199254740993]
        default:
          id: 9007199254740993
`)

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval(), WithParams("serial=9007199254740993 weight=9007199254740993"))
	require.NoError(t, err)
	assert.Contains(t, dag.Params, "serial=9007199254740993")
	assert.Contains(t, dag.Params, "limit=9007199254740993")
}

func TestExternalSchemaParamDefs_MetadataAndExecution(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "params.schema.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{
  "type": "object",
  "properties": {
    "region": {
      "type": "string",
      "description": "Target region",
      "enum": ["us-east-1", "us-west-2"]
    },
    "count": {
      "type": "integer",
      "minimum": 1,
      "maximum": 10,
      "default": 3
    }
  },
  "required": ["region"]
}`), 0o600))

	yaml := []byte("name: schema-params\nparams:\n  schema: " + schemaPath + "\n")

	dag, err := LoadYAML(context.Background(), yaml, WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.ParamDefs, 2)
	assert.Equal(t, "count", dag.ParamDefs[0].Name)
	assert.Equal(t, float64(3), dag.ParamDefs[0].Default)
	assert.Equal(t, "region", dag.ParamDefs[1].Name)
	assert.True(t, dag.ParamDefs[1].Required)
	assert.Nil(t, dag.ParamDefs[1].Default)
	assert.Equal(t, `count="3"`, dag.DefaultParams)

	_, err = LoadYAML(context.Background(), yaml, WithoutEval(), WithParams(""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "region")

	dag, err = LoadYAML(context.Background(), yaml, WithoutEval(), WithParams("region=us-east-1 count=4"))
	require.NoError(t, err)
	assert.Equal(t, []string{"count=4", "region=us-east-1"}, dag.Params)
	assert.JSONEq(t, `{"region":"us-east-1","count":"4"}`, dag.ParamsJSON)
}

// Every eval waits for the run: a load without run values leaves it unset.
// A param the caller gives keeps its value.
func TestInlineParamDefs_EvalWaitsForTheRun(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-run-values
dates:
  target_day: -1d
params:
  - name: region
    eval: "us-east-1"
  - name: day
    eval: "${dates.target_day}"
  - name: run
    eval: "${context.run.id}"
  - name: path
    eval: "/data/$region"
`)

	dag, err := LoadYAML(context.Background(), yaml)
	require.NoError(t, err)
	assert.Empty(t, dag.Params)
	assert.Equal(t, []string{"region", "day", "run", "path"}, dag.DeferredParams)
	require.Len(t, dag.ParamDefs, 4)
	assert.Equal(t, "${dates.target_day}", dag.ParamDefs[1].Eval)

	dag, err = LoadYAML(context.Background(), yaml, WithParams(`day=2026-11-01`))
	require.NoError(t, err)
	assert.Equal(t, []string{"day=2026-11-01"}, dag.Params)
	assert.Equal(t, []string{"region", "run", "path"}, dag.DeferredParams)

	dates := []ir.DateValue{{Name: "target_day", Value: "2026-11-09"}}
	runContext := cmnvalue.NewBuiltinContext(map[string]string{"context.run.id": "run-1"})
	dag, err = LoadYAML(context.Background(), yaml, WithRunValues(dates, runContext))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"region=us-east-1",
		"day=2026-11-09",
		"run=run-1",
		"path=/data/us-east-1",
	}, dag.Params)
	assert.Empty(t, dag.DeferredParams)
}

// A param that waits for the run is neither required nor defaulted while
// the DAG loads without the run's values: its eval decides it at the start.
func TestInlineParamDefs_WaitingEvalSkipsRequiredAndDefault(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-run-values-required
dates:
  target_day: -1d
params:
  - name: region
    type: string
  - name: day
    type: string
    required: true
    default: "1970-01-01"
    eval: "${dates.target_day}"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(`region=eu`))
	require.NoError(t, err)
	assert.Equal(t, []string{"region=eu"}, dag.Params)
	assert.Equal(t, []string{"day"}, dag.DeferredParams)

	dag, err = LoadYAML(context.Background(), yaml)
	require.NoError(t, err)
	assert.Empty(t, dag.Params)
	assert.Equal(t, []string{"day"}, dag.DeferredParams)

	dates := []ir.DateValue{{Name: "target_day", Value: "2026-11-09"}}
	dag, err = LoadYAML(context.Background(), yaml, WithParams(`region=eu`), WithRunValues(dates, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{"region=eu", "day=2026-11-09"}, dag.Params)
}

// The run's values belong to the DAG the run starts: a local DAG in the
// same file keeps its own waiting params for when it starts.
func TestInlineParamDefs_RunValuesStayWithTheFirstDocument(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: parent
dates:
  target_day: -1d
params:
  - name: day
    eval: "${dates.target_day}"
steps:
  - action: dag.run
    with:
      dag: child

---

name: child
dates:
  child_day: -2d
params:
  - name: day
    eval: "${dates.child_day}"
steps:
  - run: echo ${params.day}
`)

	dates := []ir.DateValue{{Name: "target_day", Value: "2026-11-09"}}
	dag, err := LoadYAML(context.Background(), yaml, WithRunValues(dates, cmnvalue.BuiltinContext{}))
	require.NoError(t, err)
	assert.Equal(t, []string{"day=2026-11-09"}, dag.Params)

	child, ok := dag.LocalDAGs["child"]
	require.True(t, ok)
	assert.Empty(t, child.Params)
	assert.Equal(t, []string{"day"}, child.DeferredParams)
}

// A map-form worker selector resolves as the DAG loads and routes the run,
// so the load evaluates the params when the selector reads a value, unless
// it leaves the selector unresolved.
func TestInlineParamDefs_WorkerSelectorKeepsEvalsAtLoad(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-worker-selector
worker_selector:
  region: ${params.region}
params:
  - name: region
    eval: "us-east-1"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(""))
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
	assert.Empty(t, dag.DeferredParams)
	assert.Equal(t, map[string]string{"region": "us-east-1"}, dag.WorkerSelector)

	// DeferAllParamEvals keeps the eval waiting and the selector as written.
	dag, err = LoadYAML(context.Background(), yaml, WithParams(""), DeferAllParamEvals())
	require.NoError(t, err)
	assert.Equal(t, []string{"region"}, dag.DeferredParams)
	assert.Equal(t, map[string]string{"region": "${params.region}"}, dag.WorkerSelector)
}

// A load says when it left the queue or the worker selector as written, also one
// that the DAG inherits, so no run is recorded with a reference in them.
func TestLoadMarksUnplacedDAG(t *testing.T) {
	t.Parallel()

	const steps = "steps:\n  - run: echo\n"
	for name, tt := range map[string]struct {
		yaml, base string
		opts       []LoadOption
		unplaced   bool
	}{
		"Resolved":         {yaml: "queue: q-${consts.x}\nworker_selector: {x: \"${consts.x}\"}\nconsts: [x: a]\n"},
		"DeferredQueue":    {yaml: "queue: q-${consts.x}\nconsts: [x: a]\n", opts: []LoadOption{DeferQueue()}, unplaced: true},
		"DeferredSelector": {yaml: "worker_selector: {x: \"${consts.x}\"}\nconsts: [x: a]\n", opts: []LoadOption{DeferAllParamEvals()}, unplaced: true},
		"NoEvalQueue":      {yaml: "queue: q-$x\nparams: [x: a]\n", opts: []LoadOption{WithoutEval()}, unplaced: true},
		"NoEvalSelector":   {yaml: "worker_selector: {\"${params.x}\": a}\nparams: [x: a]\n", opts: []LoadOption{WithoutEval()}, unplaced: true},
		"Literal":          {yaml: "queue: q\nworker_selector: {x: a}\n", opts: []LoadOption{WithoutEval(), DeferAllParamEvals()}},
		"QueueOverride":    {yaml: "queue: q-${consts.x}\nconsts: [x: a]\n", opts: []LoadOption{DeferQueue(), WithQueue("own")}},
		"InheritedDefers":  {yaml: "", base: "queue: q-${consts.x}\nconsts: [x: a]\n", opts: []LoadOption{DeferQueue()}, unplaced: true},
		"InheritedResolve": {yaml: "", base: "queue: q-${consts.x}\nconsts: [x: a]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag, err := LoadYAML(context.Background(), []byte(tt.yaml+steps), append(tt.opts, WithBaseConfigContent([]byte(tt.base)))...)
			require.NoError(t, err)
			assert.Equal(t, tt.unplaced, dag.Unplaced)
		})
	}
}

// A constant reads no param, so the load of a queue and a worker selector that
// read only constants leaves every eval to the run.
func TestInlineParamDefs_ConstPlacementLeavesEvals(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: const-placement
queue: "bench-${consts.region}"
worker_selector:
  region: ${consts.region}
consts:
  - region: us-east-1
params:
  - name: token
    eval: "secret"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(""))
	require.NoError(t, err)
	assert.Equal(t, []string{"token"}, dag.DeferredParams)
	assert.Equal(t, "bench-us-east-1", dag.Queue)
	assert.Equal(t, map[string]string{"region": "us-east-1"}, dag.WorkerSelector)
}

// An eval that reads the run's dates or context waits also when the queue
// reads a value, and so does every eval after it.
func TestInlineParamDefs_QueueLeavesEvalsOfRunValues(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-queue-run-values
queue: "bench-${params.region}"
dates:
  target_day: -1d
params:
  - name: region
    eval: "us-east-1"
  - name: day
    eval: "${dates.target_day}"
  - name: path
    eval: "/data/$region"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(""))
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
	assert.Equal(t, []string{"day", "path"}, dag.DeferredParams)
	assert.Equal(t, "bench-us-east-1", dag.Queue)
}

// The load of a file evaluates none of the params of its other DAGs. A queue
// and a worker selector that need one stay as written, for the call that runs
// the DAG to resolve; others resolve as the file loads.
func TestInlineParamDefs_LocalDAGPlacementWaitsForTheCall(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: parent
steps:
  - action: dag.run
    with:
      dag: child

---

name: child
queue: "bench-${params.region}"
worker_selector:
  region: ${params.region}
params:
  - name: region
    eval: "us-east-1"
steps:
  - run: echo ${params.region}

---

name: via-env
queue: "${env.Q}"
worker_selector:
  region: $Q
env:
  - Q: bench-${params.region}
params:
  - name: region
    eval: "us-east-1"
steps:
  - run: echo ${params.region}

---

name: settled
queue: "${env.Q}"
worker_selector:
  zone: "${consts.z}"
consts:
  - z: east
env:
  - Q: q9
params:
  - name: region
    eval: "us-east-1"
steps:
  - run: echo ${params.region}
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(""))
	require.NoError(t, err)
	child, ok := dag.LocalDAGs["child"]
	require.True(t, ok)
	assert.Equal(t, []string{"region"}, child.DeferredParams)
	assert.Equal(t, "bench-${params.region}", child.Queue)
	assert.Equal(t, map[string]string{"region": "${params.region}"}, child.WorkerSelector)
	viaEnv, ok := dag.LocalDAGs["via-env"]
	require.True(t, ok)
	assert.Equal(t, "${env.Q}", viaEnv.Queue)
	assert.Equal(t, map[string]string{"region": "$Q"}, viaEnv.WorkerSelector)
	settled, ok := dag.LocalDAGs["settled"]
	require.True(t, ok)
	assert.Equal(t, []string{"region"}, settled.DeferredParams)
	assert.Equal(t, "q9", settled.Queue)
	assert.Equal(t, map[string]string{"zone": "east"}, settled.WorkerSelector)
}

func TestInlineParamDefs_QueueKeepsEvalsAtLoad(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
name: eval-queue
queue: "bench-${params.region}"
params:
  - name: region
    eval: "us-east-1"
`)

	dag, err := LoadYAML(context.Background(), yaml, WithParams(""))
	require.NoError(t, err)
	assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
	assert.Empty(t, dag.DeferredParams)
	assert.Equal(t, "bench-us-east-1", dag.Queue)

	dag, err = LoadYAML(context.Background(), yaml, WithParams(""), DeferAllParamEvals())
	require.NoError(t, err)
	assert.Equal(t, []string{"region"}, dag.DeferredParams)
	assert.Equal(t, "bench-${params.region}", dag.Queue)
}

// A load evaluates the base config's params when the queue the DAG resolves,
// its own or else the base's, reads a value. Each eval that would fail shows
// it stayed deferred.
func TestInlineParamDefs_BaseDynamicQueueDeferral(t *testing.T) {
	t.Parallel()

	writeBase := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "base.yaml")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}

	t.Run("StaticChildQueueSkipsBaseDynamicQueueEval", func(t *testing.T) {
		t.Parallel()

		basePath := writeBase(t, `
queue: "bench-${params.region}"
params:
  - name: region
    eval: "`+"`command_that_does_not_exist_12345`"+`"
`)
		child := []byte(`
name: child-static
queue: static-q
steps:
  - run: "true"
`)
		dag, err := LoadYAML(context.Background(), child, WithBaseConfig(basePath), WithParams(""))
		require.NoError(t, err)
		assert.Equal(t, "static-q", dag.Queue)
		assert.Contains(t, dag.DeferredParams, "region")
	})

	t.Run("InheritedBaseDynamicQueueEvaluatesBaseParams", func(t *testing.T) {
		t.Parallel()

		basePath := writeBase(t, `
queue: "bench-${params.region}"
params:
  - name: region
    eval: "us-east-1"
`)
		child := []byte(`
name: child-inherited
steps:
  - run: "true"
`)
		dag, err := LoadYAML(context.Background(), child, WithBaseConfig(basePath), WithParams(""))
		require.NoError(t, err)
		assert.Equal(t, "bench-us-east-1", dag.Queue)
		assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
		assert.Empty(t, dag.DeferredParams)
	})

	t.Run("ChildDynamicQueueEvaluatesBaseParams", func(t *testing.T) {
		t.Parallel()

		basePath := writeBase(t, `
queue: base-static
params:
  - name: region
    eval: "us-east-1"
`)
		child := []byte(`
name: child-dynamic
queue: "bench-${params.region}"
steps:
  - run: "true"
`)
		dag, err := LoadYAML(context.Background(), child, WithBaseConfig(basePath), WithParams(""))
		require.NoError(t, err)
		assert.Equal(t, "bench-us-east-1", dag.Queue)
		assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
		assert.Empty(t, dag.DeferredParams)
	})

	t.Run("ChildSelectorEvaluatesBaseParams", func(t *testing.T) {
		t.Parallel()

		basePath := writeBase(t, `
params:
  - name: region
    eval: "us-east-1"
`)
		child := []byte(`
name: child-selector
worker_selector:
  region: ${params.region}
steps:
  - run: "true"
`)
		dag, err := LoadYAML(context.Background(), child, WithBaseConfig(basePath), WithParams(""))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"region": "us-east-1"}, dag.WorkerSelector)
		assert.Equal(t, []string{"region=us-east-1"}, dag.Params)
	})

	t.Run("WithQueueOverrideSkipsBaseDynamicQueueEval", func(t *testing.T) {
		t.Parallel()

		basePath := writeBase(t, `
queue: "bench-${params.region}"
params:
  - name: region
    eval: "`+"`command_that_does_not_exist_12345`"+`"
`)
		child := []byte(`
name: child-override
steps:
  - run: "true"
`)
		dag, err := LoadYAML(context.Background(), child, WithBaseConfig(basePath), WithParams(""), WithQueue("manual"))
		require.NoError(t, err)
		assert.Equal(t, "manual", dag.Queue)
		assert.Contains(t, dag.DeferredParams, "region")
	})
}

func TestInlineParamDefs_EvalDoesNotExecuteExpandedVariableCommands(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}

	dir := t.TempDir()
	backtickMarker := filepath.Join(dir, "dagu-param-backtick")
	subshellMarker := filepath.Join(dir, "dagu-param-subshell")
	backtickPayload := "`touch \"" + backtickMarker + "\"`"
	subshellPayload := "$(touch \"" + subshellMarker + "\")"

	yaml := []byte(`
name: eval-injection-guard
params:
  - name: payload
    default: ""
  - name: braced_payload
    default: ""
  - name: from_unbraced
    eval: "$payload"
  - name: from_braced
    eval: "${braced_payload}"
  - name: from_backtick_cmd
    eval: "` + "`" + `printf '%s' \"$payload\"` + "`" + `"
  - name: from_subshell_cmd
    eval: "$(printf '%s' \"${braced_payload}\")"
  - name: from_param_ref_cmd
    eval: "` + "`" + `printf '%s' \"${params.braced_payload}\"` + "`" + `"
`)

	paramsJSON, err := json.Marshal(map[string]string{
		"payload":        backtickPayload,
		"braced_payload": subshellPayload,
	})
	require.NoError(t, err)

	dag, err := LoadYAML(
		context.Background(),
		yaml,
		WithParams(string(paramsJSON)),
		WithRunValues(nil, cmnvalue.BuiltinContext{}),
	)
	require.NoError(t, err)
	assert.Contains(t, dag.Params, "from_unbraced="+backtickPayload)
	assert.Contains(t, dag.Params, "from_braced="+subshellPayload)
	assert.Contains(t, dag.Params, "from_backtick_cmd="+backtickPayload)
	assert.Contains(t, dag.Params, "from_subshell_cmd="+subshellPayload)
	assert.Contains(t, dag.Params, "from_param_ref_cmd="+subshellPayload)
	assert.NoFileExists(t, backtickMarker)
	assert.NoFileExists(t, subshellMarker)
}

// Params resolved against an external schema that the load did not read
// give an error, not a panic.
func TestResolveExternalSchemaEntriesWithoutSchema(t *testing.T) {
	t.Parallel()

	_, err := resolveExternalSchemaEntries(&dagParamPlan{kind: dagParamKindExternalSchema}, "lane=fast", nil)
	require.ErrorIs(t, err, errParamSchemaUnread)
}

func TestParams_RejectsInvalidUTF8(t *testing.T) {
	t.Parallel()

	yaml := []byte("name: utf8-params\nparams:\n  - P: default\nsteps:\n  - name: s1\n    command: echo $P\n")

	t.Run("WithParams invalid UTF-8", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), yaml, WithoutEval(), WithParams("P=a\xffb"))
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidParamValue)
		assert.Contains(t, err.Error(), "valid UTF-8")
	})

	t.Run("WithParamsList invalid UTF-8", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), yaml, WithoutEval(), WithParams([]string{"P=a\xffb"}))
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidParamValue)
		assert.Contains(t, err.Error(), "valid UTF-8")
	})

	t.Run("valid multibyte UTF-8 succeeds", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), yaml, WithoutEval(), WithParams("P=café-日本語"))
		require.NoError(t, err)
		assert.Equal(t, []string{"P=café-日本語"}, dag.Params)
	})
}
