// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProjectLifecycle proves Spec 102 "Lifecycle": an admin creates a
// project over the API, lists it, and deletes it once the server that
// serves it has released it; the default project cannot be deleted; and
// dagu project delete removes a project the same way.
func TestProjectLifecycle(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	in.write(t, "projects/weather/forecast.yaml", "steps:\n  - run: echo forecast\n")
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}

	in.serve(t, auth, func(base string) {
		session := login(t, base)
		code, body := authorized(t, http.MethodPost, base+"/projects", session, `{"name":"ops","displayName":"Operations"}`)
		require.Equal(t, http.StatusCreated, code, body)
		require.DirExists(t, filepath.Join(in.home, "projects", "ops"))

		code, body = authorized(t, http.MethodGet, base+"/projects", session, "")
		require.Equal(t, http.StatusOK, code, body)
		var list struct {
			Projects []struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"projects"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &list))
		names := make([]string, 0, len(list.Projects))
		for _, p := range list.Projects {
			names = append(names, p.Name)
			assert.Equal(t, "active", p.State, p.Name)
		}
		assert.Equal(t, []string{"default", "ops", "weather"}, names)

		code, body = authorized(t, http.MethodDelete, base+"/projects/default", session, "")
		require.Equal(t, http.StatusConflict, code, body)
		code, body = authorized(t, http.MethodDelete, base+"/projects/OPS", session, "")
		require.Equal(t, http.StatusNoContent, code, body)
		assert.NoDirExists(t, filepath.Join(in.home, "projects", "ops"))
		assert.NoDirExists(t, filepath.Join(in.home, "data", "projects", "ops"))
	})

	// The binary runs with no terminal, where delete asks nothing and
	// needs --yes.
	result := in.run(nil, "project", "delete", "weather")
	require.NotEqual(t, 0, result.ExitCode())
	requireOutput(t, result, "pass --yes to delete it")
	assert.DirExists(t, filepath.Join(in.home, "projects", "weather"))
	result = in.run(nil, "project", "delete", "--yes", "weather")
	require.Equal(t, 0, result.ExitCode(), result.Stdout()+result.Stderr())
	requireOutput(t, result, "Deleted project weather.")
	assert.NoDirExists(t, filepath.Join(in.home, "projects", "weather"))
	requireOutput(t, in.run(nil, "project", "delete", "default"), "the default project cannot be deleted")
}

// TestMissingProject proves Spec 102 "Changed on Disk": once intraday's DAG
// directory disappears, intraday is listed as missing and the scheduler
// does not start its queued run, while a key keeps its grant on it. Once
// the directory returns, intraday is active, the key reads its past run,
// and the queued run starts.
func TestMissingProject(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	// A working directory outside the DAG directory lets the queued run
	// start while that directory is gone, so only the scheduler keeps it
	// from starting.
	forecast := filepath.Join(in.home, "projects", "intraday", "forecast.yaml")
	spec, err := os.ReadFile(forecast)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(forecast, append(fmt.Appendf(nil, "working_dir: %q\n", filepath.ToSlash(in.out)), spec...), 0o600))
	in.run(t, "start", "--project", "intraday", "--run-id", "kept-1", "forecast").ExpectExitCode(0)
	require.Equal(t, "intraday", in.projectOf(t, "forecast"))
	in.run(t, "enqueue", "--project", "intraday", "forecast").ExpectExitCode(0)
	in.run(t, "enqueue", "--project", "day-ahead", "auction").ExpectExitCode(0)
	server, base, admin := startAuthProjectsServer(t, in)
	defer server.Stop()
	key := createProjectAPIKey(t, base, admin, "intraday", "viewer")

	dagDir := filepath.Join(in.home, "projects", "intraday")
	away := filepath.Join(t.TempDir(), "intraday")
	require.NoError(t, os.Rename(dagDir, away))
	require.Equal(t, map[string]string{"default": "active", "day-ahead": "active", "intraday": "missing"},
		listedProjects(t, base, admin).states())
	require.Equal(t, map[string]string{"intraday": "missing"}, listedProjects(t, base, key).states())

	// day-ahead's queued run shows that the scheduler starts queued runs.
	scheduler := startScheduler(t, in.dagu, in.env)
	require.Equal(t, "day-ahead", in.waitProjectOf(t, "auction"))
	require.Never(t, func() bool {
		_, err := os.Stat(filepath.Join(in.out, "forecast"))
		return err == nil
	}, 3*time.Second, 100*time.Millisecond, "the queued run of a missing project started")
	scheduler.Stop()

	require.NoError(t, os.Rename(away, dagDir))
	require.Equal(t, map[string]string{"intraday": "active"}, listedProjects(t, base, key).states())
	code, body := authorized(t, http.MethodGet, base+"/dag-runs/forecast/kept-1?project=intraday", key, "")
	require.Equal(t, http.StatusOK, code, body)
	startScheduler(t, in.dagu, in.env)
	require.Equal(t, "intraday", in.waitProjectOf(t, "forecast"))
}

