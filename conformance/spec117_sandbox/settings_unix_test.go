// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// The settings of a host come from a variable, the config file, the UI, or
// the built-in value, the first that sets each. A save sets every value of
// the UI at once and applies without a restart. It changes nothing when it
// sets a value that a variable or the config file sets, and names that
// variable or file, or when a value is one that its setting does not take.
// A save that leaves a setting out returns it to its default.
func TestSandboxHostSettings(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.WriteFile("config.yaml", "sandbox:\n  default_image: python:3.13\n")
	config := dagu.ProjectPath("config.yaml")
	port := harness.FreePort(t)
	server := dagu.StartWithEnv([]string{
		"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu"),
		"DAGU_SANDBOX_MAX_CPUS=4",
	}, "server", "--config", config, "--host=127.0.0.1", "--port="+strconv.Itoa(port))
	t.Cleanup(server.Stop)
	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/sandboxes/settings", port)

	type source struct{ Kind, Name string }
	type number struct {
		Value  *int64
		Source source
	}
	type settings struct {
		MaxMemory, MaxCpus, KeepUnused, DefaultCpus number
		DefaultImage                                struct {
			Value  string
			Source source
		}
	}
	read := func() settings {
		var s settings
		getJSON(t, server, url, &s)
		return s
	}
	builtIn := source{Kind: "default"}
	ui := source{Kind: "ui"}

	before := read()
	require.Equal(t, number{new(int64(4)), source{"env", "DAGU_SANDBOX_MAX_CPUS"}}, before.MaxCpus)
	require.Equal(t, "python:3.13", before.DefaultImage.Value)
	require.Equal(t, source{"file", config}, before.DefaultImage.Source)
	require.Equal(t, number{Source: builtIn}, before.KeepUnused, "Dagu deletes no unused sandbox by default")
	require.Equal(t, number{new(int64(2)), builtIn}, before.DefaultCpus)
	require.Equal(t, builtIn, before.MaxMemory.Source)
	require.Positive(t, *before.MaxMemory.Value)

	code, body := putSettings(t, url, `{"maxCpus": 8, "keepUnused": 1209600}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "DAGU_SANDBOX_MAX_CPUS")
	code, body = putSettings(t, url, `{"defaultImage": "ubuntu:24.04"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, config)
	code, body = putSettings(t, url, `{"defaultCpus": 0, "keepUnused": 1209600}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "sandbox.default_cpus")
	require.Equal(t, before, read())

	code, body = putSettings(t, url, `{"keepUnused": 1209600, "defaultCpus": 1, "maxMemory": 2147483648}`)
	require.Equal(t, http.StatusOK, code, body)
	after := read()
	require.Equal(t, number{new(int64(1209600)), ui}, after.KeepUnused)
	require.Equal(t, number{new(int64(1)), ui}, after.DefaultCpus)
	require.Equal(t, number{new(int64(2 << 30)), ui}, after.MaxMemory)
	require.Equal(t, before.MaxCpus, after.MaxCpus)

	code, body = putSettings(t, url, `{}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, before, read())
}

// putSettings sends body, the settings that the UI sets, to url, and
// returns the status and the body of the answer.
func putSettings(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}
