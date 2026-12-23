// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package data

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConvertCSVToJSON(t *testing.T) {
	t.Parallel()

	out := runDataConvert(t, map[string]any{
		"from": "csv",
		"to":   "json",
		"data": "name,age\nAlice,30\nBob,25\n",
	})

	assert.JSONEq(t, `[
		{"name":"Alice","age":"30"},
		{"name":"Bob","age":"25"}
	]`, out.String())
}

func TestConvertYAMLToCSV(t *testing.T) {
	t.Parallel()

	out := runDataConvert(t, map[string]any{
		"from":    "yaml",
		"to":      "csv",
		"columns": []any{"name", "age"},
		"data": `
- name: Alice
  age: 30
- name: Bob
  age: 25
`,
	})

	assert.Equal(t, "name,age\nAlice,30\nBob,25\n", out.String())
}

// Unquoted YAML dates are timestamps to the parser, but the output must hold
// the text of the input.
func TestYAMLTimestampsKeepTheirText(t *testing.T) {
	t.Parallel()

	const input = `
- day: 2024-01-15
  at: 2024-01-15 10:30:00
  2024-02-01: x
`
	for _, tt := range []struct {
		name   string
		config map[string]any
		want   string
	}{
		{"JSON", map[string]any{"to": "json"}, `[
  {
    "2024-02-01": "x",
    "at": "2024-01-15 10:30:00",
    "day": "2024-01-15"
  }
]
`},
		{"CSV", map[string]any{"to": "csv"}, "2024-02-01,at,day\nx,2024-01-15 10:30:00,2024-01-15\n"},
		{"Text", map[string]any{"to": "text"}, `[{"2024-02-01":"x","at":"2024-01-15 10:30:00","day":"2024-01-15"}]`},
		// YAML output keeps the values as timestamps.
		{"YAML", map[string]any{"to": "yaml"},
			"- \"2024-02-01\": x\n  at: 2024-01-15T10:30:00Z\n  day: 2024-01-15T00:00:00Z\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.config["from"] = "yaml"
			tt.config["data"] = input
			assert.Equal(t, tt.want, runDataConvert(t, tt.config).String())
		})
	}

	t.Run("PickRaw", func(t *testing.T) {
		t.Parallel()

		out := runDataPick(t, map[string]any{
			"from": "yaml", "select": ".[0].day", "raw": true, "data": input,
		})
		assert.Equal(t, "2024-01-15\n", out.String())
	})

	// An alias shares the node of its anchor, yet as a key it is text and as
	// a value in YAML output it stays a timestamp.
	t.Run("YAMLAliases", func(t *testing.T) {
		t.Parallel()

		out := runDataConvert(t, map[string]any{"from": "yaml", "to": "yaml", "data": `
? &key 2024-01-15
: x
value: *key
day: &day 2024-02-01
*day : z
`})
		assert.Equal(t, "\"2024-01-15\": x\n\"2024-02-01\": z\nday: 2024-02-01T00:00:00Z\nvalue: 2024-01-15T00:00:00Z\n", out.String())
	})

	t.Run("RejectsInvalidTimestamp", func(t *testing.T) {
		t.Parallel()

		exec, err := newExecutor(context.Background(), dataStep(opConvert, map[string]any{
			"from": "yaml", "to": "json", "data": "a: !!timestamp soon\n",
		}))
		require.NoError(t, err)
		exec.SetStdout(&bytes.Buffer{})
		require.ErrorContains(t, exec.Run(context.Background()), "as a !!timestamp")
	})
}

// Integers that do not fit in 64 bits, such as 21-digit account ids, keep
// every digit, like those read from JSON.
func TestYAMLKeepsIntegersAbove64Bits(t *testing.T) {
	t.Parallel()

	const input = `
- id: 108204268033311374519
  neg: -108_204_268_033_311_374_519
  108204268033311374519: x
  max: 18446744073709551615
  f: !!float 108204268033311374519
  s: "108204268033311374519"
`
	for to, want := range map[string]string{
		"json": `[
  {
    "108204268033311374519": "x",
    "f": 108204268033311380000,
    "id": 108204268033311374519,
    "max": 18446744073709551615,
    "neg": -108204268033311374519,
    "s": "108204268033311374519"
  }
]
`,
		"yaml": `- "108204268033311374519": x
  f: 1.0820426803331138e+20
  id: 108204268033311374519
  max: 18446744073709551615
  neg: -108204268033311374519
  s: "108204268033311374519"
`,
		"csv": "108204268033311374519,f,id,max,neg,s\n" +
			"x,108204268033311380000,108204268033311374519,18446744073709551615,-108204268033311374519,108204268033311374519\n",
	} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			out := runDataConvert(t, map[string]any{"from": "yaml", "to": to, "data": input})
			assert.Equal(t, want, out.String())
		})
	}

	t.Run("PickRaw", func(t *testing.T) {
		t.Parallel()

		out := runDataPick(t, map[string]any{
			"from": "yaml", "select": ".[0].id", "raw": true, "data": input,
		})
		assert.Equal(t, "108204268033311374519\n", out.String())
	})

	t.Run("TextStaysText", func(t *testing.T) {
		t.Parallel()

		out := runDataConvert(t, map[string]any{"from": "yaml", "to": "text", "data": `
id: 108204268033311374519
"\0dagu:int:1": "\0dagu:int:123"
`})
		assert.Equal(t, `{"\u0000dagu:int:1":"\u0000dagu:int:123","id":108204268033311374519}`, out.String())
	})

	// An alias shares the node of its anchor, as a key or as a value.
	t.Run("Aliases", func(t *testing.T) {
		t.Parallel()

		out := runDataConvert(t, map[string]any{"from": "yaml", "to": "json", "data": `
base: &base {id: &id 108204268033311374519}
copy: {<<: *base}
*id : x
? &key 208204268033311374519
: y
value: *key
`})
		assert.Equal(t, `{
  "108204268033311374519": "x",
  "208204268033311374519": "y",
  "base": {
    "id": 108204268033311374519
  },
  "copy": {
    "id": 108204268033311374519
  },
  "value": 208204268033311374519
}
`, out.String())
	})
}