// TestDisplayNameMovesNothing proves Spec 102 "Display Names": an admin
// sets a display name of 200 characters of any text, which the project
// list shows, and one of 201 is refused. The change moves no file or
// directory, and intraday's DAGs and runs answer at the same URLs.
func TestDisplayNameMovesNothing(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	in.run(t, "start", "--project", "intraday", "--run-id", "before", "forecast").ExpectExitCode(0)
	server, base := startProjectsServer(t, in)
	defer server.Stop()
	before := projectPaths(t, in.home)

	display := strings.Repeat("電力 / ", 40)
	require.Equal(t, 200, utf8.RuneCountInString(display))
	code, body := authorized(t, http.MethodPatch, base+"/projects/intraday", "", displayNameBody(t, display+"x"))
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = authorized(t, http.MethodPatch, base+"/projects/intraday", "", displayNameBody(t, display))
	require.Equal(t, http.StatusOK, code, body)

	require.Contains(t, listedProjects(t, base, "").Projects,
		listedProject{Name: "intraday", DisplayName: display, State: "active"})
	require.Equal(t, before, projectPaths(t, in.home))
	require.Equal(t, []string{"forecast"}, listedDAGs(t, base+"/dags?project=intraday"))
	code, body = get(t, base+"/dag-runs/forecast/before?project=intraday")
	require.Equal(t, http.StatusOK, code, body)
}

// displayNameBody returns a request to set a project's display name.
func displayNameBody(t *testing.T, displayName string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"displayName": displayName})
	require.NoError(t, err)
	return string(body)
}

// projectPaths returns the paths of the files and directories in the DAG
// and state directories of the projects of the Dagu home.
func projectPaths(t *testing.T, home string) []string {
	t.Helper()
	var paths []string
	for _, root := range []string{filepath.Join(home, "projects"), filepath.Join(home, "data", "projects")} {
		paths = append(paths, slices.Sorted(maps.Keys(fileTree(t, root)))...)
	}
	return paths
}

// TestUnattachedStateDirs proves Spec 102 "State Directory", "Paths Set
// Apart", and "Changed on Disk". Once the registry loses project ops, each
// of its state directories, those under paths.log_dir included, is listed
// as unattached, and a create of ops is refused rather than attach them by
// name. A restore registers ops again under the ID they record.
func TestUnattachedStateDirs(t *testing.T) {
	t.Parallel()
	in := newLibraryInstall(t)
	logDir := filepath.Join(t.TempDir(), "logs")
	setApart := []string{"DAGU_LOG_DIR=" + logDir}
	in.run(setApart, "project", "create", "ops").ExpectExitCode(0)
	id := registeredIDs(t, in.home)["ops"]
	require.NotEmpty(t, id)
	unregister(t, in.home, "ops")

	in.serve(t, setApart, func(base string) {
		list := listedProjects(t, base, "")
		require.NotContains(t, list.states(), "ops")
		var unattached []string
		for _, dir := range list.UnattachedStateDirs {
			require.Equal(t, "ops", dir.Name, dir.Path)
			unattached = append(unattached, dir.Path)
		}
		require.ElementsMatch(t, []string{
			filepath.Join(in.home, "data", "projects", "ops"),
			filepath.Join(logDir, ".projects", "ops"),
			filepath.Join(logDir, ".projects", "ops.library"),
		}, unattached)

		code, body := post(t, base+"/projects", "", `{"name":"ops"}`)
		require.Equal(t, http.StatusConflict, code, body)
		require.Contains(t, body, "records another project")
		code, body = post(t, base+"/projects/unattached/ops/restore", "", "")
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, id, registeredIDs(t, in.home)["ops"])
		require.Empty(t, listedProjects(t, base, "").UnattachedStateDirs)
	})
}

// registeredIDs returns the ID of each project of the registry, by name.
func registeredIDs(t *testing.T, home string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "data", "projects.json"))
	require.NoError(t, err)
	var registry struct {
		Projects []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"projects"`
	}
	require.NoError(t, json.Unmarshal(data, &registry))
	ids := make(map[string]string, len(registry.Projects))
	for _, p := range registry.Projects {
		ids[p.Name] = p.ID
	}
	return ids
}

// unregister removes the project name from the registry by hand, as a lost
// or restored registry file would, and keeps the rest of the file.
func unregister(t *testing.T, home, name string) {
	t.Helper()
	path := filepath.Join(home, "data", "projects.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var registry map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &registry))
	var projects []map[string]any
	require.NoError(t, json.Unmarshal(registry["projects"], &projects))
	kept := slices.DeleteFunc(projects, func(p map[string]any) bool { return p["name"] == name })
	require.Len(t, kept, len(projects)-1)
	registry["projects"], err = json.Marshal(kept)
	require.NoError(t, err)
	data, err = json.Marshal(registry)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// projectList is the answer of /projects.
type projectList struct {
	Projects            []listedProject `json:"projects"`
	UnattachedStateDirs []struct {
		Path string `json:"path"`
		Name string `json:"name"`
	} `json:"unattachedStateDirs"`
}

// listedProject is a project as /projects lists it.
type listedProject struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	State       string `json:"state"`
}

// listedProjects returns the answer of /projects to the caller of token.
func listedProjects(t *testing.T, base, token string) projectList {
	t.Helper()
	code, body := authorized(t, http.MethodGet, base+"/projects", token, "")
	require.Equal(t, http.StatusOK, code, body)
	var list projectList
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	return list
}

// states returns the state of each listed project, by name.
func (l projectList) states() map[string]string {
	states := make(map[string]string, len(l.Projects))
	for _, p := range l.Projects {
		states[p.Name] = p.State
	}
	return states
}

// startScheduler starts dagu scheduler with env, and logs its output when
// the test fails.
func startScheduler(t *testing.T, dagu *harness.Runner, env []string) *harness.Process {
	t.Helper()
	scheduler := dagu.StartWithEnv(append(slices.Clone(env),
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		if t.Failed() {
			scheduler.Stop()
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})
	return scheduler
}
