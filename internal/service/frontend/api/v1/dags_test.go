// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getJSONWhenAvailable(t *testing.T, server test.Server, url string, out any) bool {
	t.Helper()

	resp := server.Client().Get(url).Send(t)
	if resp.Response.StatusCode() == http.StatusNotFound {
		return false
	}

	require.Equal(t, http.StatusOK, resp.Response.StatusCode(), "unexpected status code")
	resp.Unmarshal(t, out)
	return true
}

func sendRawRequestStatus(
	t *testing.T,
	server test.Server,
	method string,
	requestPath string,
	body []byte,
) int {
	t.Helper()

	baseURL := fmt.Sprintf(
		"http://%s:%d",
		server.Config.Server.Host,
		server.Config.Server.Port,
	)
	var bodyReader *bytes.Reader
	if body == nil {
		bodyReader = bytes.NewReader(nil)
	} else {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequest(method, baseURL+requestPath, bodyReader)
	require.NoError(t, err)
	req.URL.RawPath = requestPath
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp.StatusCode
}

func apiStatusOutputValue(t *testing.T, status *ir.DAGRunStatus, key string) string {
	t.Helper()

	require.NotNil(t, status)
	for _, node := range status.Nodes {
		if node.OutputVariables == nil {
			continue
		}
		value, ok := node.OutputVariables.Load(key)
		if ok {
			result, ok := value.(string)
			require.True(t, ok, "output %q has unexpected type %T", key, value)
			result = strings.TrimPrefix(result, key+"=")
			return result
		}
	}

	t.Fatalf("output %q not found in DAG-run status", key)
	return ""
}

func asGetDAGSpecResp(t *testing.T, respObj any) *api.GetDAGSpec200JSONResponse {
	t.Helper()

	resp, ok := respObj.(*api.GetDAGSpec200JSONResponse)
	if ok {
		return resp
	}
	valueResp, ok := respObj.(api.GetDAGSpec200JSONResponse)
	require.True(t, ok, "expected GetDAGSpec 200 response, got %T", respObj)
	return &valueResp
}

func TestDAGRunHistoryReturnsNotFoundForMissingDAG(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	server.Client().Get("/api/v1/dags/missing-dag/dag-runs").
		ExpectStatus(http.StatusNotFound).Send(t)
}

// The history of a workflow comes in pages, each with the cursor of the next
// page of older runs.
func TestDAGRunHistoryPages(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	spec := "steps:\n  - run: echo hi\n"
	dagName := "history_pages"
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)

	dag := &ir.DAG{Name: dagName}
	base := time.Now().Add(-time.Hour)
	for i, runID := range []string{"old", "mid", "new"} {
		attempt, err := server.DAGRunRepository.CreateAttempt(server.Context, dag, base.Add(time.Duration(i)*time.Minute), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag)
		status.DAGRunID = runID
		status.AttemptID = attempt.ID()
		status.Status = ir.Succeeded
		require.NoError(t, attempt.Open(server.Context))
		require.NoError(t, attempt.Write(server.Context, status))
		require.NoError(t, attempt.Close(server.Context))
	}

	read := func(query string) ([]string, *string) {
		var page api.GetDAGDAGRunHistory200JSONResponse
		server.Client().Get("/api/v1/dags/"+dagName+"/dag-runs?"+query).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &page)
		ids := make([]string, 0, len(page.DagRuns))
		for _, run := range page.DagRuns {
			ids = append(ids, run.DagRunId)
		}
		return ids, page.NextCursor
	}

	ids, cursor := read("limit=2")
	require.Equal(t, []string{"new", "mid"}, ids)
	require.NotNil(t, cursor)
	ids, cursor = read("limit=2&cursor=" + url.QueryEscape(*cursor))
	require.Equal(t, []string{"old"}, ids)
	require.Nil(t, cursor)

	server.Client().Get("/api/v1/dags/" + dagName + "/dag-runs?cursor=bogus").
		ExpectStatus(http.StatusBadRequest).Send(t)
}

func TestDAGWritesDisabledInReadOnlyMode(t *testing.T) {
	t.Parallel()
	// Setup server with gitSync.enabled=true, pushEnabled=false (read-only mode)
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.GitSync.Enabled = true
		cfg.GitSync.PushEnabled = false
	}))

	t.Run("CreateNewDAG", func(t *testing.T) {
		spec := "steps:\n  - command: echo test"
		server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "test_dag",
			Spec: &spec,
		}).ExpectStatus(http.StatusForbidden).Send(t)
	})

	t.Run("DeleteDAG", func(t *testing.T) {
		server.Client().Delete("/api/v1/dags/any_dag").
			ExpectStatus(http.StatusForbidden).Send(t)
	})

	t.Run("UpdateDAGSpec", func(t *testing.T) {
		server.Client().Put("/api/v1/dags/any_dag/spec", api.UpdateDAGSpecJSONRequestBody{
			Spec: "steps:\n  - command: echo updated",
		}).ExpectStatus(http.StatusForbidden).Send(t)
	})

	t.Run("RenameDAG", func(t *testing.T) {
		server.Client().Post("/api/v1/dags/any_dag/rename", api.RenameDAGJSONRequestBody{
			NewFileName: "new_name",
		}).ExpectStatus(http.StatusForbidden).Send(t)
	})
}

func TestDAGWritesAllowedWhenPushEnabled(t *testing.T) {
	t.Parallel()
	// Setup server with gitSync.enabled=true, pushEnabled=true
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.GitSync.Enabled = true
		cfg.GitSync.PushEnabled = true
	}))

	// Test CreateNewDAG is allowed
	spec := "steps:\n  - command: echo test"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "test_dag_push_enabled",
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Cleanup
	server.Client().Delete("/api/v1/dags/test_dag_push_enabled").ExpectStatus(http.StatusNoContent).Send(t)
}

func TestDAGWritesAllowedWhenGitSyncDisabled(t *testing.T) {
	t.Parallel()
	// Setup server with gitSync.enabled=false (default)
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.GitSync.Enabled = false
	}))

	// Test CreateNewDAG is allowed
	spec := "steps:\n  - command: echo test"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "test_dag_gitsync_disabled",
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Cleanup
	server.Client().Delete("/api/v1/dags/test_dag_gitsync_disabled").ExpectStatus(http.StatusNoContent).Send(t)
}

// The tests of DAG definitions share one server: each makes its own DAGs
// and changes no setting that the others read.
func TestDAGDefinitionAPI(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	for _, tt := range []struct {
		name string
		run  func(*testing.T, test.Server)
	}{
		{"DetailsParamTitle", dagDefinitionParamTitle},
		{"DetailsComputedParam", dagDefinitionComputedParam},
		{"SpecWarnings", dagDefinitionSpecWarnings},
		{"SpecUpcomingRuns", dagDefinitionUpcomingRuns},
		{"ScheduleCoincidences", dagDefinitionScheduleCoincidences},
		{"CreateRefusesPathTraversal", dagDefinitionPathTraversal},
		{"TestSuffixReserved", dagDefinitionTestSuffixReserved},
		{"SuspensionRecordsPeriod", dagDefinitionSuspensionPeriod},
		{"ValidateIssuesAndScope", dagDefinitionValidateScope},
		{"ValidateInvalidSpec", dagDefinitionValidateInvalid},
		{"SpecSha256", dagDefinitionSpecSha256},
		{"UpdateSpecSha256", dagDefinitionUpdateSha256},
		{"UpdateSpecConflict", dagDefinitionUpdateConflict},
		{"UpdateInvalidYAML", dagDefinitionUpdateInvalidYAML},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.run(t, server)
		})
	}
}

// Start forms label a titled param by its title and keep its name visible,
// so the details response carries both.
func dagDefinitionParamTitle(t *testing.T, server test.Server) {
	definition := `params:
  - name: region
    title: AWS region
    description: Region the instances are launched in.
steps:
  - command: echo ${region}
`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "param_title", Spec: &definition,
	}).ExpectStatus(http.StatusCreated).Send(t)

	var details api.GetDAGDetails200JSONResponse
	server.Client().Get("/api/v1/dags/param_title").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.NotNil(t, details.Dag)
	require.NotNil(t, details.Dag.ParamDefs)
	require.Len(t, *details.Dag.ParamDefs, 1)
	def := (*details.Dag.ParamDefs)[0]
	assert.Equal(t, "region", *def.Name)
	require.NotNil(t, def.Title)
	assert.Equal(t, "AWS region", *def.Title)
	require.NotNil(t, def.Description)
	assert.Equal(t, "Region the instances are launched in.", *def.Description)
}

// A param with an eval is marked computed, so start forms leave it unset
// and its default stays the fallback for an eval that fails.
func dagDefinitionComputedParam(t *testing.T, server test.Server) {
	definition := `params:
  - name: region
    default: us
  - name: stamp
    eval: "` + "`date +%s`" + `"
    default: fallback
steps:
  - command: echo ${stamp}
`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "param_computed", Spec: &definition,
	}).ExpectStatus(http.StatusCreated).Send(t)

	var details api.GetDAGDetails200JSONResponse
	server.Client().Get("/api/v1/dags/param_computed").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.NotNil(t, details.Dag)
	require.NotNil(t, details.Dag.ParamDefs)
	require.Len(t, *details.Dag.ParamDefs, 2)
	assert.Nil(t, (*details.Dag.ParamDefs)[0].Computed)
	stamp := (*details.Dag.ParamDefs)[1]
	require.NotNil(t, stamp.Computed)
	assert.True(t, *stamp.Computed)
}

func dagDefinitionSpecWarnings(t *testing.T, server test.Server) {
	for _, tc := range []struct {
		name     string
		root     string
		step     string
		warnings int
	}{
		{name: "implicit", warnings: 1},
		{name: "explicit", root: "working_dir: ./repo\n"},
		{name: "container", root: "working_dir: ./repo\n", step: "    container: {image: alpine}\n", warnings: 1},
		{name: "container_explicit", step: "    container: {image: alpine, working_dir: /repo}\n"},
		{name: "existing_warning", root: "working_dir: ./repo\nmax_active_runs: 3\n", warnings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "warning_" + tc.name
			definition := tc.root + `steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
` + tc.step
			response := server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
				Name: &name, Spec: definition,
			}).ExpectStatus(http.StatusOK).Send(t)
			var validation api.ValidateDAGSpec200JSONResponse
			response.Unmarshal(t, &validation)
			require.True(t, validation.Valid)
			require.Empty(t, validation.Errors)
			require.Len(t, validation.Warnings, tc.warnings)

			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
				Name: name, Spec: &definition,
			}).ExpectStatus(http.StatusCreated).Send(t)
			response = server.Client().Get("/api/v1/dags/" + name + "/spec").ExpectStatus(http.StatusOK).Send(t)
			var saved api.GetDAGSpec200JSONResponse
			response.Unmarshal(t, &saved)
			require.Empty(t, saved.Errors)
			require.Equal(t, validation.Warnings, saved.Warnings)

			// The details response also supplies the editor's live SSE updates.
			response = server.Client().Get("/api/v1/dags/" + name).ExpectStatus(http.StatusOK).Send(t)
			var details api.GetDAGDetails200JSONResponse
			response.Unmarshal(t, &details)
			require.Empty(t, details.Errors)
			require.Equal(t, validation.Warnings, details.Warnings)

			response = server.Client().Put("/api/v1/dags/"+name+"/spec", api.UpdateDAGSpecJSONRequestBody{
				Spec: definition + "\n# saved\n",
			}).ExpectStatus(http.StatusOK).Send(t)
			var updated api.UpdateDAGSpec200JSONResponse
			response.Unmarshal(t, &updated)
			require.Empty(t, updated.Errors)
		})
	}
}

// The editor previews fire times from an unsaved spec, and the saved DAG's
// spec and details pages show the same list.
func dagDefinitionUpcomingRuns(t *testing.T, server test.Server) {
	name := "upcoming_runs"
	definition := `schedule:
  - "0 18 * * *"
  - "CRON_TZ=Asia/Tokyo 0 9 * * *"
steps:
  - run: echo hello
`
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)

	requireUpcomingRuns := func(t *testing.T, runs *[]api.UpcomingRun) {
		t.Helper()
		require.NotNil(t, runs)
		require.Len(t, *runs, 10)
		for i, run := range *runs {
			if i > 0 {
				require.True(t, (*runs)[i-1].Time.Before(run.Time))
			}
			switch run.ScheduleIndex {
			case 0:
				require.Equal(t, server.Config.Core.Location.String(), run.Timezone)
				require.Equal(t, 18, run.Time.In(server.Config.Core.Location).Hour())
			case 1:
				require.Equal(t, "Asia/Tokyo", run.Timezone)
				require.Equal(t, 9, run.Time.In(tokyo).Hour())
			default:
				t.Fatalf("unexpected schedule index %d", run.ScheduleIndex)
			}
		}
	}

	response := server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name, Spec: definition,
	}).ExpectStatus(http.StatusOK).Send(t)
	var validation api.ValidateDAGSpec200JSONResponse
	response.Unmarshal(t, &validation)
	require.True(t, validation.Valid)
	require.NotNil(t, validation.Dag)
	requireUpcomingRuns(t, validation.Dag.UpcomingRuns)

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: name, Spec: &definition,
	}).ExpectStatus(http.StatusCreated).Send(t)

	response = server.Client().Get("/api/v1/dags/" + name + "/spec").ExpectStatus(http.StatusOK).Send(t)
	var saved api.GetDAGSpec200JSONResponse
	response.Unmarshal(t, &saved)
	require.NotNil(t, saved.Dag)
	requireUpcomingRuns(t, saved.Dag.UpcomingRuns)

	response = server.Client().Get("/api/v1/dags/" + name).ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGDetails200JSONResponse
	response.Unmarshal(t, &details)
	require.NotNil(t, details.Dag)
	requireUpcomingRuns(t, details.Dag.UpcomingRuns)
	require.Nil(t, details.Dag.UpcomingRunsHold)

	// A suspended DAG still lists its schedule's runs, and says none will start.
	server.Client().Post("/api/v1/dags/"+name+"/suspend", api.UpdateDAGSuspensionStateJSONRequestBody{
		Suspend: true,
	}).ExpectStatus(http.StatusOK).Send(t)
	response = server.Client().Get("/api/v1/dags/" + name + "/spec").ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &saved)
	require.NotNil(t, saved.Dag.UpcomingRunsHold)
	require.Equal(t, api.UpcomingRunsHoldSuspended, *saved.Dag.UpcomingRunsHold)
}

