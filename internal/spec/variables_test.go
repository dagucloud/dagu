// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/spec/types"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRootEnvScope(t *testing.T) {
	t.Parallel()

	scope := cmnvalue.NewEnvScope(nil, false).
		WithEntry("Path", "/process/bin", cmnvalue.EnvSourceOS).
		WithEntry("DAGU_OUTPUT_FILE", "authored", cmnvalue.EnvSourceDotEnv).
		WithEntry("DAGU_OUTPUT_FILE", "inherited", cmnvalue.EnvSourceOS).
		WithEntry("DAG_RUN_ID", "outer-run", cmnvalue.EnvSourceOS).
		WithEntry("path", "data.csv", cmnvalue.EnvSourceParam)
	ctx := buildContext{ctx: t.Context(), envScope: &envScopeState{scope: scope}}

	got, err := loadVariables(ctx, map[string]any{
		"TOOLS":  "${env.Path}",
		"DATA":   "${env.path}",
		"OUTPUT": "${env.DAGU_OUTPUT_FILE}",
		"RUN":    "${env.DAG_RUN_ID}",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"TOOLS":  "/process/bin",
		"DATA":   "data.csv",
		"OUTPUT": "authored",
		"RUN":    "${env.DAG_RUN_ID}",
	}, got)
}

func TestParseKeyValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    map[string]any
		expected []pair
	}{
		{
			name:     "EmptyMap",
			input:    map[string]any{},
			expected: nil,
		},
		{
			name:     "SingleStringValue",
			input:    map[string]any{"FOO": "bar"},
			expected: []pair{{key: "FOO", val: "bar"}},
		},
		{
			name:     "IntegerValue",
			input:    map[string]any{"COUNT": 42},
			expected: []pair{{key: "COUNT", val: "42"}},
		},
		{
			name:     "BooleanValue",
			input:    map[string]any{"DEBUG": true},
			expected: []pair{{key: "DEBUG", val: "true"}},
		},
		{
			name:     "FloatValue",
			input:    map[string]any{"RATIO": 3.14},
			expected: []pair{{key: "RATIO", val: "3.14"}},
		},
		{
			name:     "FloatValueInDecimalForm",
			input:    map[string]any{"RATE": 0.00001},
			expected: []pair{{key: "RATE", val: "0.00001"}},
		},
		{
			name:  "MultipleValues",
			input: map[string]any{"A": "1", "B": "2"},
			expected: []pair{
				{key: "A", val: "1"},
				{key: "B", val: "2"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var pairs []pair
			err := parseKeyValue(tt.input, &pairs)
			require.NoError(t, err)

			if tt.expected == nil {
				assert.Empty(t, pairs)
				return
			}

			// Since map iteration order is not guaranteed, check by content
			assert.Len(t, pairs, len(tt.expected))
			for _, exp := range tt.expected {
				found := false
				for _, p := range pairs {
					if p.key == exp.key && p.val == exp.val {
						found = true
						break
					}
				}
				assert.True(t, found, "expected pair %v not found", exp)
			}
		})
	}
}

