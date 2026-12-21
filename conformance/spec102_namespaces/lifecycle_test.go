// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNamespaceLifecycle proves Spec 102 "Lifecycle": an admin creates a
// namespace over the API, lists it, and deletes it once the server that
// serves it has released it; the default namespace cannot be deleted; and
// dagu namespace delete removes a namespace the same way. With namespaces
// off, /namespaces does not exist.
func TestNamespaceLifecycle(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	// A release with projects kept weather's DAG directory at projects/weather,
	// where the DAGs of namespaces stay until the folder is renamed.
	in.write(t, "projects/weather/forecast.yaml", "steps:\n  - run: echo forecast\n")
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}

	in.serve(t, false, auth, func(base string) {
		code, body := authorized(t, http.MethodGet, base+"/namespaces", login(t, base), "")
		require.Equal(t, http.StatusNotFound, code, body)
	})

	in.serve(t, true, auth, func(base string) {
		session := login(t, base)
		code, body := authorized(t, http.MethodPost, base+"/namespaces", session, `{"name":"ops","displayName":"Operations"}`)
		require.Equal(t, http.StatusCreated, code, body)
		require.DirExists(t, filepath.Join(in.home, "projects", "ops"))

		code, body = authorized(t, http.MethodGet, base+"/namespaces", session, "")
		require.Equal(t, http.StatusOK, code, body)
		var list struct {
			Namespaces []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"namespaces"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &list))
		names := make([]string, 0, len(list.Namespaces))
		for _, p := range list.Namespaces {
			names = append(names, p.Name)
			assert.Equal(t, "active", p.State, p.Name)
		}
		assert.Equal(t, []string{"default", "ops", "weather"}, names)

		code, body = authorized(t, http.MethodDelete, base+"/namespaces/default", session, "")
		require.Equal(t, http.StatusConflict, code, body)
		// A path of releases with projects addresses the same namespace.
		code, body = authorized(t, http.MethodDelete, base+"/projects/OPS", session, "")
		require.Equal(t, http.StatusNoContent, code, body)
		assert.NoDirExists(t, filepath.Join(in.home, "projects", "ops"))
		assert.NoDirExists(t, filepath.Join(in.home, "data", "namespaces", "ops"))
	})

	// The binary runs with no terminal, where delete asks nothing and
	// needs --yes.
	result := in.run(true, nil, "namespace", "delete", "weather")
	require.NotEqual(t, 0, result.ExitCode())
	requireOutput(t, result, "pass --yes to delete it")
	assert.DirExists(t, filepath.Join(in.home, "projects", "weather"))
	result = in.run(true, nil, "namespace", "delete", "--yes", "weather")
	require.Equal(t, 0, result.ExitCode(), result.Stdout()+result.Stderr())
	requireOutput(t, result, "Deleted namespace weather.")
	assert.NoDirExists(t, filepath.Join(in.home, "projects", "weather"))
	requireOutput(t, in.run(true, nil, "namespace", "delete", "default"), "the default namespace cannot be deleted")
}