// The DAG starts one run per time, so the daily schedule never starts while
// the hourly one is listed first. The search reaches past the ten listed
// runs, so the result does not depend on the time of day of the request.
func dagDefinitionScheduleCoincidences(t *testing.T, server test.Server) {
	name := "coincidences"
	validate := func(t *testing.T, definition string) *api.DAGDetails {
		t.Helper()
		response := server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
			Name: &name, Spec: definition,
		}).ExpectStatus(http.StatusOK).Send(t)
		var validation api.ValidateDAGSpec200JSONResponse
		response.Unmarshal(t, &validation)
		require.True(t, validation.Valid, validation.Errors)
		require.NotNil(t, validation.Dag)
		return validation.Dag
	}

	dag := validate(t, `params:
  mode: manual
schedule:
  - expression: "0 * * * *"
    params:
      mode: x
  - expression: "0 5 * * *"
    params:
      mode: y
steps:
  - run: echo hello
`)
	require.NotNil(t, dag.UpcomingRuns)
	require.Len(t, *dag.UpcomingRuns, 10)
	require.NotNil(t, dag.ScheduleCoincidences)
	require.Len(t, *dag.ScheduleCoincidences, 1)
	coincidence := (*dag.ScheduleCoincidences)[0]
	require.Equal(t, 1, coincidence.ScheduleIndex)
	require.Equal(t, 0, coincidence.PrecedingScheduleIndex)
	require.Equal(t, 5, coincidence.Time.In(server.Config.Core.Location).Hour())
	require.Equal(t, server.Config.Core.Location.String(), coincidence.Timezone)

	dag = validate(t, `schedule:
  - "0 * * * *"
  - "30 5 * * *"
steps:
  - run: echo hello
`)
	require.Nil(t, dag.ScheduleCoincidences)

	// A schedule of a profile is active only while that profile is the DAG's
	// default, so it keeps the other schedule from starting only then.
	profiled := `schedule:
  - expression: "0 5 * * *"
    profile: prod
  - "0 5 * * *"
steps:
  - run: echo hello
`
	require.Nil(t, validate(t, profiled).ScheduleCoincidences)
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: name, Spec: &profiled,
	}).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Post("/api/v1/profiles", api.CreateRuntimeProfileJSONRequestBody{
		Name: "prod",
	}).ExpectStatus(http.StatusCreated).Send(t)
	prod := api.RuntimeProfileName("prod")
	server.Client().Put("/api/v1/dags/"+name+"/settings", api.UpdateDAGSettingsJSONRequestBody{
		Profile: &prod,
	}).ExpectStatus(http.StatusOK).Send(t)
	dag = validate(t, profiled)
	require.NotNil(t, dag.ScheduleCoincidences)
	require.Len(t, *dag.ScheduleCoincidences, 1)
	require.Equal(t, 1, (*dag.ScheduleCoincidences)[0].ScheduleIndex)
	require.Equal(t, 0, (*dag.ScheduleCoincidences)[0].PrecedingScheduleIndex)
}

// A calendar's holidays show in the preview as skipped dates, and the
// calendar list names the calendars the editor can complete.
func TestDAGSpecCalendars(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	calendarsDir := server.Config.Paths.CalendarsDir
	require.NotEmpty(t, calendarsDir)
	require.NoError(t, os.MkdirAll(calendarsDir, 0o750))
	// Every day is a business day except tomorrow, so the preview is
	// deterministic whatever day the test runs.
	tomorrow := time.Now().In(server.Config.Core.Location).AddDate(0, 0, 1).Format(time.DateOnly)
	require.NoError(t, os.WriteFile(filepath.Join(calendarsDir, "ops.yaml"), []byte(
		"description: Operations days\nweekdays: [MON, TUE, WED, THU, FRI, SAT, SUN]\nholidays:\n  - date: "+tomorrow+"\n    name: Maintenance\n",
	), 0o600))

	name := "calendar_preview"
	definition := `schedule:
  - expression: "0 12 * * *"
    calendar: ops
steps:
  - run: echo hello
`
	response := server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name, Spec: definition,
	}).ExpectStatus(http.StatusOK).Send(t)
	var validation api.ValidateDAGSpec200JSONResponse
	response.Unmarshal(t, &validation)
	require.True(t, validation.Valid, validation.Errors)
	require.NotNil(t, validation.Dag.Schedule)
	require.Equal(t, "ops", *(*validation.Dag.Schedule)[0].Calendar)

	var skipped []api.Holiday
	for _, run := range *validation.Dag.UpcomingRuns {
		require.NotEqual(t, tomorrow, run.Time.Format(time.DateOnly))
		if run.SkippedHolidays != nil {
			skipped = append(skipped, *run.SkippedHolidays...)
		}
	}
	require.Len(t, skipped, 1)
	require.Equal(t, tomorrow, skipped[0].Date.Format(time.DateOnly))
	require.Equal(t, "Maintenance", *skipped[0].Name)

	response = server.Client().Get("/api/v1/calendars").ExpectStatus(http.StatusOK).Send(t)
	var calendars api.ListCalendars200JSONResponse
	response.Unmarshal(t, &calendars)
	require.Len(t, calendars.Calendars, 2)
	require.Equal(t, "ops", calendars.Calendars[0].Name)
	require.Equal(t, "Operations days", *calendars.Calendars[0].Description)
	require.Equal(t, "weekdays", calendars.Calendars[1].Name)
	require.True(t, calendars.Calendars[1].Builtin)

	unknown := `schedule:
  - expression: "0 12 * * *"
    calendar: opps
steps:
  - run: echo hello
`
	response = server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name, Spec: unknown,
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &validation)
	require.False(t, validation.Valid)
	// The [line:column] prefix lets the editor mark the calendar line.
	require.Contains(t, validation.Errors,
		`[3:15] field 'schedule[0].calendar': unknown calendar "opps"; available: ops, weekdays`)
}

func TestDAGSpecInheritsBaseGraphType(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte("type: graph\n"), 0600))

	spec := `
steps:
  - name: build
    run: echo build
  - name: test
    run: echo test
    depends: [build]
`
	dagName := "inherits_base_graph_type"

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)
	t.Cleanup(func() {
		server.Client().Delete("/api/v1/dags/" + dagName).Send(t)
	})

	t.Run("ValidateDAGSpec", func(t *testing.T) {
		resp := server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
			Name: &dagName,
			Spec: spec,
		}).ExpectStatus(http.StatusOK).Send(t)

		var body api.ValidateDAGSpec200JSONResponse
		resp.Unmarshal(t, &body)
		require.True(t, body.Valid)
		require.Empty(t, body.Errors)
	})

	t.Run("GetDAGSpec", func(t *testing.T) {
		resp := server.Client().Get("/api/v1/dags/" + dagName + "/spec").
			ExpectStatus(http.StatusOK).
			Send(t)

		var body api.GetDAGSpec200JSONResponse
		resp.Unmarshal(t, &body)
		require.Empty(t, body.Errors)
		require.NotNil(t, body.Dag)
		require.NotNil(t, body.Dag.Steps)
		require.Len(t, *body.Dag.Steps, 2)
		require.NotNil(t, (*body.Dag.Steps)[1].Depends)
		require.Equal(t, []string{"build"}, *(*body.Dag.Steps)[1].Depends)
	})

	t.Run("UpdateDAGSpec", func(t *testing.T) {
		resp := server.Client().Put("/api/v1/dags/"+dagName+"/spec", api.UpdateDAGSpecJSONRequestBody{
			Spec: spec,
		}).ExpectStatus(http.StatusOK).Send(t)

		var body api.UpdateDAGSpec200JSONResponse
		resp.Unmarshal(t, &body)
		require.Empty(t, body.Errors)
	})
}

func dagDefinitionPathTraversal(t *testing.T, server test.Server) {

	traversalNames := []string{
		"../../tmp/traversal",
		"../escape",
		"foo/bar",
		"../../../etc/malicious",
	}

	for _, name := range traversalNames {
		t.Run("with_spec/"+name, func(t *testing.T) {
			spec := "steps:\n  - command: echo test"
			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
				Name: name,
				Spec: &spec,
			}).ExpectStatus(http.StatusBadRequest).Send(t)
		})

		t.Run("without_spec/"+name, func(t *testing.T) {
			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
				Name: name,
			}).ExpectStatus(http.StatusBadRequest).Send(t)
		})
	}

	t.Run("empty_name", func(t *testing.T) {
		server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "",
		}).ExpectStatus(http.StatusBadRequest).Send(t)
	})

	t.Run("dot_dot_name", func(t *testing.T) {
		server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "..",
		}).ExpectStatus(http.StatusBadRequest).Send(t)
	})
}

// The .test suffix is reserved for test files, so a DAG is neither created
// nor renamed under it, while its name field may end in .test.
func dagDefinitionTestSuffixReserved(t *testing.T, server test.Server) {
	spec := "name: smoke.test\nsteps:\n  - command: echo test"

	var created api.Error
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: "release.test", Spec: &spec}).
		ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &created)
	assert.Contains(t, created.Message, "reserved for workflow test files")

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: "smoke", Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	var renamed api.Error
	server.Client().Post("/api/v1/dags/smoke/rename", api.RenameDAGJSONRequestBody{NewFileName: "smoke.test"}).
		ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &renamed)
	assert.Contains(t, renamed.Message, "reserved for workflow test files")
}

func TestDAGFileNameRejectsEncodedTraversal(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	tests := []struct {
		name       string
		method     string
		path       string
		body       []byte
		wantStatus int
	}{
		{
			name:       "get spec",
			method:     http.MethodGet,
			path:       "/api/v1/dags/..%2F..%2Ftmp%2Fsecret/spec",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "delete dag",
			method:     http.MethodDelete,
			path:       "/api/v1/dags/..%2F..%2Ftmp%2Fsecret",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "start dag",
			method:     http.MethodPost,
			path:       "/api/v1/dags/..%2F..%2Ftmp%2Fsecret/start",
			body:       []byte(`{}`),
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status := sendRawRequestStatus(t, server, tc.method, tc.path, tc.body)
			require.Equal(t, tc.wantStatus, status)
		})
	}
}