func TestConvertJSONToCSVWithoutHeader(t *testing.T) {
	t.Parallel()

	out := runDataConvert(t, map[string]any{
		"from":    "json",
		"to":      "csv",
		"headers": false,
		"columns": []any{"name", "age"},
		"data":    `[{"name":"Alice","age":30}]`,
	})

	assert.Equal(t, "Alice,30\n", out.String())
}

func TestPickYAMLScalarRaw(t *testing.T) {
	t.Parallel()

	out := runDataPick(t, map[string]any{
		"from":   "yaml",
		"select": ".spec.containers[0].image",
		"raw":    true,
		"data": `
spec:
  containers:
    - image: nginx:1.27
`,
	})

	assert.Equal(t, "nginx:1.27\n", out.String())
}

func TestPickJSONLargeNumberRaw(t *testing.T) {
	t.Parallel()

	out := runDataPick(t, map[string]any{
		"from":   "json",
		"select": ".id",
		"raw":    true,
		"data":   `{"id":12345678}`,
	})

	assert.Equal(t, "12345678\n", out.String())
}

func TestConvertJSONLargeNumberToCSV(t *testing.T) {
	t.Parallel()

	out := runDataConvert(t, map[string]any{
		"from": "json",
		"to":   "csv",
		"data": `[{"id":12345678,"ratio":0.5}]`,
	})

	assert.Equal(t, "id,ratio\n12345678,0.5\n", out.String())
}

func TestJSONKeepsLargeIntegers(t *testing.T) {
	t.Parallel()

	const input = `[{"big":123456789012345678901234567890,"id":1234567890123456789,"n":1.5}]`

	picked := runDataPick(t, map[string]any{
		"from": "json", "select": ".[0].id", "raw": true, "data": input,
	})
	assert.Equal(t, "1234567890123456789\n", picked.String())

	computed := runDataPick(t, map[string]any{
		"from": "json", "to": "yaml", "select": ".[0].big + 1", "data": input,
	})
	assert.Equal(t, "123456789012345678901234567891\n", computed.String())

	for to, want := range map[string]string{
		"json": "[\n  {\n    \"big\": 123456789012345678901234567890,\n    \"id\": 1234567890123456789,\n    \"n\": 1.5\n  }\n]\n",
		"yaml": "- big: 123456789012345678901234567890\n  id: 1234567890123456789\n  \"n\": 1.5\n",
		"csv":  "big,id,n\n123456789012345678901234567890,1234567890123456789,1.5\n",
		"text": `[{"big":123456789012345678901234567890,"id":1234567890123456789,"n":1.5}]`,
	} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			out := runDataConvert(t, map[string]any{"from": "json", "to": to, "data": input})
			assert.Equal(t, want, out.String())
		})
	}
}

func TestConvertTSVKeepsEmptyCells(t *testing.T) {
	t.Parallel()

	out := runDataConvert(t, map[string]any{
		"from": "tsv",
		"to":   "json",
		"data": "id\temail\tcity\n1\t\tOslo\n\tbob@example.com\tBern\n",
	})

	assert.JSONEq(t, `[
		{"id":"1","email":"","city":"Oslo"},
		{"id":"","email":"bob@example.com","city":"Bern"}
	]`, out.String())
}

func TestPickCSVRowAsJSON(t *testing.T) {
	t.Parallel()

	out := runDataPick(t, map[string]any{
		"from":   "csv",
		"select": ".[1]",
		"data":   "name,age\nAlice,30\nBob,25\n",
	})

	assert.JSONEq(t, `{"name":"Bob","age":"25"}`, out.String())
}

