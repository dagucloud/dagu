// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mergedBaseConfig loads a DAG with the base config that two files make
// together.
func mergedBaseConfig(t *testing.T, base, override string) spec.LoadOption {
	t.Helper()
	content, err := spec.MergeBaseConfigFiles(base, override)
	require.NoError(t, err)
	return spec.WithBaseConfigContent(content)
}

// A file that no other one adds to is returned with its comments, and an
// invalid one is named.
func TestMergeBaseConfigFiles(t *testing.T) {
	t.Parallel()
	settings := writeBaseConfig(t, "# keep me\nqueue: batch\n")
	comments := writeBaseConfig(t, "# queue: batch\n")
	env := writeBaseConfig(t, "env:\n  - REGION: eu\n")
	missing := filepath.Join(t.TempDir(), "base.yaml")

	for _, files := range [][2]string{{settings, ""}, {missing, settings}, {comments, settings}, {settings, comments}} {
		content, err := spec.MergeBaseConfigFiles(files[0], files[1])
		require.NoError(t, err)
		assert.Equal(t, "# keep me\nqueue: batch\n", string(content))
	}

	content, err := spec.MergeBaseConfigFiles(missing, comments)
	require.NoError(t, err)
	assert.Nil(t, content)

	for _, text := range []string{"queue: [\n", "env:\n  - DEBUG\n"} {
		invalid := writeBaseConfig(t, text)
		for _, files := range [][2]string{{env, invalid}, {invalid, env}} {
			_, err = spec.MergeBaseConfigFiles(files[0], files[1])
			var invalidErr *spec.InvalidBaseConfigError
			require.ErrorAs(t, err, &invalidErr)
			assert.Equal(t, invalid, invalidErr.Path)
		}
	}
}

// The merged content reads back as the text that the files hold, whatever a
// value looks like.
func TestMergeBaseConfigFilesKeepsText(t *testing.T) {
	t.Parallel()
	values := map[string]string{
		"SCRIPT":   "#!/bin/sh\nset -e\n\n  echo \"a: b\"  \n",
		"PADDED":   "  both sides  ",
		"NUMBER":   "0123",
		"BOOLEAN":  "yes",
		"NULLISH":  "null",
		"EXPONENT": "1e3",
		"DATE":     "2026-01-02",
		"COMMENT":  "a # b",
		"MAPPING":  "a: b",
		"LIST":     "- a",
		"QUOTES":   `it's "quoted"`,
		"WINDOWS":  `C:\Users\dagu\n`,
		"REF":      "${HOME}/x",
		"TILDE":    "~",
		"EMPTY":    "",
		"UNICODE":  "日本語 – ✓",
		"TAB":      "a\tb",
	}
	lower := "consts:\n"
	for name, value := range values {
		quoted, err := json.Marshal(value)
		require.NoError(t, err)
		lower += "  - " + name + ": " + string(quoted) + "\n"
	}
	content, err := spec.MergeBaseConfigFiles(writeBaseConfig(t, lower), writeBaseConfig(t, "queue: batch\n"))
	require.NoError(t, err)

	var got struct {
		Consts []map[string]string `yaml:"consts"`
	}
	require.NoError(t, yaml.Unmarshal(content, &got))
	merged := make(map[string]string)
	for _, entry := range got.Consts {
		maps.Copy(merged, entry)
	}
	assert.Equal(t, values, merged)
}

func TestBaseConfigLoadError(t *testing.T) {
	t.Parallel()
	good := []byte("steps: [{run: echo ok}]\n")
	path := filepath.Join(t.TempDir(), "dag.yaml")

	for _, base := range []string{
		"steps: [\n",
		"name: [1]\n",
		"steps: 123\n",
		"defaults: 123\n",
		"actions: {example: {}}\n",
	} {
		_, err := spec.LoadYAML(t.Context(), good, spec.WithName("example"), spec.WithBaseConfigContent([]byte(base)))
		require.ErrorIs(t, err, spec.ErrBaseConfig, "%q", base)
		_, err = spec.LoadYAMLAt(t.Context(), good, path, spec.WithBaseConfig(createTempYAMLFile(t, base)))
		require.ErrorIs(t, err, spec.ErrBaseConfig, "%q", base)
	}

	// A directory cannot be read as a file.
	_, err := spec.LoadYAMLAt(t.Context(), good, path, spec.WithBaseConfig(t.TempDir()))
	require.ErrorIs(t, err, spec.ErrBaseConfig)

	_, err = spec.LoadYAMLAt(t.Context(), []byte("name: [1]\n"), path, spec.WithBaseConfig(createTempYAMLFile(t, "env: {A: b}\n")))
	require.Error(t, err)
	require.NotErrorIs(t, err, spec.ErrBaseConfig)
}