func TestDAG(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	t.Run("CreateExecuteDelete", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
		// Create a new DAG
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "test_dag",
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Fetch the created DAG with the list endpoint
		resp := server.Client().Get("/api/v1/dags?name=test_dag").ExpectStatus(http.StatusOK).Send(t)
		var apiResp api.ListDAGs200JSONResponse
		resp.Unmarshal(t, &apiResp)

		require.Len(t, apiResp.Dags, 1, "expected one DAG")

		// Execute the created DAG
		resp = server.Client().Post("/api/v1/dags/test_dag/start", api.ExecuteDAGJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)

		require.NotEmpty(t, execResp.DagRunId, "expected a non-empty dag-run ID")

		// Check the status of the dag-run
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/test_dag/dag-runs/%s", execResp.DagRunId)
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			if !getJSONWhenAvailable(t, server, url, &dagRunStatus) {
				return false
			}

			return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond, "expected DAG to complete")

		// Delete the created DAG
		_ = server.Client().Delete("/api/v1/dags/test_dag").ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ListDAGsSorting", func(t *testing.T) {
		t.Parallel()
		// Test that ListDAGs respects sort parameters
		resp := server.Client().Get("/api/v1/dags?sort=name&order=asc").ExpectStatus(http.StatusOK).Send(t)
		var apiResp api.ListDAGs200JSONResponse
		resp.Unmarshal(t, &apiResp)

		// The test should pass regardless of the sort result
		// since we're only testing that the endpoint accepts the parameters
		require.NotNil(t, apiResp.Dags)
		require.NotNil(t, apiResp.Pagination)
	})

	t.Run("ExecuteDAGWithSingleton", func(t *testing.T) {
		t.Parallel()
		// Create a new DAG
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAG201JSONResponse{
			Name: "test_singleton_dag",
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Execute the DAG with singleton flag
		singleton := true
		resp := server.Client().Post("/api/v1/dags/test_singleton_dag/start", api.ExecuteDAGJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId, "expected a non-empty dag-run ID")

		// Clean up
		_ = server.Client().Delete("/api/v1/dags/test_singleton_dag").ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGWithJSONParams", func(t *testing.T) {
		t.Parallel()
		// Case 1: DAG with named params defined - JSON keys map to those params.
		// Verifies that JSON parameters are parsed as named key-value pairs,
		// not tokenized by whitespace (regression test for JSON params bug).
		spec := `
params:
  - key1: default1
  - key2: default2
steps:
  - name: echo_params
    run: echo "key1=${key1} key2=${key2}"
`
		dagName := "test_json_params"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		jsonParams := `{"key1": "test1", "key2": "test2"}`
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Params: &jsonParams,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)

		var dagRunDetails api.GetDAGDAGRunDetails200JSONResponse
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", dagName, execResp.DagRunId)
			if !getJSONWhenAvailable(t, server, url, &dagRunDetails) {
				return false
			}
			return dagRunDetails.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond, "DAG should complete")

		require.NotNil(t, dagRunDetails.DagRun.Params)
		params := *dagRunDetails.DagRun.Params
		require.Contains(t, params, "key1=test1")
		require.Contains(t, params, "key2=test2")
		require.NotContains(t, params, "1={", "JSON should not be tokenized")

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGWithJSONPositionalArg", func(t *testing.T) {
		t.Parallel()
		// Case 2: No named params defined - JSON passed as positional arg.
		// The entire JSON is stored as $1 and accessible via JSON path syntax ${1.key}.
		spec := `
steps:
  - name: show_json
    run: echo "key1=${1.key1} key2=${1.key2}"
`
		dagName := "test_json_positional"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Pass JSON as a single positional argument using array syntax
		jsonParams := `["{\"key1\": \"val1\", \"key2\": \"val2\"}"]`
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Params: &jsonParams,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)

		var dagRunDetails api.GetDAGDAGRunDetails200JSONResponse
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", dagName, execResp.DagRunId)
			if !getJSONWhenAvailable(t, server, url, &dagRunDetails) {
				return false
			}
			return dagRunDetails.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond, "DAG should complete")

		require.NotNil(t, dagRunDetails.DagRun.Params)
		params := *dagRunDetails.DagRun.Params
		// Positional arg $1 should contain the full JSON string
		require.Contains(t, params, `1={"key1": "val1", "key2": "val2"}`)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGAllowsFewerPositionalParamsThanDeclared", func(t *testing.T) {
		t.Parallel()
		spec := `
params: "p1 p2"
steps:
  - name: echo
    run: echo "${1} ${2}"
`
		dagName := "test_positional_fewer_allowed"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		params := "one"
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Params: &params,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", dagName, execResp.DagRunId)
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			if !getJSONWhenAvailable(t, server, url, &dagRunStatus) {
				return false
			}
			return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGRejectsTooManyPositionalParams", func(t *testing.T) {
		t.Parallel()
		spec := `
params: "p1 p2"
steps:
  - name: echo
    run: echo "${1} ${2}"
`
		dagName := "test_positional_too_many_rejected"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		params := "one two three"
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Params: &params,
		}).ExpectStatus(http.StatusBadRequest).Send(t)

		var errResp api.Error
		resp.Unmarshal(t, &errResp)
		require.Equal(t, api.ErrorCodeBadRequest, errResp.Code)
		require.Contains(t, errResp.Message, "too many positional params: expected at most 2, got 3")

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGWithLabels", func(t *testing.T) {
		t.Parallel()
		spec := `
steps:
  - name: echo_labels
    run: echo "labeled"
`
		dagName := "test_labels_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		labels := []string{"env=prod", "team=backend"}
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Labels: &labels,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)

		var details api.GetDAGRunDetails200JSONResponse
		require.Eventually(t, func() bool {
			if !getJSONWhenAvailable(t, server, fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, execResp.DagRunId), &details) {
				return false
			}
			return details.DagRunDetails.Labels != nil
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
		assert.ElementsMatch(t, labels, *details.DagRunDetails.Labels)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("ExecuteDAGWithInvalidLabels", func(t *testing.T) {
		t.Parallel()
		spec := `
steps:
  - name: echo
    run: echo "test"
`
		dagName := "test_invalid_labels_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		labels := []string{"!!!invalid"}
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{
			Labels: &labels,
		}).ExpectStatus(http.StatusBadRequest).Send(t)

		var errResp api.Error
		resp.Unmarshal(t, &errResp)
		require.Equal(t, api.ErrorCodeBadRequest, errResp.Code)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("EnqueueDAGWithLabels", func(t *testing.T) {
		t.Parallel()
		spec := `
steps:
  - name: echo_labels
    run: echo "enqueued"
`
		dagName := "test_enqueue_labels_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		labels := []string{"env=staging", "priority=low"}
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Labels: &labels,
		}).ExpectStatus(http.StatusOK).Send(t)

		var enqResp api.EnqueueDAGDAGRun200JSONResponse
		resp.Unmarshal(t, &enqResp)
		require.NotEmpty(t, enqResp.DagRunId)

		var details api.GetDAGRunDetails200JSONResponse
		require.Eventually(t, func() bool {
			if !getJSONWhenAvailable(t, server, fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, enqResp.DagRunId), &details) {
				return false
			}
			return details.DagRunDetails.Labels != nil
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
		assert.ElementsMatch(t, labels, *details.DagRunDetails.Labels)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("StartAndEnqueueRefuseParamsOverTheLimit", func(t *testing.T) {
		t.Parallel()
		spec := `
params:
  - PAYLOAD: ""
steps:
  - name: echo
    run: echo "test"
`
		dagName := "test_oversized_params_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		params := fmt.Sprintf(`{"PAYLOAD":%q}`, strings.Repeat("x", launcher.MaxParamsSize))
		for _, path := range []string{"/start", "/enqueue"} {
			resp := server.Client().Post("/api/v1/dags/"+dagName+path, api.ExecuteDAGJSONRequestBody{
				Params: &params,
			}).ExpectStatus(http.StatusBadRequest).Send(t)

			var errResp api.Error
			resp.Unmarshal(t, &errResp)
			require.Contains(t, errResp.Message, "params exceed", path)
		}

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	// A per-run selector is kept in the run's own DAG snapshot, which is what
	// the queue dispatcher, a retry, and a reschedule read.
	t.Run("EnqueueDAGWithWorkerSelector", func(t *testing.T) {
		t.Parallel()
		spec := `
worker_selector: local
steps:
  - name: echo
    run: echo "routed"
`
		dagName := "test_enqueue_worker_selector_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		selector := api.WorkerSelectorOverride{"zone": "b", "gpu": "yes"}
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			WorkerSelector: &selector,
		}).ExpectStatus(http.StatusOK).Send(t)

		var enqResp api.EnqueueDAGDAGRun200JSONResponse
		resp.Unmarshal(t, &enqResp)
		require.NotEmpty(t, enqResp.DagRunId)

		snapshot := snapshotDAGOf(t, server, dagName, enqResp.DagRunId)
		assert.Equal(t, map[string]string{"zone": "b", "gpu": "yes"}, snapshot.WorkerSelector)
		assert.False(t, snapshot.ForceLocal)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("WorkerSelectorRefusedWhenInvalidOrWithApproval", func(t *testing.T) {
		t.Parallel()
		plain := `
steps:
  - name: echo
    run: echo "test"
`
		approval := `
steps:
  - name: gate
    run: echo "gate"
    approval:
      prompt: "Approve the gate"
`
		for _, tc := range []struct {
			name     string
			spec     string
			selector api.WorkerSelectorOverride
		}{
			{name: "test_ws_bad_key_dag", spec: plain, selector: api.WorkerSelectorOverride{"bad key": "b"}},
			{name: "test_ws_empty_value_dag", spec: plain, selector: api.WorkerSelectorOverride{"zone": ""}},
			{name: "test_ws_approval_dag", spec: approval, selector: api.WorkerSelectorOverride{"zone": "b"}},
		} {
			_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
				Name: tc.name,
				Spec: &tc.spec,
			}).ExpectStatus(http.StatusCreated).Send(t)

			for _, path := range []string{"/start", "/enqueue"} {
				resp := server.Client().Post("/api/v1/dags/"+tc.name+path, api.ExecuteDAGJSONRequestBody{
					WorkerSelector: &tc.selector,
				}).ExpectStatus(http.StatusBadRequest).Send(t)

				var errResp api.Error
				resp.Unmarshal(t, &errResp)
				require.Equal(t, api.ErrorCodeBadRequest, errResp.Code, "%s %s", tc.name, path)
				require.Contains(t, errResp.Message, "workerSelector", "%s %s", tc.name, path)
			}

			_ = server.Client().Delete("/api/v1/dags/" + tc.name).ExpectStatus(http.StatusNoContent).Send(t)
		}
	})

	t.Run("EnqueueDAGWithInvalidLabels", func(t *testing.T) {
		t.Parallel()
		spec := `
steps:
  - name: echo
    run: echo "test"
`
		dagName := "test_enqueue_invalid_labels_dag"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		labels := []string{"@@@bad-label"}
		resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Labels: &labels,
		}).ExpectStatus(http.StatusBadRequest).Send(t)

		var errResp api.Error
		resp.Unmarshal(t, &errResp)
		require.Equal(t, api.ErrorCodeBadRequest, errResp.Code)

		_ = server.Client().Delete("/api/v1/dags/" + dagName).ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("EnqueueDAGRunFromSpec", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
		name := "inline_enqueue_spec"

		resp := server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
			Spec: spec,
			Name: &name,
		}).
			ExpectStatus(http.StatusOK).
			Send(t)

		var body api.EnqueueDAGRunFromSpec200JSONResponse
		resp.Unmarshal(t, &body)
		require.NotEmpty(t, body.DagRunId, "expected a non-empty dag-run ID")

		require.Eventually(t, func() bool {
			var dagRun api.GetDAGRunDetails200JSONResponse
			if !getJSONWhenAvailable(t, server, fmt.Sprintf("/api/v1/dag-runs/%s/%s", name, body.DagRunId), &dagRun) {
				return false
			}

			s := dagRun.DagRunDetails.Status
			return s == api.Status(ir.Queued) || s == api.Status(ir.Running) || s == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond, "expected DAG-run to reach queued state")
	})

	t.Run("HistoryGridDataUsesExecutionOrder", func(t *testing.T) {
		t.Parallel()
		spec := `
type: graph
steps:
  - name: c_leaf
    run: echo c
  - name: a_root
    run: echo a
  - name: b_mid
    run: echo b
    depends: [a_root]
`
		dagName := "test_history_execution_order"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)
		t.Cleanup(func() {
			_ = server.Client().Delete("/api/v1/dags/" + dagName).Send(t)
		})

		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)
		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)

		require.Eventually(t, func() bool {
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			if !getJSONWhenAvailable(t, server, fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", dagName, execResp.DagRunId), &dagRunStatus) {
				return false
			}
			return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond, "expected DAG to complete")

		resp = server.Client().Get("/api/v1/dags/" + dagName + "/dag-runs").
			ExpectStatus(http.StatusOK).Send(t)
		var history api.GetDAGDAGRunHistory200JSONResponse
		resp.Unmarshal(t, &history)

		pos := make(map[string]int, len(history.GridData))
		for i, item := range history.GridData {
			pos[item.Name] = i
		}

		require.Contains(t, pos, "c_leaf")
		require.Contains(t, pos, "a_root")
		require.Contains(t, pos, "b_mid")
		require.Less(t, pos["c_leaf"], pos["a_root"])
		require.Less(t, pos["a_root"], pos["b_mid"])
	})
}