// Output keeps &, < and > as they are, in JSON, in a raw object, in a CSV
// cell that holds a nested value and in text, instead of writing them as
// \u0026, \u003c and \u003e.
func TestDataOutputKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	t.Run("ConvertToJSON", func(t *testing.T) {
		t.Parallel()
		out := runDataConvert(t, map[string]any{
			"from": "csv",
			"to":   "json",
			"data": "note\na&b <x>\n",
		})
		assert.Contains(t, out.String(), `"note": "a&b <x>"`)
	})

	t.Run("PickRawObject", func(t *testing.T) {
		t.Parallel()
		out := runDataPick(t, map[string]any{
			"from":   "json",
			"select": ".o",
			"raw":    true,
			"data":   `{"o":{"k":"a&b <x>"}}`,
		})
		assert.Equal(t, "{\"k\":\"a&b <x>\"}\n", out.String())
	})

	t.Run("ConvertNestedValueToCSV", func(t *testing.T) {
		t.Parallel()
		out := runDataConvert(t, map[string]any{
			"from": "json",
			"to":   "csv",
			"data": `[{"o":{"k":"a&b <x>"}}]`,
		})
		assert.Contains(t, out.String(), `a&b <x>`)
	})

	t.Run("ConvertObjectToText", func(t *testing.T) {
		t.Parallel()
		out := runDataConvert(t, map[string]any{
			"from": "json",
			"to":   "text",
			"data": `{"k":"a&b <x>"}`,
		})
		assert.Equal(t, `{"k":"a&b <x>"}`, out.String())
	})
}

func TestConvertInputFile(t *testing.T) {
	t.Parallel()

	for name, content := range map[string]string{
		"Plain":         "name\nAlice\n",
		"ByteOrderMark": "\ufeff\"name\"\nAlice\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			workDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "users.csv"), []byte(content), 0o600))

			step := dataStep(opConvert, map[string]any{
				"from":  "csv",
				"to":    "json",
				"input": "users.csv",
			})
			ctx := dataContext(workDir, step)

			exec, err := newExecutor(ctx, step)
			require.NoError(t, err)

			out := &bytes.Buffer{}
			exec.SetStdout(out)
			require.NoError(t, exec.Run(ctx))
			assert.JSONEq(t, `[{"name":"Alice"}]`, out.String())
		})
	}
}

// The with object resolves before the executor runs, so the input path is used
// as given and a backslash before $ in it is not read as an escape again.
func TestConvertInputFileUsesResolvedPath(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	input := filepath.Join(workDir, `in\$x.csv`)
	require.NoError(t, os.MkdirAll(filepath.Dir(input), 0o750))
	require.NoError(t, os.WriteFile(input, []byte("name\nAlice\n"), 0o600))

	step := dataStep(opConvert, map[string]any{"from": "csv", "to": "json", "input": input})
	ctx := dataContext(workDir, step)

	exec, err := newExecutor(ctx, step)
	require.NoError(t, err)

	out := &bytes.Buffer{}
	exec.SetStdout(out)
	require.NoError(t, exec.Run(ctx))
	assert.JSONEq(t, `[{"name":"Alice"}]`, out.String())
}

func TestConvertRejectsDataAndInput(t *testing.T) {
	t.Parallel()

	step := dataStep(opConvert, map[string]any{
		"from":  "csv",
		"to":    "json",
		"data":  "name\nAlice\n",
		"input": "users.csv",
	})

	_, err := newExecutor(context.Background(), step)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "data and input are mutually exclusive")
}

func TestConvertConfigSchemaRejectsMissingDataAndInput(t *testing.T) {
	t.Parallel()

	err := registry.ValidateExecutorConfig(executorType, map[string]any{
		"from": "csv",
		"to":   "json",
	})
	require.Error(t, err)
}

func runDataConvert(t *testing.T, cfg map[string]any) *bytes.Buffer {
	t.Helper()

	exec, err := newExecutor(context.Background(), dataStep(opConvert, cfg))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	exec.SetStdout(out)
	require.NoError(t, exec.Run(context.Background()))
	return out
}

func runDataPick(t *testing.T, cfg map[string]any) *bytes.Buffer {
	t.Helper()

	exec, err := newExecutor(context.Background(), dataStep(opPick, cfg))
	require.NoError(t, err)

	out := &bytes.Buffer{}
	exec.SetStdout(out)
	require.NoError(t, exec.Run(context.Background()))
	return out
}

func dataStep(op string, cfg map[string]any) ir.Step {
	return ir.Step{
		Name:     "convert",
		Commands: []ir.CommandEntry{{Command: op}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   executorType,
			Config: cfg,
		},
	}
}

func dataContext(workDir string, step ir.Step) context.Context {
	dag := &ir.DAG{
		Name:               "data-test",
		WorkingDir:         workDir,
		WorkingDirExplicit: true,
	}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
}