func TestLoadVariables(t *testing.T) {
	t.Parallel()

	t.Run("MapInput", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name     string
			input    map[string]any
			expected map[string]string
		}{
			{
				name:     "SingleVariable",
				input:    map[string]any{"FOO": "bar"},
				expected: map[string]string{"FOO": "bar"},
			},
			{
				name:     "MultipleVariables",
				input:    map[string]any{"A": "1", "B": "2"},
				expected: map[string]string{"A": "1", "B": "2"},
			},
			{
				name:     "IntegerValue",
				input:    map[string]any{"PORT": 8080},
				expected: map[string]string{"PORT": "8080"},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				ctx := buildContext{
					ctx:  context.Background(),
					opts: buildOpts{Flags: buildFlagNoEval},
				}
				result, err := loadVariables(ctx, tt.input)
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			})
		}
	})

	t.Run("ArrayInput", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name     string
			input    []any
			expected map[string]string
		}{
			{
				name: "ArrayOfMaps",
				input: []any{
					map[string]any{"FOO": "bar"},
					map[string]any{"BAZ": "qux"},
				},
				expected: map[string]string{"FOO": "bar", "BAZ": "qux"},
			},
			{
				name: "ArrayOfStrings",
				input: []any{
					"FOO=bar",
					"BAZ=qux",
				},
				expected: map[string]string{"FOO": "bar", "BAZ": "qux"},
			},
			{
				name: "MixedArrayOfMapsAndStrings",
				input: []any{
					map[string]any{"FOO": "bar"},
					"BAZ=qux",
				},
				expected: map[string]string{"FOO": "bar", "BAZ": "qux"},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				ctx := buildContext{
					ctx:  context.Background(),
					opts: buildOpts{Flags: buildFlagNoEval},
				}
				result, err := loadVariables(ctx, tt.input)
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			})
		}
	})

	t.Run("ErrorCases", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name        string
			input       any
			errContains string
		}{
			{
				name:        "InvalidStringFormat",
				input:       []any{"INVALID_NO_EQUALS"},
				errContains: "env config should be map of strings or array of key=value",
			},
			{
				name:        "InvalidTypeInArray",
				input:       []any{123},
				errContains: "env config should be map of strings or array of key=value",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				ctx := buildContext{
					ctx:  context.Background(),
					opts: buildOpts{Flags: buildFlagNoEval},
				}
				_, err := loadVariables(ctx, tt.input)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
			})
		}
	})

	t.Run("WithEvaluation", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		input := map[string]any{"GREETING": "hello"}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "hello", result["GREETING"])
	})

	t.Run("PreservesBacktickSubstitution", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		input := map[string]any{"CMD": "`echo hello`"}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "`echo hello`", result["CMD"])
	})

	t.Run("NoEvalFlag", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		// With NoEval, command-like text is preserved.
		input := map[string]any{"CMD": "$(echo hello)"}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "$(echo hello)", result["CMD"])
	})

	t.Run("VariableReference", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		// Test that later variables can reference earlier ones
		input := []any{
			map[string]any{"BASE": "/opt"},
			map[string]any{"PATH_VAR": "${BASE}/bin"},
		}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "/opt", result["BASE"])
		assert.Equal(t, "/opt/bin", result["PATH_VAR"])
	})

	t.Run("EmptyValue", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		input := map[string]any{"EMPTY": ""}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "", result["EMPTY"])
	})

	t.Run("ValueWithEqualsSign", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		input := []any{"KEY=value=with=equals"}
		result, err := loadVariables(ctx, input)
		require.NoError(t, err)
		assert.Equal(t, "value=with=equals", result["KEY"])
	})
}

// Helper to create EnvValue from YAML string
func envValueFromYAML(t *testing.T, yamlStr string) types.EnvValue {
	t.Helper()
	var env types.EnvValue
	err := yaml.Unmarshal([]byte(yamlStr), &env)
	require.NoError(t, err)
	return env
}

func TestLoadVariablesFromEnvValue(t *testing.T) {
	t.Parallel()

	t.Run("EmptyEnvValue", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		var env types.EnvValue
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Nil(t, result)
	})

	t.Run("MapFormat", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		env := envValueFromYAML(t, `
FOO: bar
BAZ: qux
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "bar", result["FOO"])
		assert.Equal(t, "qux", result["BAZ"])
	})

	t.Run("ArrayFormat", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		env := envValueFromYAML(t, `
- FOO: bar
- BAZ: qux
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "bar", result["FOO"])
		assert.Equal(t, "qux", result["BAZ"])
	})

	t.Run("WithEvaluation", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		env := envValueFromYAML(t, `
GREETING: hello
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "hello", result["GREETING"])
	})

	t.Run("PreservesBacktickSubstitution", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		env := envValueFromYAML(t, `
CMD: "`+"`echo hello`"+`"
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "`echo hello`", result["CMD"])
	})

	t.Run("NoEvalFlag", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		env := envValueFromYAML(t, `
CMD: "$(echo hello)"
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "$(echo hello)", result["CMD"])
	})

	t.Run("VariableReference", func(t *testing.T) {
		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{},
		}

		env := envValueFromYAML(t, `
- BASE: /opt
- PATH_VAR: "${BASE}/bin"
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "/opt", result["BASE"])
		assert.Equal(t, "/opt/bin", result["PATH_VAR"])
	})

	t.Run("ParamReference", func(t *testing.T) {
		ctx := buildContext{
			ctx: context.Background(),
			envScope: &envScopeState{
				scope:             cmnvalue.NewEnvScope(nil, false),
				params:            cmnvalue.Values{"environment": "prod"},
				paramDeclarations: cmnvalue.Values{"environment": ""},
			},
		}

		env := envValueFromYAML(t, `
ENVIRONMENT: ${params.environment}
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "prod", result["ENVIRONMENT"])
	})

	t.Run("IntegerValue", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		env := envValueFromYAML(t, `
PORT: 8080
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "8080", result["PORT"])
	})

	t.Run("BooleanValue", func(t *testing.T) {
		t.Parallel()

		ctx := buildContext{
			ctx:  context.Background(),
			opts: buildOpts{Flags: buildFlagNoEval},
		}

		env := envValueFromYAML(t, `
DEBUG: true
`)
		result, err := loadVariablesFromEnvValue(ctx, env)
		require.NoError(t, err)
		assert.Equal(t, "true", result["DEBUG"])
	})
}