// The DAG runs read host environment variables that TestMain sets.
func TestDAGExplicitHostEnv(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	t.Run("StartPreservesExplicitEnvFromFilteredChild", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(`
env:
  - EXPORTED_SECRET: ${API_START_EXPLICIT_ENV}
steps:
  - name: capture
    run: %q
    output: RESULT
`, test.EnvOutput("EXPORTED_SECRET", "API_START_EXPLICIT_ENV"))
		dagName := "api_start_explicit_env"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)
		t.Cleanup(func() {
			_ = server.Client().Delete("/api/v1/dags/" + dagName).Send(t)
		})

		resp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)

		var body api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &body)
		require.NotEmpty(t, body.DagRunId)

		ref := ir.NewDAGRunRef(dagName, body.DagRunId)
		require.Eventually(t, func() bool {
			attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
			if err != nil {
				return false
			}
			status, err := attempt.ReadStatus(server.Context)
			if err != nil {
				return false
			}
			return status.Status == ir.Succeeded
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

		attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
		require.NoError(t, err)
		status, err := attempt.ReadStatus(server.Context)
		require.NoError(t, err)
		require.Equal(t, "from-host|", apiStatusOutputValue(t, status, "RESULT"))
	})

	t.Run("EnqueuePersistsExplicitEnvForFilteredChild", func(t *testing.T) {
		t.Parallel()
		spec := fmt.Sprintf(`
queue: api_enqueue_explicit_env
env:
  - EXPORTED_SECRET: ${API_ENQUEUE_EXPLICIT_ENV}
steps:
  - name: capture
    run: %q
    output: RESULT
`, test.EnvOutput("EXPORTED_SECRET", "API_ENQUEUE_EXPLICIT_ENV"))
		dagName := "api_enqueue_explicit_env"

		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)
		t.Cleanup(func() {
			_ = server.Client().Delete("/api/v1/dags/" + dagName).Send(t)
		})

		resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)

		var body api.EnqueueDAGDAGRun200JSONResponse
		resp.Unmarshal(t, &body)
		require.NotEmpty(t, body.DagRunId)

		attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dagName, body.DagRunId))
		require.NoError(t, err)

		status, err := attempt.ReadStatus(server.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Queued, status.Status)

		queueProcessor := scheduler.NewQueueProcessor(
			server.QueueStore,
			server.DAGRunRepository,
			server.ProcRepository,
			scheduler.NewDAGExecutor(
				coordinator.New(server.ServiceRegistry, test.CoordinatorClientConfig(server.Config.Paths.DataDir)),
				server.SubCmdBuilder,
				server.Config.DefaultExecMode,
				server.Config.Paths.BaseConfig,
			),
			config.Queues{
				Enabled: true,
				Config: []config.QueueConfig{
					{Name: dagName, MaxActiveRuns: 1},
				},
			},
		)
		queueProcessor.ProcessQueueItems(server.Context, dagName)

		require.Eventually(t, func() bool {
			latestAttempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dagName, body.DagRunId))
			if err != nil {
				return false
			}
			latestStatus, err := latestAttempt.ReadStatus(server.Context)
			if err != nil {
				return false
			}
			return latestStatus.Status == ir.Succeeded
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

		latestAttempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dagName, body.DagRunId))
		require.NoError(t, err)
		latestStatus, err := latestAttempt.ReadStatus(server.Context)
		require.NoError(t, err)
		require.Equal(t, "from-host|", apiStatusOutputValue(t, latestStatus, "RESULT"))
	})
}

func TestDAGQuotedEquals(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	const dagName = "quoted_equals"
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, dagName, []byte(`params: default
steps:
  - id: print
    run: echo ok
`))

	for _, endpoint := range []string{"start", "enqueue"} {
		t.Run(endpoint, func(t *testing.T) {
			params := `"a=b bare c=\"x y\""`
			runID := "quoted-equals-" + endpoint
			var body any = api.ExecuteDAGJSONRequestBody{Params: &params, DagRunId: &runID}
			if endpoint == "enqueue" {
				body = api.EnqueueDAGDAGRunJSONRequestBody{Params: &params, DagRunId: &runID}
			}
			server.Client().Post("/api/v1/dags/"+dagName+"/"+endpoint, body).
				ExpectStatus(http.StatusOK).Send(t)

			var details api.GetDAGRunDetails200JSONResponse
			require.Eventually(t, func() bool {
				return getJSONWhenAvailable(t, server, "/api/v1/dag-runs/"+dagName+"/"+runID, &details) &&
					details.DagRunDetails.Params != nil
			}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
			require.Equal(t, `1=a=b bare c="x y"`, *details.DagRunDetails.Params)
		})
	}
}

func TestListDAGsMatchesFileNameWhenDagNameDiffers(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	spec := `
name: test_name
steps:
  - run: echo test
`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "approvaltest",
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)
	t.Cleanup(func() {
		server.Client().Delete("/api/v1/dags/approvaltest").Send(t)
	})

	resp := server.Client().
		Get("/api/v1/dags?name=approvaltest").
		ExpectStatus(http.StatusOK).
		Send(t)

	var body api.ListDAGs200JSONResponse
	resp.Unmarshal(t, &body)

	require.Len(t, body.Dags, 1)
	require.Equal(t, "approvaltest", body.Dags[0].FileName)
	require.Equal(t, "test_name", body.Dags[0].Dag.Name)
}

// The DAG list marks a DAG that sets disabled: true, so the UI turns off its
// Start and Retry, and leaves the field out for any other DAG.
func TestListDAGsMarksADisabledDAG(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	steps := "steps:\n  - run: echo ok\n"
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.DAGsDir, "list_off.yaml"), []byte("disabled: true\n"+steps), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.DAGsDir, "list_on.yaml"), []byte(steps), 0o600))

	var body api.ListDAGs200JSONResponse
	server.Client().Get("/api/v1/dags").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	disabled := map[string]*bool{}
	for _, item := range body.Dags {
		disabled[item.FileName] = item.Dag.Disabled
	}
	on := true
	assert.Equal(t, &on, disabled["list_off"])
	require.Contains(t, disabled, "list_on")
	assert.Nil(t, disabled["list_on"])
}

func TestRecursiveDAGDiscoveryUsesFileNameAPI(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.DAGDiscovery.Recursive = true
	}))

	nestedDir := filepath.Join(server.Config.Paths.DAGsDir, "team", "services")
	require.NoError(t, os.MkdirAll(nestedDir, 0750))
	dagSpec := fmt.Sprintf(`
name: nested-effective-name
steps:
  - %s
`, test.ShellQuote("exit 0"))
	require.NoError(t, os.WriteFile(filepath.Join(nestedDir, "nested-file.yaml"), []byte(dagSpec), 0600))

	resp := server.Client().Get("/api/v1/dags?name=nested-file").ExpectStatus(http.StatusOK).Send(t)
	var listBody api.ListDAGs200JSONResponse
	resp.Unmarshal(t, &listBody)
	require.Len(t, listBody.Dags, 1)
	assert.Equal(t, "nested-file", listBody.Dags[0].FileName)
	assert.Equal(t, "nested-effective-name", listBody.Dags[0].Dag.Name)

	resp = server.Client().Get("/api/v1/dags/nested-file").ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGDetails200JSONResponse
	resp.Unmarshal(t, &details)
	require.NotNil(t, details.Dag)
	assert.Equal(t, "nested-effective-name", details.Dag.Name)

	resp = server.Client().Post("/api/v1/dags/nested-file/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var executeBody api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &executeBody)
	require.NotEmpty(t, executeBody.DagRunId)

	require.Eventually(t, func() bool {
		url := fmt.Sprintf("/api/v1/dags/nested-file/dag-runs/%s", executeBody.DagRunId)
		var status api.GetDAGDAGRunDetails200JSONResponse
		if !getJSONWhenAvailable(t, server, url, &status) {
			return false
		}
		return status.DagRun.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
}

func TestExternalDAGFileSymlinkAPI(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.DAGDiscovery.Symlinks = true
	}))

	targetDir := t.TempDir()
	targetPath := filepath.Join(targetDir, "resolved-target-name-that-is-not-the-entry.yaml")
	dagSpec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
	require.NoError(t, os.WriteFile(targetPath, []byte(dagSpec), 0600))
	if err := os.Symlink(targetPath, filepath.Join(server.Config.Paths.DAGsDir, "external-link.yaml")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}

	resp := server.Client().Get("/api/v1/dags?name=external-link").
		ExpectStatus(http.StatusOK).Send(t)
	var listBody api.ListDAGs200JSONResponse
	resp.Unmarshal(t, &listBody)
	require.Len(t, listBody.Dags, 1)
	assert.Equal(t, "external-link", listBody.Dags[0].Dag.Name)

	resp = server.Client().Get("/api/v1/dags/external-link").
		ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGDetails200JSONResponse
	resp.Unmarshal(t, &details)
	require.NotNil(t, details.Dag)
	assert.Equal(t, "external-link", details.Dag.Name)

	resp = server.Client().Post(
		"/api/v1/dags/external-link/enqueue",
		api.EnqueueDAGDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)
	var enqueueBody api.EnqueueDAGDAGRun200JSONResponse
	resp.Unmarshal(t, &enqueueBody)
	require.NotEmpty(t, enqueueBody.DagRunId)

	resp = server.Client().Put("/api/v1/dags/external-link/spec", api.UpdateDAGSpecJSONRequestBody{
		Spec: dagSpec,
	}).ExpectStatus(http.StatusForbidden).Send(t)
	var errorBody api.Error
	resp.Unmarshal(t, &errorBody)
	assert.Equal(t, api.ErrorCodeForbidden, errorBody.Code)
	assert.Contains(t, errorBody.Message, "external file symlink")

	server.Client().Delete("/api/v1/dags/external-link").
		ExpectStatus(http.StatusForbidden).Send(t)
}

type stubSchedulerStateStore struct {
	state *schedulerstate.State
}

func (s stubSchedulerStateStore) Load(context.Context) (*schedulerstate.State, error) {
	return schedulerstate.Clone(s.state), nil
}

func (s stubSchedulerStateStore) LoadDAG(_ context.Context, dag string) (schedulerstate.DAGWatermark, error) {
	return schedulerstate.CloneDAGWatermark(s.state.DAGs[dag]), nil
}

func (stubSchedulerStateStore) Save(context.Context, *schedulerstate.State) error {
	return nil
}

func (stubSchedulerStateStore) LoadCatchup(context.Context) (map[string][]time.Time, error) {
	return nil, nil
}

func (stubSchedulerStateStore) SaveCatchup(context.Context, map[string][]time.Time) error {
	return nil
}

func TestListDAGsDataPreservesNextRunAcrossSSEPath(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	scheduledAt := time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	dag := helper.DAG(t, fmt.Sprintf(`
name: sse-next-run-dag
schedule:
  - at: "%s"
steps:
  - run: echo hi
`, scheduledAt.Format(time.RFC3339)))

	state := &schedulerstate.State{
		DAGs: map[string]schedulerstate.DAGWatermark{
			dag.Name: {
				NextRun: &scheduledAt,
				OneOffs: map[string]schedulerstate.OneOffScheduleState{
					dag.Schedule[0].Fingerprint(): {
						ScheduledTime: scheduledAt,
						Status:        schedulerstate.OneOffStatusPending,
					},
				},
			},
		},
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithSchedulerStateStore(stubSchedulerStateStore{state: state}),
	)

	name := dag.Name
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Name: &name},
	})
	require.NoError(t, err)

	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 1)
	require.NotNil(t, listResp.Dags[0].NextRun)
	require.True(t, scheduledAt.Equal(*listResp.Dags[0].NextRun))

	sseRespAny, err := apiImpl.GetDAGsListData(context.Background(), "name="+name)
	require.NoError(t, err)

	sseResp, ok := sseRespAny.(api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, sseResp.Dags, 1)
	require.NotNil(t, sseResp.Dags[0].NextRun)
	require.True(t, listResp.Dags[0].NextRun.Equal(*sseResp.Dags[0].NextRun))
}

func TestListDAGsDataUsesStoredEmptyNextRunProjection(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: inactive-profile-next-run-dag
schedule:
  - expression: "* * * * *"
    profile: prod
steps:
  - run: echo hi
`)

	state := &schedulerstate.State{
		DAGs: map[string]schedulerstate.DAGWatermark{
			dag.Name: {},
		},
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithSchedulerStateStore(stubSchedulerStateStore{state: state}),
	)

	name := dag.Name
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Name: &name},
	})
	require.NoError(t, err)

	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 1)
	require.Nil(t, listResp.Dags[0].NextRun)
}

func TestListDAGsDataFallsBackForMissingUnprofiledProjection(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: cold-unprofiled-next-run-dag
schedule:
  - expression: "* * * * *"
steps:
  - run: echo hi
`)

	state := &schedulerstate.State{
		DAGs: map[string]schedulerstate.DAGWatermark{},
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithSchedulerStateStore(stubSchedulerStateStore{state: state}),
	)

	name := dag.Name
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Name: &name},
	})
	require.NoError(t, err)

	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 1)
	require.NotNil(t, listResp.Dags[0].NextRun)
}

