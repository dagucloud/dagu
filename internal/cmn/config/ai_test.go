// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Without the block, or with an empty one, the defaults of Spec 093 apply,
// and no environment variable sets a key of the block.
func TestAIDefaults(t *testing.T) {
	t.Setenv("DAGU_AI_MODELS_TIMEOUT_SEC", "5")
	t.Setenv("DAGU_AI_REQUIRE_CONNECTIONS", "true")
	for _, file := range []string{"debug: false\n", "ai: {}\n"} {
		cfg := loadFromYAML(t, file)
		assert.Equal(t, AIConfig{ModelsRefresh: 24 * time.Hour, ModelsTimeout: 20 * time.Second}, cfg.AI, file)
	}
}

// The file sets each key. Zero hours is a value: catalogs are read only on a
// create, a change, or a Reload.
func TestAIFromFile(t *testing.T) {
	cfg := loadFromYAML(t, "ai:\n  models_refresh_hours: 0\n  models_timeout_sec: 300\n  require_connections: true\n")
	assert.Equal(t, AIConfig{ModelsTimeout: 300 * time.Second, RequireConnections: true}, cfg.AI)
	refresh, timeout := cfg.AI.ModelCatalog()
	assert.Zero(t, refresh)
	assert.Equal(t, 300*time.Second, timeout)
}

// A Config that the loader did not build gives the defaults.
func TestAIModelCatalogOfAnEmptyConfig(t *testing.T) {
	t.Parallel()

	refresh, timeout := AIConfig{}.ModelCatalog()
	assert.Equal(t, 24*time.Hour, refresh)
	assert.Equal(t, 20*time.Second, timeout)
}

// An unknown key is a warning that names it, and the other keys still apply,
// so a newer file does not stop an older binary.
func TestAIUnknownKeyWarns(t *testing.T) {
	cfg := loadFromYAML(t, "ai:\n  relay:\n    port: 1\n  models_timeout_sec: 10\n")
	assert.Contains(t, cfg.Warnings, `config: unknown key "ai.relay" in the block ai is ignored`)
	assert.Equal(t, 10*time.Second, cfg.AI.ModelsTimeout)
}

// A wrong type or a value out of range stops Dagu at start. The error names
// the key, the expected type or range, and the value.
func TestAIErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{"refresh above range", "ai:\n  models_refresh_hours: 721\n", []string{`"ai.models_refresh_hours"`, "an integer from 0 to 720", "got 721"}},
		{"negative refresh", "ai:\n  models_refresh_hours: -1\n", []string{`"ai.models_refresh_hours"`, "got -1"}},
		{"zero timeout", "ai:\n  models_timeout_sec: 0\n", []string{`"ai.models_timeout_sec"`, "an integer from 1 to 300", "got 0"}},
		{"timeout above range", "ai:\n  models_timeout_sec: 301\n", []string{`"ai.models_timeout_sec"`, "got 301"}},
		{"string for integer", "ai:\n  models_timeout_sec: \"30\"\n", []string{`"ai.models_timeout_sec"`, `got "30"`}},
		{"fraction", "ai:\n  models_refresh_hours: 1.5\n", []string{`"ai.models_refresh_hours"`, "1.5"}},
		{"string for boolean", "ai:\n  require_connections: \"yes\"\n", []string{`"ai.require_connections"`, "a boolean", `got "yes"`}},
		{"block is not an object", "ai: true\n", []string{`"ai"`, "expected an object", "got true"}},
		{"block is null", "ai: null\n", []string{`"ai"`, "expected an object", "got null"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadWithErrorFromYAML(t, tc.yaml)
			require.Error(t, err)
			for _, part := range tc.want {
				assert.Contains(t, err.Error(), part)
			}
		})
	}
}