func TestNextRunProjectionUsesConfiguredLocation(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	est := time.FixedZone("EST", -5*3600)
	helper.Config.Core.Location = est

	schedule, err := ir.NewCronSchedule("0 15 * * *")
	require.NoError(t, err)

	dag := &ir.DAG{
		Name:     "timezone-next-run-dag",
		Schedule: []ir.Schedule{schedule},
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	now := time.Date(2026, 2, 7, 20, 30, 0, 0, time.UTC)
	next := localapi.NextRunProjectionForTest(context.Background(), apiImpl)(dag, now)

	require.Equal(t, time.Date(2026, 2, 8, 15, 0, 0, 0, est), next)
}

func TestGetDAGsListDataUsesConfiguredListDefaults(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.Config.UI.DAGs.SortField = "name"
	helper.Config.UI.DAGs.SortOrder = "desc"
	helper.DAG(t, `
name: sse-sort-alpha
steps:
  - run: echo alpha
`)
	helper.DAG(t, `
name: sse-sort-zulu
steps:
  - run: echo zulu
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{},
	})
	require.NoError(t, err)

	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 2)
	require.Equal(t, "sse-sort-zulu", listResp.Dags[0].Dag.Name)

	sseRespAny, err := apiImpl.GetDAGsListData(context.Background(), "")
	require.NoError(t, err)

	sseResp, ok := sseRespAny.(api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, sseResp.Dags, 2)
	require.Equal(t, listResp.Dags[0].Dag.Name, sseResp.Dags[0].Dag.Name)
	require.Equal(t, listResp.Dags[1].Dag.Name, sseResp.Dags[1].Dag.Name)
}

func TestListDAGsActiveFilterMatchesSSEPath(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.DAG(t, `
name: active-filter-live
schedule: "0 * * * *"
steps:
  - run: echo live
`)
	suspended := helper.DAG(t, `
name: active-filter-suspended
schedule: "0 * * * *"
steps:
  - run: echo suspended
`)
	helper.DAG(t, `
name: active-filter-unscheduled
steps:
  - run: echo unscheduled
`)
	require.NoError(t, helper.DAGRepository.SetSuspended(context.Background(), suspended.FileName(), true))

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	active := true
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Active: &active},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 1)
	assert.Equal(t, "active-filter-live", listResp.Dags[0].Dag.Name)
	assert.Equal(t, 1, listResp.Pagination.TotalRecords)

	sseRespAny, err := apiImpl.GetDAGsListData(context.Background(), "active=true")
	require.NoError(t, err)
	sseResp, ok := sseRespAny.(api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, sseResp.Dags, 1)
	assert.Equal(t, listResp.Dags[0].Dag.Name, sseResp.Dags[0].Dag.Name)
	assert.Equal(t, listResp.Pagination.TotalRecords, sseResp.Pagination.TotalRecords)
}

func TestGetDAGDetails_InvalidYAML_Returns200WithErrors(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	// Write an invalid YAML file directly to the DAGs directory
	invalidYAML := `this is not valid yaml: [unterminated`
	dagFile := helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "invalid-dag", []byte(invalidYAML))
	fileName := filepath.Base(dagFile)
	// Strip .yaml extension to match how the API resolves filenames
	fileName = fileName[:len(fileName)-len(".yaml")]

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: fileName,
	})
	// Should NOT return an error (which would become a 404/500)
	require.NoError(t, err)

	resp, ok := respObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", respObj)

	// Should contain build errors describing the YAML parse failure
	require.NotEmpty(t, resp.Errors, "expected build errors for invalid YAML")
}

func TestUpdateDAGSpec_AllowsLegacyDefinitionRuntimeVariableInput(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "legacy-definition-runtime-save", []byte(`
name: legacy-definition-runtime-save
steps:
  - run: echo original
`))

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	specText := `
name: legacy-definition-runtime-save
type: graph
step_types:
  repeat:
    type: command
    input_schema:
      type: object
      additionalProperties: false
      required: [message, count]
      properties:
        message:
          type: string
        count:
          type: integer
    template:
      exec:
        command: /bin/echo
        args:
          - {$input: message}
          - {$input: count}
steps:
  - id: produce
    run: echo 3
    output: COUNT
  - id: consume
    depends: [produce]
    type: repeat
    with:
      message: runtime value
      count: ${COUNT}
`

	respObj, err := apiImpl.UpdateDAGSpec(context.Background(), api.UpdateDAGSpecRequestObject{
		FileName: "legacy-definition-runtime-save",
		Body: &api.UpdateDAGSpecJSONRequestBody{
			Spec: specText,
		},
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.UpdateDAGSpec200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", respObj)
	require.Empty(t, resp.Errors)
}

func TestUpdateDAGSpec_StepConfigAliasCompatibility(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "step-config-alias-api", []byte(`
name: step-config-alias-api
steps:
  - run: echo original
`))

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.UpdateDAGSpec(context.Background(), api.UpdateDAGSpecRequestObject{
		FileName: "step-config-alias-api",
		Body: &api.UpdateDAGSpecJSONRequestBody{
			Spec: `
name: step-config-alias-api
steps:
  - name: request
    type: http
    command: GET https://example.com
    config:
      timeout: 30
`,
		},
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.UpdateDAGSpec200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", respObj)
	require.Empty(t, resp.Errors)
}

func TestUpdateDAGSpec_RejectsStepWithAndLegacyConfigTogether(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "step-mixed-config-api", []byte(`
name: step-mixed-config-api
steps:
  - run: echo original
`))

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.UpdateDAGSpec(context.Background(), api.UpdateDAGSpecRequestObject{
		FileName: "step-mixed-config-api",
		Body: &api.UpdateDAGSpecJSONRequestBody{
			Spec: `
name: step-mixed-config-api
steps:
  - name: request
    type: http
    command: GET https://example.com
    with:
      timeout: 30
    config:
      timeout: 60
`,
		},
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.UpdateDAGSpec200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", respObj)
	require.NotEmpty(t, resp.Errors)
	require.Contains(t, resp.Errors[0], `fields "with" and "config" cannot be used together`)
}

func TestUpdateDAGSpec_NotifiesDAGMutation(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "dag-update-notify", []byte(`
name: dag-update-notify
schedule: "34 * * * *"
steps:
  - run: echo original
`))

	var notified []string
	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithDAGMutationNotifier(func(fileName string) {
			notified = append(notified, fileName)
		}),
	)

	respObj, err := apiImpl.UpdateDAGSpec(context.Background(), api.UpdateDAGSpecRequestObject{
		FileName: "dag-update-notify",
		Body: &api.UpdateDAGSpecJSONRequestBody{
			Spec: `
name: dag-update-notify
schedule: "43 * * * *"
steps:
  - run: echo updated
`,
		},
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.UpdateDAGSpec200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", respObj)
	require.Empty(t, resp.Errors)
	require.Equal(t, []string{"dag-update-notify"}, notified)
}

func TestUpdateDAGSuspensionState_NotifiesDAGMutation(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: dag-suspend-notify
schedule: "43 * * * *"
steps:
  - run: echo original
`)

	var notified []string
	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithDAGMutationNotifier(func(fileName string) {
			notified = append(notified, fileName)
		}),
	)

	respObj, err := apiImpl.UpdateDAGSuspensionState(context.Background(), api.UpdateDAGSuspensionStateRequestObject{
		FileName: dag.FileName(),
		Body: &api.UpdateDAGSuspensionStateJSONRequestBody{
			Suspend: true,
		},
	})
	require.NoError(t, err)

	_, ok := respObj.(api.UpdateDAGSuspensionState200Response)
	require.True(t, ok, "expected 200 response, got %T", respObj)
	require.Equal(t, []string{dag.FileName()}, notified)
}

// A suspension, from its start to its resume, is a period in which the DAG's
// slots do not run.
func dagDefinitionSuspensionPeriod(t *testing.T, server test.Server) {
	dag := server.DAG(t, `schedule: "0 * * * *"
steps:
  - run: "true"
`)

	for _, suspend := range []bool{true, false} {
		server.Client().Post("/api/v1/dags/"+dag.FileName()+"/suspend", api.UpdateDAGSuspensionStateJSONRequestBody{
			Suspend: suspend,
		}).ExpectStatus(http.StatusOK).Send(t)
	}

	periods, _, err := store.NewPeriodStore(
		server.Backend.Collection(persis.CollectionSchedulerState),
		server.Backend.Collection(persis.CollectionSchedulerProcess),
		nil,
	).Ended(t.Context(), dag.FileName())
	require.NoError(t, err)
	require.Len(t, periods, 1)
	assert.Equal(t, schedulerstate.PeriodSuspended, periods[0].Reason)
	assert.False(t, periods[0].To.Before(periods[0].From))
}

// flakyPeriods is a period store whose AddSuspended fails while fail is set.
type flakyPeriods struct {
	schedulerstate.PeriodStore
	fail bool
}

func (s *flakyPeriods) AddSuspended(ctx context.Context, dag string, suspended schedulerstate.Period) error {
	if s.fail {
		return errors.New("period store unavailable")
	}
	return s.PeriodStore.AddSuspended(ctx, dag, suspended)
}

// suspendFlags keeps when the suspension of each suspended DAG began, and
// fails to change a flag while fail is set.
type suspendFlags struct {
	persis.DAGDefinitionStore
	since map[string]time.Time
	fail  bool
}

func (s *suspendFlags) GetMetadata(_ context.Context, id string) (*ir.DAG, error) {
	return &ir.DAG{Name: strings.TrimSuffix(id, ".yaml")}, nil
}

func (s *suspendFlags) SetSuspended(_ context.Context, id string, suspended bool) error {
	switch _, ok := s.since[id]; {
	case s.fail:
		return errors.New("flag store unavailable")
	case suspended && !ok:
		s.since[id] = time.Now()
	case !suspended:
		delete(s.since, id)
	}
	return nil
}

func (s *suspendFlags) SuspendedSince(_ context.Context, id string) (time.Time, bool, error) {
	since, ok := s.since[id]
	return since, ok, nil
}

// A resume records the suspension it ends before it clears the flag: one
// whose period cannot be recorded fails and leaves the DAG suspended, and one
// retried after the flag failed to clear records the period once, ending at
// the retry, as the DAG stayed suspended until then.
func TestUpdateDAGSuspensionState_RecordsPeriodBeforeResume(t *testing.T) {
	t.Parallel()
	helper := test.Setup(t)
	backend := persistestutil.NewMemoryBackend()
	periods := &flakyPeriods{PeriodStore: store.NewPeriodStore(
		backend.Collection(persis.CollectionSchedulerState),
		backend.Collection(persis.CollectionSchedulerProcess),
		nil,
	)}
	flags := &suspendFlags{since: map[string]time.Time{}}
	apiImpl := localapi.New(
		persis.NewDAGRepository(flags, persis.DAGRepositoryOptions{}), helper.DAGRunRepository, helper.QueueStore,
		helper.ProcRepository, helper.DAGRunMgr, helper.Config, nil, helper.ServiceRegistry, nil, nil,
		localapi.WithPeriodStore(periods),
	)
	toggle := func(suspend bool) error {
		_, err := apiImpl.UpdateDAGSuspensionState(t.Context(), api.UpdateDAGSuspensionStateRequestObject{
			FileName: "etl.yaml",
			Body:     &api.UpdateDAGSuspensionStateJSONRequestBody{Suspend: suspend},
		})
		return err
	}
	require.NoError(t, toggle(true))
	since := flags.since["etl.yaml"]

	periods.fail = true
	require.Error(t, toggle(false), "a period that cannot be recorded")
	assert.Contains(t, flags.since, "etl.yaml", "the DAG stays suspended")

	periods.fail, flags.fail = false, true
	require.Error(t, toggle(false), "a flag that cannot be cleared")
	flags.fail = false
	retried := time.Now()
	require.NoError(t, toggle(false), "the retry")
	assert.NotContains(t, flags.since, "etl.yaml")

	ended, _, err := periods.Ended(t.Context(), "etl.yaml")
	require.NoError(t, err)
	require.Len(t, ended, 1, "the retry records no second period")
	assert.True(t, since.Equal(ended[0].From), "from %s", ended[0].From)
	assert.False(t, ended[0].To.Before(retried), "the period ends at %s, before the retry", ended[0].To)
}

func TestLegacySuspensionViaAPI(t *testing.T) {
	t.Parallel()
	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, "name: legacy-suspended\nsteps: []\n")
	legacy := helper.Config.Paths.SuspendFlagsDirLegacy
	require.NoError(t, os.MkdirAll(legacy, 0o750))
	flag := filepath.Join(legacy, dag.FileName()+".suspend")
	require.NoError(t, os.WriteFile(flag, nil, 0o600))
	apiImpl := localapi.New(
		helper.DAGRepository, helper.DAGRunRepository, helper.QueueStore,
		helper.ProcRepository, helper.DAGRunMgr, helper.Config,
		nil, helper.ServiceRegistry, nil, nil,
	)
	ctx := context.Background()
	for _, suspended := range []bool{true, false} {
		if !suspended {
			resp, err := apiImpl.UpdateDAGSuspensionState(ctx, api.UpdateDAGSuspensionStateRequestObject{
				FileName: dag.FileName(),
				Body:     &api.UpdateDAGSuspensionStateJSONRequestBody{Suspend: false},
			})
			require.NoError(t, err)
			require.IsType(t, api.UpdateDAGSuspensionState200Response{}, resp)
		}
		resp, err := apiImpl.ListDAGs(ctx, api.ListDAGsRequestObject{})
		require.NoError(t, err)
		list, ok := resp.(*api.ListDAGs200JSONResponse)
		require.True(t, ok)
		require.Len(t, list.Dags, 1)
		assert.Equal(t, suspended, list.Dags[0].Suspended)
	}
	require.NoFileExists(t, flag)
	require.NoError(t, helper.DAGRepository.MigrateSuspensionState(ctx))
	suspended, err := helper.DAGRepository.IsSuspended(ctx, dag.FileName())
	require.NoError(t, err)
	assert.False(t, suspended)
}

func TestGetDAGDetails_EditorHintsIncludeInheritedLegacyDefinitions(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	require.NoError(t, os.WriteFile(helper.Config.Paths.BaseConfig, []byte(`
step_types:
  greet:
    type: command
    description: Send a greeting
    input_schema:
      type: object
      additionalProperties: false
      required: [message]
      properties:
        message:
          type: string
    template:
      exec:
        command: echo
        args:
          - {$input: message}
actions:
  slack.notify:
    description: Send Slack notification
    input_schema:
      type: object
      additionalProperties: false
      required: [text]
      properties:
        text:
          type: string
    template:
      action: http.request
      with:
        method: POST
        url: ${SLACK_WEBHOOK_URL}
        body: {$input: text}
`), 0o600))

	dag := helper.DAG(t, `
name: inherited-editor-hints
steps:
  - run: echo hi
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, resp.EditorHints)
	require.Len(t, resp.EditorHints.InheritedLegacyDefinitions, 1)
	require.NotNil(t, resp.EditorHints.InheritedCustomActions)
	require.Len(t, *resp.EditorHints.InheritedCustomActions, 1)

	hint := resp.EditorHints.InheritedLegacyDefinitions[0]
	require.Equal(t, "greet", hint.Name)
	require.Equal(t, "command", hint.TargetType)
	require.NotNil(t, hint.Description)
	require.Equal(t, "Send a greeting", *hint.Description)

	properties, ok := hint.InputSchema["properties"].(map[string]any)
	require.True(t, ok)
	message, ok := properties["message"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "string", message["type"])

	actionHint := (*resp.EditorHints.InheritedCustomActions)[0]
	require.Equal(t, "slack.notify", actionHint.Name)
	require.NotNil(t, actionHint.Description)
	require.Equal(t, "Send Slack notification", *actionHint.Description)

	actionProperties, ok := actionHint.InputSchema["properties"].(map[string]any)
	require.True(t, ok)
	text, ok := actionProperties["text"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "string", text["type"])
}

// A DAG's env includes the env of the global base config, which only
// developers and above may read, so lower roles see env names without values.
func TestGetDAGDetailsHidesEnvValuesBelowDeveloper(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t)
	require.NoError(t, os.WriteFile(helper.Config.Paths.BaseConfig, []byte("env:\n  - BASE_TOKEN: base-secret\n"), 0o600))
	dag := helper.DAG(t, "name: env-details\nsteps:\n  - run: echo hi\n")
	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithAuthService(stubAuthService{}),
	)

	envFor := func(role auth.Role) []string {
		ctx := auth.WithUser(context.Background(), &auth.User{Role: role, WorkspaceAccess: auth.AllWorkspaceAccess()})
		respObj, err := apiImpl.GetDAGDetails(ctx, api.GetDAGDetailsRequestObject{FileName: dag.FileName()})
		require.NoError(t, err)
		resp, ok := respObj.(api.GetDAGDetails200JSONResponse)
		require.True(t, ok)
		require.NotNil(t, resp.Dag)
		require.NotNil(t, resp.Dag.Env)
		return *resp.Dag.Env
	}

	assert.Contains(t, envFor(auth.RoleDeveloper), "BASE_TOKEN=base-secret")
	assert.Contains(t, envFor(auth.RoleOperator), "BASE_TOKEN="+config.MaskedValue)
	assert.Contains(t, envFor(auth.RoleViewer), "BASE_TOKEN="+config.MaskedValue)
}

// Loading a spec reads the files and the environment it names: a schema path
// such as /x/${HOME}/s.json comes back expanded in the load error. So a spec
// that a caller sends is loaded only for a caller who may write DAGs.
func TestSubmittedSpecLoadRequiresDAGWrite(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t)
	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithAuthService(stubAuthService{}),
	)
	ctxFor := func(role auth.Role) context.Context {
		return auth.WithUser(context.Background(), &auth.User{Role: role, WorkspaceAccess: auth.AllWorkspaceAccess()})
	}
	spec := "params:\n  schema: /nonexistent/${HOME}/schema.json\nsteps:\n  - run: echo hi\n"
	validate := func(role auth.Role) error {
		_, err := apiImpl.ValidateDAGSpec(ctxFor(role), api.ValidateDAGSpecRequestObject{
			Body: &api.ValidateDAGSpecJSONRequestBody{Spec: spec},
		})
		return err
	}

	requireAPIErrorStatus(t, validate(auth.RoleViewer), http.StatusForbidden)
	requireAPIErrorStatus(t, validate(auth.RoleOperator), http.StatusForbidden)
	require.NoError(t, validate(auth.RoleDeveloper))

	_, err := apiImpl.CreateNewDAG(ctxFor(auth.RoleOperator), api.CreateNewDAGRequestObject{
		Body: &api.CreateNewDAGJSONRequestBody{Name: "submitted-spec", Spec: &spec},
	})
	requireAPIErrorStatus(t, err, http.StatusForbidden)
}

// A reader cannot validate a spec, so the saved spec comes with the values
// that its steps can reference. Const values stay with developers and above,
// as a DAG inherits the consts of the global base config.
func TestGetDAGSpecIncludesReferenceScope(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t)
	require.NoError(t, os.WriteFile(helper.Config.Paths.BaseConfig, []byte("consts:\n  - TOKEN: base-value\n"), 0o600))
	dag := helper.DAG(t, "name: spec-scope\nparams:\n  - region: us\nsteps:\n  - run: echo hi\n")
	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithAuthService(stubAuthService{}),
	)
	scopeFor := func(role auth.Role) *api.ReferenceScope {
		ctx := auth.WithUser(context.Background(), &auth.User{Role: role, WorkspaceAccess: auth.AllWorkspaceAccess()})
		respObj, err := apiImpl.GetDAGSpec(ctx, api.GetDAGSpecRequestObject{FileName: dag.FileName()})
		require.NoError(t, err)
		resp := asGetDAGSpecResp(t, respObj)
		require.NotNil(t, resp.ReferenceScope)
		require.Len(t, resp.ReferenceScope.Params, 1)
		require.Equal(t, "region", resp.ReferenceScope.Params[0].Name)
		require.Len(t, resp.ReferenceScope.Consts, 1)
		require.Equal(t, "TOKEN", resp.ReferenceScope.Consts[0].Name)
		return resp.ReferenceScope
	}

	developer := scopeFor(auth.RoleDeveloper)
	require.NotNil(t, developer.Consts[0].DefaultValue)
	assert.Equal(t, "base-value", *developer.Consts[0].DefaultValue)
	assert.Nil(t, scopeFor(auth.RoleViewer).Consts[0].DefaultValue)
}

func TestGetDAGDetails_EditorHintsKeepDistinctDescriptions(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	require.NoError(t, os.WriteFile(helper.Config.Paths.BaseConfig, []byte(`
step_types:
  greet:
    type: command
    description: First description
    input_schema:
      type: object
      properties: {}
    template:
      exec:
        command: echo
  wave:
    type: command
    description: Second description
    input_schema:
      type: object
      properties: {}
    template:
      exec:
        command: echo
`), 0o600))

	dag := helper.DAG(t, `
name: inherited-editor-hint-descriptions
steps:
  - run: echo hi
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, resp.EditorHints)
	require.Len(t, resp.EditorHints.InheritedLegacyDefinitions, 2)

	require.NotNil(t, resp.EditorHints.InheritedLegacyDefinitions[0].Description)
	require.NotNil(t, resp.EditorHints.InheritedLegacyDefinitions[1].Description)
	require.Equal(t, "First description", *resp.EditorHints.InheritedLegacyDefinitions[0].Description)
	require.Equal(t, "Second description", *resp.EditorHints.InheritedLegacyDefinitions[1].Description)
}

func TestGetDAGDetails_InvalidYAMLStillReturnsEditorHints(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	require.NoError(t, os.WriteFile(helper.Config.Paths.BaseConfig, []byte(`
step_types:
  greet:
    type: command
    input_schema:
      type: object
      additionalProperties: false
      required: [message]
      properties:
        message:
          type: string
    template:
      exec:
        command: echo
        args:
          - {$input: message}
`), 0o600))

	invalidYAML := `this is not valid yaml: [unterminated`
	dagFile := helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "invalid-hints-dag", []byte(invalidYAML))
	fileName := filepath.Base(dagFile)
	fileName = fileName[:len(fileName)-len(".yaml")]

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	respObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: fileName,
	})
	require.NoError(t, err)

	resp, ok := respObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok)
	require.NotEmpty(t, resp.Errors)
	require.NotNil(t, resp.EditorHints)
	require.Len(t, resp.EditorHints.InheritedLegacyDefinitions, 1)
	require.Equal(t, "greet", resp.EditorHints.InheritedLegacyDefinitions[0].Name)
}

func TestGetDAGDetails_NonExistent_Returns404(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	_, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: "does-not-exist",
	})
	var apiErr *localapi.Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, 404, apiErr.HTTPStatus)
	require.Equal(t, api.ErrorCodeNotFound, apiErr.Code)
}

func TestGetDAGsListDataIncludingAltDirs(t *testing.T) {
	t.Parallel()
	t.Run("lists DAGs from both directories with query filters applied to the combined set", func(t *testing.T) {
		baseDir := t.TempDir()
		altDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(altDir, "alt-dag.yaml"), []byte("name: alt-dag\nsteps: []\n"), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(baseDir, "main-dag.yaml"), []byte("name: main-dag\nsteps: []\n"), 0600))

		cfg := &config.Config{}
		cfg.Paths.DAGsDir = baseDir
		cfg.Paths.AltDAGsDir = altDir
		cfg.Core.SkipExamples = true

		repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSearchPaths([]string{altDir}))
		require.NoError(t, err)
		apiImpl := localapi.New(repo, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)

		raw, err := apiImpl.GetDAGsListDataIncludingAltDirs(context.Background(), "")
		require.NoError(t, err)
		resp, ok := raw.(api.ListDAGs200JSONResponse)
		require.True(t, ok)
		var names []string
		for _, dag := range resp.Dags {
			names = append(names, dag.FileName)
		}
		require.ElementsMatch(t, []string{"alt-dag", "main-dag"}, names)

		rawFiltered, err := apiImpl.GetDAGsListDataIncludingAltDirs(context.Background(), "name=alt-dag")
		require.NoError(t, err)
		filtered, ok := rawFiltered.(api.ListDAGs200JSONResponse)
		require.True(t, ok)
		var filteredNames []string
		for _, dag := range filtered.Dags {
			filteredNames = append(filteredNames, dag.FileName)
		}
		require.Equal(t, []string{"alt-dag"}, filteredNames)
	})

	t.Run("matches regular listing when no alternate directory is configured", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Paths.DAGsDir = t.TempDir()
		cfg.Core.SkipExamples = true

		repo, err := persisfile.NewDAGRepository(cfg)
		require.NoError(t, err)
		apiImpl := localapi.New(repo, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)

		raw, err := apiImpl.GetDAGsListDataIncludingAltDirs(context.Background(), "")
		require.NoError(t, err)
		resp, ok := raw.(api.ListDAGs200JSONResponse)
		require.True(t, ok)
		require.Empty(t, resp.Dags)
	})
}

func TestGetDAGDetailsAndSpecIncludeNextRun(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	scheduledAt := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	dag := helper.DAG(t, fmt.Sprintf(`
name: dag-details-next-run
schedule:
  - at: "%s"
steps:
  - run: echo hi
`, scheduledAt.Format(time.RFC3339)))

	state := &schedulerstate.State{
		DAGs: map[string]schedulerstate.DAGWatermark{
			dag.Name: {
				NextRun: &scheduledAt,
				OneOffs: map[string]schedulerstate.OneOffScheduleState{
					dag.Schedule[0].Fingerprint(): {
						ScheduledTime: scheduledAt,
						Status:        schedulerstate.OneOffStatusPending,
					},
				},
			},
		},
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
		localapi.WithSchedulerStateStore(stubSchedulerStateStore{state: state}),
	)

	detailsRespObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	detailsResp, ok := detailsRespObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, detailsResp.Dag)
	require.NotNil(t, detailsResp.Dag.NextRun)
	require.True(t, scheduledAt.Equal(*detailsResp.Dag.NextRun))

	specRespObj, err := apiImpl.GetDAGSpec(context.Background(), api.GetDAGSpecRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	specResp := asGetDAGSpecResp(t, specRespObj)
	require.NotNil(t, specResp.Dag)
	require.NotNil(t, specResp.Dag.NextRun)
	require.True(t, scheduledAt.Equal(*specResp.Dag.NextRun))
}

func TestGetDAGSpecIncludesValueReferenceNotices(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: spec-value-resolution-notice
consts:
  - image: ${consts.missing}
steps:
  - run: echo ok
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	specRespObj, err := apiImpl.GetDAGSpec(context.Background(), api.GetDAGSpecRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	specResp := asGetDAGSpecResp(t, specRespObj)
	require.Len(t, specResp.ValueReferenceNotices, 1)

	notice := specResp.ValueReferenceNotices[0]
	require.NotNil(t, notice.FieldPath)
	require.Equal(t, "consts.image", *notice.FieldPath)
	require.NotNil(t, notice.Token)
	require.Equal(t, "${consts.missing}", *notice.Token)
	require.NotEmpty(t, notice.Message)
}

// The spec view loads the DAG with the skills directory of the DAGs
// directory, so a DAG with a valid skill shows no error.
func TestGetDAGSpecFindsSkills(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	folder := filepath.Join(helper.Config.Paths.DAGsDir, "skills", "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"),
		[]byte("---\nname: tone\ndescription: Rules of the voice\n---\nBe kind.\n"), 0o600))
	helper.CreateDAGFile(t, helper.Config.Paths.DAGsDir, "spec-skills", []byte(`
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`))

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)
	specRespObj, err := apiImpl.GetDAGSpec(context.Background(), api.GetDAGSpecRequestObject{FileName: "spec-skills"})
	require.NoError(t, err)
	assert.Empty(t, asGetDAGSpecResp(t, specRespObj).Errors)
}

// An enqueue through the API reloads the DAG with its params and the skills
// directory, so a DAG with a valid skill is queued and its run keeps the
// skill.
func TestEnqueueDAGWithSkills(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	folder := filepath.Join(server.Config.Paths.DAGsDir, "skills", "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"),
		[]byte("---\nname: tone\ndescription: Rules of the voice\n---\nBe kind.\n"), 0o600))
	spec := `
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "enqueue_skills",
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	var body api.EnqueueDAGDAGRun200JSONResponse
	server.Client().Post("/api/v1/dags/enqueue_skills/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	require.NotEmpty(t, body.DagRunId)

	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef("enqueue_skills", body.DagRunId))
	require.NoError(t, err)
	dag, err := attempt.ReadDAG(server.Context)
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	require.Len(t, dag.Steps[0].LLM.Skills, 1)
	assert.Equal(t, "Rules of the voice", dag.Steps[0].LLM.Skills[0].Description)
}

// A step-output reference without depends is reported as an inferred
// dependency on the step, not as a value-reference notice.
func TestGetDAGDetailsIncludesInferredDepends(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: dag-details-inferred-depends
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    run: echo ${steps.build.outputs.image}
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	specRespObj, err := apiImpl.GetDAGSpec(context.Background(), api.GetDAGSpecRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	specResp := asGetDAGSpecResp(t, specRespObj)
	require.Empty(t, specResp.ValueReferenceNotices)

	detailsRespObj, err := apiImpl.GetDAGDetails(context.Background(), api.GetDAGDetailsRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)
	detailsResp, ok := detailsRespObj.(api.GetDAGDetails200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", detailsRespObj)

	require.NotNil(t, detailsResp.Dag.Steps)
	steps := *detailsResp.Dag.Steps
	require.Len(t, steps, 2)
	require.Empty(t, steps[1].Depends)
	require.NotNil(t, steps[1].InferredDepends)
	require.Equal(t, []string{"build"}, *steps[1].InferredDepends)
}

func TestGetDAGSpecIncludesValueReferenceNoticeClassWithoutReason(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dag := helper.DAG(t, `
name: spec-runtime-value-resolution-notice
steps:
  - run: echo ${params.missing}
`)

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	specRespObj, err := apiImpl.GetDAGSpec(context.Background(), api.GetDAGSpecRequestObject{
		FileName: dag.FileName(),
	})
	require.NoError(t, err)

	specResp := asGetDAGSpecResp(t, specRespObj)
	require.Len(t, specResp.ValueReferenceNotices, 1)

	notice := specResp.ValueReferenceNotices[0]
	require.NotNil(t, notice.Class)
	require.Equal(t, api.ValueReferenceNoticeClassRuntimeOnly, *notice.Class)
}

// TestListDAGsSortsByLastRunServerSide verifies that sorting the DAG list by
// lastRun happens on the server across every page, not only within the loaded
// rows. The most recently run DAG must come first in descending order.
func TestListDAGsSortsByLastRunServerSide(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	// Create three DAGs and give each a latest run with a distinct start time.
	now := time.Now().UTC()
	names := []string{"sort-lastrun-0", "sort-lastrun-1", "sort-lastrun-2"}
	runTimes := []time.Time{now.Add(-3 * time.Minute), now.Add(-1 * time.Minute), now.Add(-2 * time.Minute)}
	for i, name := range names {
		dag := helper.DAG(t, fmt.Sprintf(`
name: %s
steps:
  - run: echo hi
`, name))
		attempt, err := helper.DAGRunRepository.CreateAttempt(helper.Context, dag.DAG, runTimes[i], fmt.Sprintf("run-%d", i), persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = fmt.Sprintf("run-%d", i)
		status.AttemptID = attempt.ID()
		status.Status = ir.Succeeded
		status.StartedAt = runTimes[i].Format(time.RFC3339)
		require.NoError(t, attempt.Open(helper.Context))
		require.NoError(t, attempt.Write(helper.Context, status))
		require.NoError(t, attempt.Close(helper.Context))
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	// Sort by lastRun descending: the most recently run DAG must come first.
	order := api.ListDAGsParamsOrderDesc
	sortField := api.ListDAGsParamsSortLastRun
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Sort: &sortField, Order: &order},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 3)
	require.Equal(t, "sort-lastrun-1", listResp.Dags[0].Dag.Name)
	require.Equal(t, "sort-lastrun-2", listResp.Dags[1].Dag.Name)
	require.Equal(t, "sort-lastrun-0", listResp.Dags[2].Dag.Name)
}

// TestListDAGsSortsByStatusServerSide verifies that sorting the DAG list by
// status happens on the server. In ascending order the lowest status value
// comes first.
func TestListDAGsSortsByStatusServerSide(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	// Create three DAGs and give each a latest run with a distinct status.
	now := time.Now().UTC()
	names := []string{"sort-status-0", "sort-status-1", "sort-status-2"}
	statuses := []ir.Status{ir.Succeeded, ir.Failed, ir.Running}
	for i, name := range names {
		dag := helper.DAG(t, fmt.Sprintf(`
name: %s
steps:
  - run: echo hi
`, name))
		attempt, err := helper.DAGRunRepository.CreateAttempt(helper.Context, dag.DAG, now, fmt.Sprintf("run-%d", i), persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = fmt.Sprintf("run-%d", i)
		status.AttemptID = attempt.ID()
		status.Status = statuses[i]
		status.StartedAt = now.Format(time.RFC3339)
		// A local Running run with no live process is repaired once its
		// startup grace passes, which a slow runner can reach before the
		// list call. A remote worker's status stands as written.
		status.WorkerID = "worker-1"
		require.NoError(t, attempt.Open(helper.Context))
		require.NoError(t, attempt.Write(helper.Context, status))
		require.NoError(t, attempt.Close(helper.Context))
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	// Sort by status ascending in the rank order: Running, Failed, Succeeded.
	order := api.ListDAGsParamsOrderAsc
	sortField := api.ListDAGsParamsSortStatus
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Sort: &sortField, Order: &order},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 3)
	require.Equal(t, "sort-status-2", listResp.Dags[0].Dag.Name)
	require.Equal(t, "sort-status-1", listResp.Dags[1].Dag.Name)
	require.Equal(t, "sort-status-0", listResp.Dags[2].Dag.Name)
}

// TestListDAGsSortsByLastRunPaginates verifies that the server-side lastRun
// sort paginates with the caller's page and perPage, not the unbounded page
// used to load every DAG for the sort. With perPage 1 and page 2, exactly the
// second most recently run DAG must come back.
func TestListDAGsSortsByLastRunPaginates(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	// Create three DAGs and give each a latest run with a distinct start time.
	now := time.Now().UTC()
	names := []string{"sort-paginate-0", "sort-paginate-1", "sort-paginate-2"}
	runTimes := []time.Time{now.Add(-3 * time.Minute), now.Add(-1 * time.Minute), now.Add(-2 * time.Minute)}
	for i, name := range names {
		dag := helper.DAG(t, fmt.Sprintf(`
name: %s
steps:
  - run: echo hi
`, name))
		attempt, err := helper.DAGRunRepository.CreateAttempt(helper.Context, dag.DAG, runTimes[i], fmt.Sprintf("run-%d", i), persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = fmt.Sprintf("run-%d", i)
		status.AttemptID = attempt.ID()
		status.Status = ir.Succeeded
		status.StartedAt = runTimes[i].Format(time.RFC3339)
		require.NoError(t, attempt.Open(helper.Context))
		require.NoError(t, attempt.Write(helper.Context, status))
		require.NoError(t, attempt.Close(helper.Context))
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	// Sort by lastRun descending, one item per page, ask for page 2. The most
	// recently run DAG is sort-paginate-1, so page 2 must be sort-paginate-2.
	order := api.ListDAGsParamsOrderDesc
	sortField := api.ListDAGsParamsSortLastRun
	page := 2
	perPage := 1
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{
			Sort:    &sortField,
			Order:   &order,
			Page:    &page,
			PerPage: &perPage,
		},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 1)
	require.Equal(t, "sort-paginate-2", listResp.Dags[0].Dag.Name)
	require.Equal(t, 3, listResp.Pagination.TotalRecords)

	// A page past the end returns no DAGs instead of slicing out of range.
	page = 5
	listRespObj, err = apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{
			Sort:    &sortField,
			Order:   &order,
			Page:    &page,
			PerPage: &perPage,
		},
	})
	require.NoError(t, err)
	listResp, ok = listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Empty(t, listResp.Dags)
	require.Equal(t, 3, listResp.Pagination.TotalRecords)
}

// TestListDAGsSortsByStatusNoRunLastDesc verifies that a DAG with no latest run
// sorts last even in descending order, matching the documented behavior.
func TestListDAGsSortsByStatusNoRunLastDesc(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	// Two DAGs with runs (Succeeded and Failed) and one DAG with no run.
	now := time.Now().UTC()
	names := []string{"sort-norun-0", "sort-norun-1", "sort-norun-none"}
	statuses := []ir.Status{ir.Succeeded, ir.Failed, ir.NotStarted}
	for i, name := range names {
		dag := helper.DAG(t, fmt.Sprintf(`
name: %s
steps:
  - run: echo hi
`, name))
		if statuses[i] == ir.NotStarted {
			continue
		}
		attempt, err := helper.DAGRunRepository.CreateAttempt(helper.Context, dag.DAG, now, fmt.Sprintf("run-%d", i), persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := ir.InitialStatus(dag.DAG)
		status.DAGRunID = fmt.Sprintf("run-%d", i)
		status.AttemptID = attempt.ID()
		status.Status = statuses[i]
		status.StartedAt = now.Format(time.RFC3339)
		require.NoError(t, attempt.Open(helper.Context))
		require.NoError(t, attempt.Write(helper.Context, status))
		require.NoError(t, attempt.Close(helper.Context))
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	// Sort by status descending. The no-run DAG must still come last.
	order := api.ListDAGsParamsOrderDesc
	sortField := api.ListDAGsParamsSortStatus
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Sort: &sortField, Order: &order},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 3)
	require.Equal(t, "sort-norun-0", listResp.Dags[0].Dag.Name)
	require.Equal(t, "sort-norun-1", listResp.Dags[1].Dag.Name)
	require.Equal(t, "sort-norun-none", listResp.Dags[2].Dag.Name)
}

// writeLatestRun records a finished run for dag with the given status and
// startedAt string, created at createdAt.
func writeLatestRun(t *testing.T, helper test.Helper, dag *ir.DAG, runID string, status ir.Status, createdAt time.Time, startedAt string) {
	t.Helper()
	attempt, err := helper.DAGRunRepository.CreateAttempt(helper.Context, dag, createdAt, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	st := ir.InitialStatus(dag)
	st.DAGRunID = runID
	st.AttemptID = attempt.ID()
	st.Status = status
	st.StartedAt = startedAt
	require.NoError(t, attempt.Open(helper.Context))
	require.NoError(t, attempt.Write(helper.Context, st))
	require.NoError(t, attempt.Close(helper.Context))
}

// TestListDAGsSortsByLastRunParsesLegacyTime verifies that a run whose start
// time was stored in the legacy "2006-01-02 15:04:05" format sorts by that
// time instead of as "never ran".
func TestListDAGsSortsByLastRunParsesLegacyTime(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())

	now := time.Now().Truncate(time.Second)
	runs := []struct {
		name      string
		createdAt time.Time
		startedAt string
	}{
		{"sort-legacy-old", now.Add(-3 * time.Minute), now.Add(-3 * time.Minute).Format(time.RFC3339)},
		{"sort-legacy-new", now.Add(-1 * time.Minute), now.Add(-1 * time.Minute).In(time.Local).Format("2006-01-02 15:04:05")},
		{"sort-legacy-mid", now.Add(-2 * time.Minute), now.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	for i, run := range runs {
		dag := helper.DAG(t, fmt.Sprintf(`
name: %s
steps:
  - run: echo hi
`, run.name))
		writeLatestRun(t, helper, dag.DAG, fmt.Sprintf("run-%d", i), ir.Succeeded, run.createdAt, run.startedAt)
	}

	apiImpl := localapi.New(
		helper.DAGRepository,
		helper.DAGRunRepository,
		helper.QueueStore,
		helper.ProcRepository,
		helper.DAGRunMgr,
		helper.Config,
		nil,
		helper.ServiceRegistry,
		nil,
		nil,
	)

	order := api.ListDAGsParamsOrderDesc
	sortField := api.ListDAGsParamsSortLastRun
	listRespObj, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Sort: &sortField, Order: &order},
	})
	require.NoError(t, err)
	listResp, ok := listRespObj.(*api.ListDAGs200JSONResponse)
	require.True(t, ok)
	require.Len(t, listResp.Dags, 3)
	require.Equal(t, "sort-legacy-new", listResp.Dags[0].Dag.Name)
	require.Equal(t, "sort-legacy-mid", listResp.Dags[1].Dag.Name)
	require.Equal(t, "sort-legacy-old", listResp.Dags[2].Dag.Name)
}

// TestListDAGsRunSortFallsBackToNameAboveLimit verifies that a status or
// lastRun sort over more matching DAGs than the limit is not rejected: the
// list comes back sorted by name in the requested order, and errors[] says
// why.
func TestListDAGsRunSortFallsBackToNameAboveLimit(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	writePinTestDAGs(t, helper, "run-a", "run-b", "other-c")
	apiImpl, _ := newDAGPinAPI(t, helper, localapi.WithRunSortDAGLimitForTest(2))

	for _, sortField := range []api.ListDAGsParamsSort{api.ListDAGsParamsSortStatus, api.ListDAGsParamsSortLastRun} {
		t.Run(string(sortField), func(t *testing.T) {
			// None of the DAGs has run, so the run sort would list them by
			// name ascending. The fallback lists them by name descending.
			order := api.ListDAGsParamsOrderDesc
			resp, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
				Params: api.ListDAGsParams{Sort: &sortField, Order: &order},
			})
			require.NoError(t, err)
			list, ok := resp.(*api.ListDAGs200JSONResponse)
			require.True(t, ok, "expected 200 response, got %T", resp)
			assert.Equal(t, []string{"run-b", "run-a", "other-c"}, listedFileNames(list.Dags))
			assert.Equal(t, 3, list.Pagination.TotalRecords)
			require.Len(t, list.Errors, 1)
			assert.Contains(t, list.Errors[0], "sorting by "+string(sortField)+" is limited to 2 matching DAGs (found 3)")
		})
	}

	// At the limit the run sort applies: with no runs it lists by name
	// ascending whatever the order, and reports nothing.
	order := api.ListDAGsParamsOrderDesc
	sortField := api.ListDAGsParamsSortStatus
	name := "run-"
	resp, err := apiImpl.ListDAGs(context.Background(), api.ListDAGsRequestObject{
		Params: api.ListDAGsParams{Sort: &sortField, Order: &order, Name: &name},
	})
	require.NoError(t, err)
	list, ok := resp.(*api.ListDAGs200JSONResponse)
	require.True(t, ok, "expected 200 response, got %T", resp)
	assert.Equal(t, []string{"run-a", "run-b"}, listedFileNames(list.Dags))
	assert.Empty(t, list.Errors)
}

const validateScopeSpec = `
name: scope-spec
params:
  - region: eu
consts:
  - image: ${consts.missing}
steps:
  - name: fetch
    id: fetch
    run: echo hi
    outputs:
      - name: body
        type: string
  - name: use
    run: echo ${steps.fetch.outputs.body}
    depends: [fetch]
`

func dagDefinitionValidateScope(t *testing.T, server test.Server) {
	name := "validate_scope"

	var body api.ValidateDAGSpec200JSONResponse
	server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name, Spec: validateScopeSpec,
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	require.True(t, body.Valid)
	require.Empty(t, body.Errors)

	require.Len(t, body.ValueReferenceNotices, 1)
	require.NotNil(t, body.ValueReferenceNotices[0].FieldPath)
	assert.Equal(t, "consts.image", *body.ValueReferenceNotices[0].FieldPath)
	require.Len(t, body.Issues, 1)
	assert.Equal(t, api.ValidationIssueSeverityNotice, body.Issues[0].Severity)
	assert.Equal(t, api.ValidationIssueSourceValueReference, body.Issues[0].Source)

	require.NotNil(t, body.ReferenceScope)
	scope := body.ReferenceScope
	require.Len(t, scope.Params, 1)
	assert.Equal(t, "${params.region}", scope.Params[0].Reference)
	require.NotNil(t, scope.Params[0].DefaultValue)
	assert.Equal(t, "eu", *scope.Params[0].DefaultValue)
	require.Len(t, scope.Steps, 2)
	fetch, use := scope.Steps[0], scope.Steps[1]
	assert.Equal(t, "steps[0]", fetch.StepPath)
	require.NotNil(t, fetch.Id)
	assert.Equal(t, "fetch", *fetch.Id)
	require.Len(t, fetch.Outputs, 1)
	assert.Equal(t, "${steps.fetch.outputs.body}", fetch.Outputs[0].Reference)
	assert.Equal(t, api.ReferenceScopeOutputSourceDeclared, fetch.Outputs[0].Source)
	assert.Equal(t, api.ReferenceScopeStepOutputsKnownStatic, fetch.OutputsKnown)
	assert.Equal(t, []string{"fetch"}, use.Upstream)
}

func dagDefinitionValidateInvalid(t *testing.T, server test.Server) {
	name := "validate_invalid"

	var body api.ValidateDAGSpec200JSONResponse
	server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name,
		Spec: "steps:\n  - name: a\n    run: echo a\n    depends: [missing]\n",
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	require.False(t, body.Valid)
	require.NotEmpty(t, body.Errors)
	var messages []string
	for _, issue := range body.Issues {
		if issue.Severity == api.ValidationIssueSeverityError {
			messages = append(messages, issue.Message)
		}
	}
	assert.Equal(t, body.Errors, messages)
}

func TestValidateIssuesBaseConfig(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte("type: graph\n"), 0600))
	name := "validate_base"

	var body api.ValidateDAGSpec200JSONResponse
	server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name,
		Spec: "steps:\n  - name: build\n    run: echo b\n  - name: test\n    run: echo t\n    depends: [build]\n",
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	require.True(t, body.Valid)
	require.NotNil(t, body.ReferenceScope)
	require.Len(t, body.ReferenceScope.Steps, 2)
	assert.Equal(t, []string{"build"}, body.ReferenceScope.Steps[1].Upstream)
}

// The ssh of a base config runs the commands of a DAG on another host, so the
// sandbox of the DAG is not their default, while an agent on the host keeps
// it.
func TestValidateSandboxDefaultBaseConfig(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte("ssh: {host: example.com, user: deploy}\n"), 0600))
	name := "validate_sandbox_default"

	var body api.ValidateDAGSpec200JSONResponse
	server.Client().Post("/api/v1/dags/validate", api.ValidateDAGSpecJSONRequestBody{
		Name: &name,
		Spec: `sandbox: true
steps:
  - name: build
    run: make
  - name: review
    action: harness.run
    with: {provider: claude, prompt: review}
handler_on:
  init:
    action: harness.run
    with: {provider: claude, prompt: prepare}
  wait:
    run: notify
  exit:
    run: make clean
`,
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	require.NotNil(t, body.Dag)
	require.NotNil(t, body.Dag.Steps)
	defaults := map[string]*bool{}
	for _, step := range *body.Dag.Steps {
		defaults[step.Name] = step.DagSandboxDefault
	}
	handlers := body.Dag.HandlerOn
	require.NotNil(t, handlers)
	for event, step := range map[string]*api.Step{
		"init": handlers.Init,
		"wait": handlers.Wait,
		"exit": handlers.Exit,
	} {
		require.NotNil(t, step, event)
		defaults[event] = step.DagSandboxDefault
	}
	assert.Equal(t, map[string]*bool{
		"build":  new(false),
		"review": new(true),
		"init":   new(true),
		"wait":   new(false),
		"exit":   new(false),
	}, defaults)
}

func dagDefinitionSpecSha256(t *testing.T, server test.Server) {
	spec := "steps:\n  - run: echo hash\n"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sha_get", Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	var body api.GetDAGSpec200JSONResponse
	server.Client().Get("/api/v1/dags/sha_get/spec").
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)

	sum := sha256.Sum256([]byte(body.Spec))
	assert.Equal(t, hex.EncodeToString(sum[:]), body.Sha256)
	assert.Equal(t, spec, body.Spec)
}

func dagDefinitionUpdateSha256(t *testing.T, server test.Server) {
	spec := "steps:\n  - run: echo one\n"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sha_put", Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)
	var got api.GetDAGSpec200JSONResponse
	server.Client().Get("/api/v1/dags/sha_put/spec").
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)

	next := "steps:\n  - run: echo two\n"
	var put api.UpdateDAGSpec200JSONResponse
	server.Client().Put("/api/v1/dags/sha_put/spec", api.UpdateDAGSpecJSONRequestBody{
		Spec: next, ExpectedSha256: &got.Sha256,
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &put)
	sum := sha256.Sum256([]byte(next))
	assert.Equal(t, hex.EncodeToString(sum[:]), put.Sha256)

	// The returned hash lets the client save again without a re-read.
	server.Client().Put("/api/v1/dags/sha_put/spec", api.UpdateDAGSpecJSONRequestBody{
		Spec: spec, ExpectedSha256: &put.Sha256,
	}).ExpectStatus(http.StatusOK).Send(t)
}

func dagDefinitionUpdateConflict(t *testing.T, server test.Server) {
	spec := "steps:\n  - run: echo one\n"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sha_conflict", Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	wrong := strings.Repeat("0", 64)
	var apiErr api.Error
	server.Client().Put("/api/v1/dags/sha_conflict/spec", api.UpdateDAGSpecJSONRequestBody{
		Spec: "steps:\n  - run: echo two\n", ExpectedSha256: &wrong,
	}).ExpectStatus(http.StatusConflict).Send(t).Unmarshal(t, &apiErr)
	assert.Equal(t, api.ErrorCodeConflict, apiErr.Code)
	assert.NotEmpty(t, apiErr.Message)

	var got api.GetDAGSpec200JSONResponse
	server.Client().Get("/api/v1/dags/sha_conflict/spec").
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)
	assert.Equal(t, spec, got.Spec)
}

func dagDefinitionUpdateInvalidYAML(t *testing.T, server test.Server) {
	const name = "invalid_yaml_update"
	const path = "/api/v1/dags/" + name + "/spec"
	original := "steps:\n  - run: echo original\n"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: name, Spec: &original,
	}).ExpectStatus(http.StatusCreated).Send(t)

	var saved api.GetDAGSpec200JSONResponse
	server.Client().Get(path).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &saved)

	for _, tc := range []struct {
		name    string
		spec    string
		sha256  *string
		message string
	}{
		{"Malformed", "steps: [\n", nil, "[1:8] sequence end token ']' not found"},
		{"MalformedWithSHA", "steps: [\n", &saved.Sha256, "[1:8] sequence end token ']' not found"},
		{"Scalar", "just text\n", nil, "string was used where mapping is expected"},
		{"Empty", "", nil, "no DAGs found"},
		{"EmptyWithSHA", "", &saved.Sha256, "no DAGs found"},
		{"CommentOnly", "# only a comment\n", nil, "no DAGs found"},
		{"MistypedName", "name: [1]\nsteps:\n  - run: x\n", nil, "'name' expected type 'string'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body api.Error
			server.Client().Put(path, api.UpdateDAGSpecJSONRequestBody{
				Spec: tc.spec, ExpectedSha256: tc.sha256,
			}).ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &body)
			assert.Equal(t, api.ErrorCodeBadRequest, body.Code)
			assert.Contains(t, body.Message, tc.message)

			var got api.GetDAGSpec200JSONResponse
			server.Client().Get(path).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)
			assert.Equal(t, saved.Spec, got.Spec)
		})
	}
}

// A base config that cannot be read or decoded fails a save with 500, even
// when the submitted spec is broken too. A base config whose errors the
// loader lists fails it with those errors in a 200 answer.
func TestUpdateDAGSpecInvalidBaseConfig(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	const name = "invalid_base_config_update"
	const path = "/api/v1/dags/" + name + "/spec"
	const updated = "steps:\n  - run: echo updated\n"
	original := "steps:\n  - run: echo original\n"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: name, Spec: &original,
	}).ExpectStatus(http.StatusCreated).Send(t)

	type yamlCase struct{ name, yaml string }
	specs := []yamlCase{{"Valid", updated}, {"Malformed", "steps: [\n"}, {"Empty", ""}}
	for _, base := range []yamlCase{{"Malformed", "steps: [\n"}, {"MistypedName", "name: [1]\n"}} {
		t.Run(base.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte(base.yaml), 0600))
			for _, submitted := range specs {
				t.Run(submitted.name, func(t *testing.T) {
					var body api.Error
					server.Client().Put(path, api.UpdateDAGSpecJSONRequestBody{
						Spec: submitted.yaml,
					}).ExpectStatus(http.StatusInternalServerError).Send(t).Unmarshal(t, &body)
					assert.Equal(t, api.ErrorCodeInternalError, body.Code)
				})
			}
		})
	}

	for _, base := range []yamlCase{{"WrongType", "steps: 123\n"}, {"UnknownKey", "not_a_dag_field: true\n"}} {
		t.Run(base.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte(base.yaml), 0600))
			var body api.UpdateDAGSpec200JSONResponse
			server.Client().Put(path, api.UpdateDAGSpecJSONRequestBody{
				Spec: updated,
			}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
			assert.NotEmpty(t, body.Errors)
		})
	}
}

// A run whose attempt exists before its first status is written is not
// absent: 404 would say it was never created, so it answers a server error
// that tells a polling client to retry.
func TestDAGRunDetailsBeforeFirstStatus(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dag := createActivityDAG(t, server, "first_status")
	_, err := server.DAGRunRepository.CreateAttempt(server.Context, dag, time.Now(), "starting", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	server.Client().Get("/api/v1/dags/first_status/dag-runs/starting").
		ExpectStatus(http.StatusInternalServerError).Send(t)
}
