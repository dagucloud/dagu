// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/schema"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	persisttestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

const testConnectTimeout = 5 * time.Second

// sessionRevision is a protocol revision whose clients initialize a session.
const sessionRevision = "2025-11-25"

func TestServerExposesCompactToolSurface(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)

	names := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)

	require.Equal(t, []string{toolChange, toolExecute, toolRead, toolSync}, names)
}

func TestChangeToolRenamesAndDeletesDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, store.Create(ctx, "mcp-original", []byte(`
name: mcp-original
steps:
  - run: echo hello
`)))
	require.NoError(t, store.Create(ctx, "mcp-existing", []byte(`
name: mcp-existing
steps:
  - run: echo existing
`)))
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	api := frontendapi.New(
		store,
		nil,
		nil,
		nil,
		runtime.Manager{},
		cfg,
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
	)
	session := connectTestClient(t, ctx, NewServer(api))

	conflict := callTool(t, ctx, session, toolChange, changeInput{
		Type:    changeTypeRenameDAG,
		Name:    "mcp-original",
		NewName: "mcp-existing",
	})
	require.True(t, conflict.IsError)
	require.Equal(t, changeErrorConflict, structuredMap(t, conflict)["code"])

	// The preview refuses a name reserved for test files, as the API does.
	reserved := callTool(t, ctx, session, toolChange, changeInput{
		Type:    changeTypeRenameDAG,
		Name:    "mcp-original",
		NewName: "mcp-original.test",
	})
	require.True(t, reserved.IsError)
	require.Equal(t, changeErrorInvalidToolInput, structuredMap(t, reserved)["code"])
	require.Equal(t, persis.ValidateNewDAGName("mcp-original.test").Error(), structuredMap(t, reserved)["message"])

	rename := changeInput{
		Type:    changeTypeRenameDAG,
		Name:    "mcp-original",
		NewName: "mcp-renamed",
	}
	preview := callTool(t, ctx, session, toolChange, rename)
	require.False(t, preview.IsError)
	require.Equal(t, false, structuredMap(t, preview)["applied"])
	_, err := store.GetSpec(ctx, rename.Name)
	require.NoError(t, err)
	_, err = store.GetSpec(ctx, rename.NewName)
	require.ErrorIs(t, err, persis.ErrDAGNotFound)

	rename.Mode = changeModeApply
	applied := callTool(t, ctx, session, toolChange, rename)
	require.False(t, applied.IsError)
	require.Equal(t, true, structuredMap(t, applied)["applied"])
	require.Equal(t, dagSpecURI(rename.NewName), structuredMap(t, applied)["newDagUri"])
	require.NotContains(t, structuredMap(t, applied), "dagUri")
	_, err = store.GetSpec(ctx, rename.Name)
	require.ErrorIs(t, err, persis.ErrDAGNotFound)
	spec, err := store.GetSpec(ctx, rename.NewName)
	require.NoError(t, err)
	require.Contains(t, spec, "name: mcp-original")

	remove := changeInput{Type: changeTypeDeleteDAG, Name: rename.NewName}
	preview = callTool(t, ctx, session, toolChange, remove)
	require.False(t, preview.IsError)
	_, err = store.GetSpec(ctx, remove.Name)
	require.NoError(t, err)

	remove.Mode = changeModeApply
	deleted := callTool(t, ctx, session, toolChange, remove)
	require.False(t, deleted.IsError)
	require.Equal(t, true, structuredMap(t, deleted)["applied"])
	require.NotContains(t, structuredMap(t, deleted), "dagUri")
	_, err = store.GetSpec(ctx, remove.Name)
	require.ErrorIs(t, err, persis.ErrDAGNotFound)

	missing := callTool(t, ctx, session, toolChange, remove)
	require.True(t, missing.IsError)
	require.Equal(t, changeErrorResourceNotFound, structuredMap(t, missing)["code"])
}

func TestDAGChangeInputValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		wantField string
	}{
		{
			name:  "rename",
			input: `{"type":"rename_dag","name":"old","newName":"new"}`,
		},
		{
			name:  "delete",
			input: `{"type":"delete_dag","name":"old"}`,
		},
		{
			name:  "set profile",
			input: `{"type":"set_dag_profile","name":"old","profile":"fudosan"}`,
		},
		{
			name:  "clear profile",
			input: `{"type":"clear_dag_profile","name":"old"}`,
		},
		{
			name:      "set profile requires profile",
			input:     `{"type":"set_dag_profile","name":"old"}`,
			wantField: changeFieldProfile,
		},
		{
			name:      "set profile rejects blank profile",
			input:     `{"type":"set_dag_profile","name":"old","profile":" "}`,
			wantField: changeFieldProfile,
		},
		{
			name:      "clear profile rejects profile",
			input:     `{"type":"clear_dag_profile","name":"old","profile":"fudosan"}`,
			wantField: changeFieldProfile,
		},
		{
			name:      "set profile rejects spec",
			input:     `{"type":"set_dag_profile","name":"old","profile":"fudosan","spec":"steps: []"}`,
			wantField: changeFieldSpec,
		},
		{
			name:      "rename requires destination",
			input:     `{"type":"rename_dag","name":"old"}`,
			wantField: changeFieldNewName,
		},
		{
			name:      "rename rejects blank destination",
			input:     `{"type":"rename_dag","name":"old","newName":" "}`,
			wantField: changeFieldNewName,
		},
		{
			name:      "rename requires different destination",
			input:     `{"type":"rename_dag","name":"old","newName":"old"}`,
			wantField: changeFieldNewName,
		},
		{
			name:      "rename validates destination",
			input:     `{"type":"rename_dag","name":"old","newName":"bad name"}`,
			wantField: changeFieldNewName,
		},
		{
			name:      "rename reserves the test suffix",
			input:     `{"type":"rename_dag","name":"old","newName":"old.test"}`,
			wantField: changeFieldNewName,
		},
		{
			name:      "upsert reserves the test suffix",
			input:     `{"type":"upsert_dag","name":"new.test","spec":"steps: []"}`,
			wantField: changeFieldName,
		},
		{
			name:      "delete rejects spec",
			input:     `{"type":"delete_dag","name":"old","spec":"steps: []"}`,
			wantField: changeFieldSpec,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input, changeErr := parseChangeToolInput(json.RawMessage(test.input), false)
			if test.wantField == "" {
				require.Nil(t, changeErr)
				require.Equal(t, changeModePreview, input.Mode)
				return
			}
			require.NotNil(t, changeErr)
			require.Equal(t, changeErrorInvalidToolInput, changeErr.Code)
			require.Equal(t, test.wantField, changeErr.Field)
		})
	}
}

func TestDAGProfileChanges(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, dagStore.Create(ctx, "profile-dag", []byte("name: profile-dag\nsteps: []\n")))
	backend := persisttestutil.NewMemoryBackend()
	settingsStore, err := persiststore.NewDAGSettingsStore(backend.Collection(persis.CollectionDAGSettings))
	require.NoError(t, err)
	profileStore, err := persiststore.NewProfileStore(backend.Collection(persis.CollectionProfiles))
	require.NoError(t, err)
	runtimeProfile, err := profile.New(profile.CreateInput{Name: "fudosan"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, runtimeProfile))

	api := frontendapi.New(
		dagStore,
		nil,
		nil,
		nil,
		runtime.Manager{},
		&config.Config{},
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
		frontendapi.WithDAGSettingsStore(settingsStore),
		frontendapi.WithProfileStore(profileStore),
	)
	session := connectTestClient(t, ctx, NewServer(api))
	missing := callTool(t, ctx, session, toolChange, changeInput{
		Type:    changeTypeSetDAGProfile,
		Name:    "profile-dag",
		Profile: "missing",
	})
	require.True(t, missing.IsError)
	require.Equal(t, changeErrorResourceNotFound, structuredMap(t, missing)["code"])

	set := changeInput{
		Type:    changeTypeSetDAGProfile,
		Name:    "profile-dag",
		Profile: "fudosan",
	}
	preview := callTool(t, ctx, session, toolChange, set)
	require.False(t, preview.IsError)
	require.Equal(t, false, structuredMap(t, preview)["applied"])
	_, err = settingsStore.Get(ctx, set.Name)
	require.ErrorIs(t, err, dagsettings.ErrNotFound)

	set.Mode = changeModeApply
	applied := callTool(t, ctx, session, toolChange, set)
	require.False(t, applied.IsError)
	require.Equal(t, true, structuredMap(t, applied)["applied"])
	settings, err := settingsStore.Get(ctx, set.Name)
	require.NoError(t, err)
	require.Equal(t, set.Profile, settings.Profile)

	read := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGProfile, Name: set.Name})
	require.False(t, read.IsError)
	data, ok := structuredMap(t, read)["data"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, map[string]any{
		"dagName":           set.Name,
		"configuredProfile": set.Profile,
		"effectiveProfile":  set.Profile,
		"source":            "dag",
	}, data)

	clear := changeInput{Type: changeTypeClearDAGProfile, Name: set.Name}
	preview = callTool(t, ctx, session, toolChange, clear)
	require.False(t, preview.IsError)
	settings, err = settingsStore.Get(ctx, set.Name)
	require.NoError(t, err)
	require.Equal(t, set.Profile, settings.Profile)

	clear.Mode = changeModeApply
	applied = callTool(t, ctx, session, toolChange, clear)
	require.False(t, applied.IsError)
	_, err = settingsStore.Get(ctx, set.Name)
	require.ErrorIs(t, err, dagsettings.ErrNotFound)

	read = callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGProfile, Name: set.Name})
	require.False(t, read.IsError)
	data, ok = structuredMap(t, read)["data"].(map[string]any)
	require.True(t, ok)
	require.Nil(t, data["configuredProfile"])
	require.Nil(t, data["effectiveProfile"])
	require.Equal(t, "none", data["source"])
}

func TestReadDAGProfileUsesWorkspaceDefault(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, dagStore.Create(ctx, "workspace-dag", []byte("name: workspace-dag\nlabels: [workspace=ops]\nsteps: []\n")))
	backend := persisttestutil.NewMemoryBackend()
	settingsStore, err := persiststore.NewDAGSettingsStore(backend.Collection(persis.CollectionDAGSettings))
	require.NoError(t, err)
	profileStore, err := persiststore.NewProfileStore(backend.Collection(persis.CollectionProfiles))
	require.NoError(t, err)
	runtimeProfile, err := profile.New(profile.CreateInput{Name: "fudosan"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, runtimeProfile))
	ref, err := profile.WorkspaceInheritedRef("ops")
	require.NoError(t, err)
	defaults, err := profile.NewInherited(ref, profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	defaults.DefaultProfile = runtimeProfile.Name
	require.NoError(t, profileStore.Create(ctx, defaults))

	api := frontendapi.New(
		dagStore,
		nil,
		nil,
		nil,
		runtime.Manager{},
		&config.Config{},
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
		frontendapi.WithDAGSettingsStore(settingsStore),
		frontendapi.WithProfileStore(profileStore),
	)
	session := connectTestClient(t, ctx, NewServer(api))

	result := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGProfile, Name: "workspace-dag"})
	require.False(t, result.IsError)
	data, ok := structuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "workspace-dag", data["dagName"])
	require.Nil(t, data["configuredProfile"])
	require.Equal(t, "fudosan", data["effectiveProfile"])
	require.Equal(t, "workspace", data["source"])
}

// A DAG name cannot address another file of the DAG directory, such as the base
// config that v2 kept there for a workspace.
func TestDAGNameCannotAddressOtherFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagsDir := t.TempDir()
	dagStore := testutil.NewFileDAGRepository(dagsDir, filedag.WithSkipExamples(true))
	require.NoError(t, os.MkdirAll(filepath.Join(dagsDir, "workspaces", "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "workspaces", "ops", "base.yaml"), []byte("env:\n  - PASSWORD: hunter2\n"), 0o600))
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	api := frontendapi.New(dagStore, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil, withDefaultNamespace(t))
	session := connectTestClient(t, ctx, NewServer(api))

	const name = "workspaces/ops/base.yaml"
	uri := "dagu://dags/workspaces%2Fops%2Fbase.yaml/spec"
	for label, result := range map[string]*mcpsdk.CallToolResult{
		"dag":      callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAG, Name: name}),
		"dag_spec": callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGSpec, Name: name}),
		"uri":      callTool(t, ctx, session, toolRead, readInput{URI: uri}),
		"start":    callTool(t, ctx, session, toolExecute, map[string]any{"action": executeActionStart, "name": name}),
		"enqueue":  callTool(t, ctx, session, toolExecute, map[string]any{"action": executeActionEnqueue, "name": name}),
	} {
		require.True(t, result.IsError, label)
		output, err := json.Marshal(result)
		require.NoError(t, err)
		require.Contains(t, string(output), "Invalid DAG name", label)
	}

	_, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
	require.ErrorContains(t, err, "not found")
}

func TestProfileScopedScheduleWarning(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	api := frontendapi.New(dagStore, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	result := callTool(t, ctx, session, toolChange, changeInput{
		Type: changeTypeUpsertDAG,
		Name: "scheduled-dag",
		Spec: `schedule:
  stop:
    - expression: "15 * * * *"
      profile: zeta
  restart:
    - expression: "45 * * * *"
      profile: alpha
steps:
  - run: echo ok
`,
	})
	require.False(t, result.IsError)
	warnings, ok := structuredMap(t, result)["warnings"].([]any)
	require.True(t, ok)
	require.Equal(t, []any{map[string]any{
		"code":     "profile_scoped_schedule_requires_default",
		"profiles": []any{"alpha", "zeta"},
		"message":  "Profile-scoped schedules require a matching effective DAG default profile.",
	}}, warnings)

	result = callTool(t, ctx, session, toolChange, changeInput{
		Type: changeTypeUpsertDAG,
		Name: "scheduled-dag",
		Spec: "schedule: [\"0 * * * *\"]\nsteps:\n  - run: echo ok\n",
	})
	require.False(t, result.IsError)
	require.NotContains(t, structuredMap(t, result), "warnings")
}

// A client that shows only the text of a result must see the warnings too.
func TestChangeToolReturnsWarnings(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	api := frontendapi.New(dagStore, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	// ${env.UNSET} can have a value in a run, so it is no warning.
	const dagSpec = `max_active_runs: 3
steps:
  - id: fetch
    command: echo ${env.UNSET}
  - id: report
    run: echo ${steps.fetched.outputs.total}
`
	const (
		dagWarning       = "max_active_runs=3 is deprecated for local queues and will be ignored. Use a global queue with 'queue:' field for concurrency control."
		syntaxWarning    = `Step "fetch": command is deprecated. Use run.`
		referenceWarning = "${steps.fetched.outputs.total} was left unchanged because the referenced step id does not exist when steps[1].run was evaluated."
	)
	for _, mode := range []string{changeModePreview, changeModeApply} {
		result := callTool(t, ctx, session, toolChange, changeInput{Mode: mode, Name: "warned", Spec: dagSpec})
		require.False(t, result.IsError)
		output := structuredMap(t, result)
		require.Equal(t, true, output["valid"])
		require.Equal(t, mode == changeModeApply, output["applied"])
		warnings, ok := output["warnings"].([]any)
		require.True(t, ok)
		require.ElementsMatch(t, []any{
			map[string]any{"code": "warning", "message": dagWarning},
			map[string]any{"code": "deprecated_syntax", "message": syntaxWarning},
			map[string]any{"code": "unknown_step_id", "message": referenceWarning},
		}, warnings)

		text, ok := result.Content[0].(*mcpsdk.TextContent)
		require.True(t, ok)
		for _, warning := range []string{dagWarning, syntaxWarning, referenceWarning} {
			require.Contains(t, text.Text, "\n- "+warning)
		}
	}
}

// The authoring reference is where a client learns which actions exist, so a
// new builtin action needs a line in it.
func TestAuthoringReferenceListsActions(t *testing.T) {
	t.Parallel()

	var dagSchema struct {
		Definitions struct {
			ActionName struct {
				AnyOf []struct {
					Enum []string `json:"enum"`
				} `json:"anyOf"`
			} `json:"actionName"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(schema.DAGSchemaJSON, &dagSchema))
	require.NotEmpty(t, dagSchema.Definitions.ActionName.AnyOf)
	actions := dagSchema.Definitions.ActionName.AnyOf[0].Enum
	require.NotEmpty(t, actions)

	authoring, ok := referenceByTopic("authoring")
	require.True(t, ok)
	missing := slices.DeleteFunc(slices.Clone(actions), func(action string) bool {
		return strings.Contains(authoring.text, "\n- "+action+": ")
	})
	require.Empty(t, missing)
}

func TestRetryRequiresStepNameForIncludeDownstream(t *testing.T) {
	t.Parallel()

	_, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"retry","name":"example","dagRunId":"run-1","includeDownstream":true}`,
	), false)
	require.NotNil(t, executeErr)
	require.Equal(t, executeErrorInvalidToolInput, executeErr.Code)
	require.Equal(t, executeFieldStepName, executeErr.Field)

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"retry","name":"example","dagRunId":"run-1","stepName":"build","includeDownstream":true}`,
	), false)
	require.Nil(t, executeErr)
	require.True(t, input.IncludeDownstream)

	svc := &Service{}
	_, err := svc.retryDAGRun(context.Background(), executeInput{
		Name:              "example",
		DAGRunID:          "run-1",
		IncludeDownstream: true,
	})
	require.EqualError(t, err, "includeDownstream requires stepName")
}

func TestChildRetryInput(t *testing.T) {
	t.Parallel()

	input, err := parseExecuteToolInput(json.RawMessage(
		`{"action":"retry","name":"example","dagRunId":"root","subDAGRunId":"leaf","stepName":"build","includeDownstream":true,"dryRun":true}`,
	), false)
	require.Nil(t, err)
	require.Equal(t, "leaf", input.SubDAGRunID)
	require.Equal(t, "build", input.StepName)
	require.True(t, input.IncludeDownstream)

	for _, tt := range []struct{ args, field string }{
		{`"action":"retry","subDAGRunId":"leaf"`, executeFieldStepName},
		{`"action":"retry","subDAGRunId":"invalid/child","stepName":"build"`, executeFieldSubDAGRunID},
		{`"action":"retry","dryRun":true`, executeFieldStepName},
		{`"action":"retry","attemptId":"a","stepName":"build"`, executeFieldAttemptID},
		{`"action":"retry","expectedIteration":0,"stepName":"build"`, executeFieldExpectedIteration},
		{`"action":"end_chat","expectedIteration":0,"stepName":"build"`, executeFieldExpectedIteration},
		{`"action":"approve","expectedIteration":"0","stepName":"build"`, executeFieldExpectedIteration},
		{`"action":"stop","failureId":"failed"`, executeFieldFailureID},
		{`"action":"retry","failureId":"failed"`, executeFieldStepName},
		{`"action":"retry","stepName":"build","dryRun":true,"wait":true`, executeFieldWait},
		{`"action":"stop","subDAGRunId":"leaf"`, executeFieldSubDAGRunID},
		{`"action":"stop","dryRun":true`, executeFieldDryRun},
	} {
		_, err := parseExecuteToolInput(json.RawMessage(`{"name":"example","dagRunId":"root",`+tt.args+`}`), false)
		require.NotNil(t, err, tt.args)
		require.Equal(t, tt.field, err.Field, tt.args)
	}

	// Null and empty fields are absent, whatever the action.
	for _, args := range []string{
		`"action":"retry","attemptId":null,"failureId":"","bypassPreconditions":null`,
		`"action":"approve","stepName":"gate","attemptId":null`,
		`"action":"stop","attemptId":""`,
	} {
		_, err := parseExecuteToolInput(json.RawMessage(`{"name":"example","dagRunId":"root",`+args+`}`), false)
		require.Nil(t, err, args)
	}
}

type retryDispatchRecorder struct {
	coordinator.Client
	tasks []*dispatch.DispatchTask
}

func (r *retryDispatchRecorder) Dispatch(_ context.Context, req dispatch.DispatchRequest) error {
	r.tasks = append(r.tasks, req.Task)
	return nil
}

type slowRunLookup struct{ testutil.DAGRunStoreStub }

func (slowRunLookup) FindAttempt(ctx context.Context, _ ir.DAGRunRef) (dagrun.Attempt, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRetryWaitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := persis.NewDAGRunRepository(slowRunLookup{}, nil, persis.DAGRunRepositoryOptions{})
		cfg := &config.Config{}
		svc := &Service{api: frontendapi.New(nil, repo, nil, nil, runtime.NewManager(repo, nil, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)}
		out := map[string]any{}
		start := time.Now()
		message := svc.waitForRun(t.Context(), executeInput{Action: executeActionRetry, Name: "root", WaitTimeoutSeconds: 1}, "run", out, replacedStatus{})
		require.Equal(t, time.Second, time.Since(start))
		require.Contains(t, message, "within 1s")
		require.Equal(t, false, out["completed"])
		require.NotContains(t, out, "waitError")
	})
}

// A retry with wait reports only the attempt that the retry started, not the
// attempt that ended before it.
func TestRetryWaitIgnoresPreviousAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixture := newDecisionFixture(t)
	fixture.svc.watchPollInterval = 5 * time.Millisecond
	attempt, err := fixture.runs.FindAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
	require.NoError(t, err)
	dag, err := attempt.ReadDAG(ctx)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	status.Status = ir.Failed
	status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, *status))
	require.NoError(t, attempt.Close(ctx))

	input := executeInput{Action: executeActionRetry, Name: decisionDAGName, DAGRunID: decisionDAGRunID, WaitTimeoutSeconds: 10}
	replaced, err := fixture.svc.readReplacedStatus(ctx, input)
	require.NoError(t, err)
	output := map[string]any{}
	done := make(chan string, 1)
	go func() { done <- fixture.svc.waitForRun(ctx, input, decisionDAGRunID, output, replaced) }()
	select {
	case message := <-done:
		require.Fail(t, "the wait ended on the attempt before the retry", message)
	case <-time.After(100 * time.Millisecond):
	}

	retried, err := fixture.runs.CreateAttempt(ctx, dag, time.Now(), decisionDAGRunID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	select {
	case message := <-done:
		require.Fail(t, "the wait ended before the new attempt had status", message)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, retried.Open(ctx))
	newStatus := *status
	newStatus.AttemptID = retried.ID()
	newStatus.Status = ir.Succeeded
	newStatus.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	require.NoError(t, retried.Write(ctx, newStatus))
	require.NoError(t, retried.Close(ctx))

	require.Contains(t, <-done, "finished with status")
	require.Equal(t, true, output["completed"])
	require.EqualValues(t, ir.Succeeded, output["status"])
	run, ok := output["run"].(map[string]any)
	require.True(t, ok, output)
	require.Equal(t, retried.ID(), run["attemptId"])
}

// A retry can run in the attempt it replaces: a step retried inside a running
// run, or a queued retry that a worker takes. The wait ends once that attempt
// finishes.
func TestRetryWaitInReplacedAttempt(t *testing.T) {
	t.Parallel()

	for name, before := range map[string]ir.Status{"StepInRunningRun": ir.Running, "QueuedOnWorker": ir.Failed} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			fixture := newDecisionFixture(t)
			fixture.svc.watchPollInterval = 5 * time.Millisecond
			attempt, err := fixture.runs.FindAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
			require.NoError(t, err)
			status, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			require.NoError(t, attempt.Open(ctx))
			t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
			// A run on a worker needs no process here.
			status.WorkerID = "worker-1"
			status.Status, status.FinishedAt = before, ""
			if before.IsTerminal() {
				status.FinishedAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			}
			require.NoError(t, attempt.Write(ctx, *status))

			input := executeInput{Action: executeActionRetry, Name: decisionDAGName, DAGRunID: decisionDAGRunID, WaitTimeoutSeconds: 5}
			replaced, err := fixture.svc.readReplacedStatus(ctx, input)
			require.NoError(t, err)
			output := map[string]any{}
			done := make(chan string, 1)
			go func() { done <- fixture.svc.waitForRun(ctx, input, decisionDAGRunID, output, replaced) }()
			select {
			case message := <-done:
				require.Fail(t, "the wait ended before the retry", message)
			case <-time.After(100 * time.Millisecond):
			}

			status.Status = ir.Succeeded
			status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			require.NoError(t, attempt.Write(ctx, *status))
			require.Contains(t, <-done, "finished with status")
			require.Equal(t, true, output["completed"])
			run, ok := output["run"].(map[string]any)
			require.True(t, ok, output)
			require.Equal(t, fixture.attemptID, run["attemptId"])
		})
	}
}

func TestNestedChildRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("workflow", "root-run")
	childID := func(parent ir.DAGRunRef, step, name, item string) string {
		env := runtime.WithEnv(ctx, runtime.Env{Context: runtime.Context{DAGRunID: parent.ID}, Step: ir.Step{Name: step}})
		return runtime.GenerateSubDAGRunIDForTarget(env, name, item, false)
	}
	middle := ir.NewDAGRunRef("middle", childID(root, "outer", "middle", "target"))
	leaf := ir.NewDAGRunRef("leaf", childID(middle, "inner", "leaf", "target"))
	middleSibling := childID(root, "outer", "middle", "sibling")
	leafSibling := childID(middle, "inner", "leaf", "sibling")

	save := func(run, parent ir.DAGRunRef, nodes ...*ir.Node) dagrun.Attempt {
		t.Helper()
		dag := &ir.DAG{Name: run.Name, YamlData: []byte("name: " + run.Name)}
		switch run {
		case root:
			dag.LocalDAGs = map[string]*ir.DAG{middle.Name: {Name: middle.Name, YamlData: []byte("name: " + middle.Name)}}
		case middle:
			dag.LocalDAGs = map[string]*ir.DAG{leaf.Name: {Name: leaf.Name, YamlData: []byte("name: " + leaf.Name)}}
		}
		for _, n := range nodes {
			dag.Steps = append(dag.Steps, n.Step)
		}
		opts := persis.DAGRunCreateAttemptOptions{}
		if !parent.Zero() {
			opts.RootDAGRun = root
		} else {
			dag.WorkerSelector = map[string]string{"region": "test"}
		}
		attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), run.ID, opts)
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: run.Name, DAGRunID: run.ID, Root: root, Parent: parent,
			Labels:    []string{"workspace=" + run.Name},
			AttemptID: attempt.ID(), Status: ir.Failed, Nodes: nodes,
			OnSuccess: &ir.Node{Step: ir.Step{Name: "onSuccess"}, Status: ir.NodeSucceeded},
		}))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	step := func(name string, deps ...string) *ir.Node {
		return &ir.Node{Step: ir.Step{Name: name, Depends: deps}, Status: ir.NodeSucceeded}
	}
	fanout := func(name string, target ir.DAGRunRef, sibling string) *ir.Node {
		return &ir.Node{
			Step:    ir.Step{Name: name, SubDAG: &ir.SubDAG{Name: target.Name}, Parallel: &ir.ParallelConfig{Variable: "sibling,target"}},
			Status:  ir.NodeFailed,
			SubRuns: []ir.SubDAGRun{{DAGRunID: sibling, DAGName: target.Name, Params: "sibling"}, {DAGRunID: target.ID, DAGName: target.Name, Params: "target"}},
		}
	}

	pending := step("root-pending", "outer")
	pending.Status = ir.NodeNotStarted
	repeated := ir.NewDAGRunRef("leaf", "repeated-leaf")
	repeat := &ir.Node{
		Step:            ir.Step{Name: "repeat", SubDAG: &ir.SubDAG{Name: repeated.Name}},
		Status:          ir.NodeSucceeded,
		SubRunsRepeated: []ir.SubDAGRun{{DAGRunID: repeated.ID, DAGName: repeated.Name}},
	}
	rootAttempt := save(root, ir.DAGRunRef{}, fanout("outer", middle, middleSibling), step("root-join", "outer"), pending, repeat)
	middleAttempt := save(middle, root, fanout("inner", leaf, leafSibling), step("middle-join", "inner"))
	leafAttempt := save(leaf, middle, step("build"), step("independent"), step("publish", "build", "independent"), step("notify", "publish"))
	save(repeated, root, step("build"))
	save(ir.NewDAGRunRef("leaf", "unrelated-leaf"), middle, step("build"))
	save(ir.NewDAGRunRef("leaf", "orphan-leaf"), ir.NewDAGRunRef("middle", "missing-middle"), step("build"))
	attempts := []dagrun.Attempt{rootAttempt, middleAttempt, leafAttempt}
	previous := make([]*ir.DAGRunStatus, len(attempts))
	for i, attempt := range attempts {
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		previous[i] = status
	}
	dispatches := &retryDispatchRecorder{}
	newAPI := func(allow bool) *frontendapi.API {
		cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: allow}}}
		return frontendapi.New(nil, repo, nil, nil, runtime.NewManager(repo, nil, cfg), cfg, dispatches, nil, prometheus.NewRegistry(), nil)
	}
	allowed := &Service{api: newAPI(true)}
	session := connectTestClient(t, ctx, NewServer(allowed.api))
	args := map[string]any{
		"action": "retry", "name": root.Name, "dagRunId": root.ID, "subDAGRunId": leaf.ID,
		"stepName": "build", "includeDownstream": true, "dryRun": true,
	}
	result := callTool(t, ctx, session, toolExecute, args)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	out := structuredMap(t, result)
	require.Equal(t, true, out["dryRun"])
	require.Equal(t, leaf.ID, out["subDAGRunId"])
	levels := out["retryPlan"].([]any)
	require.Len(t, levels, 3)
	require.Equal(t, []any{"root-pending"}, levels[0].(map[string]any)["pendingSteps"])
	for i, want := range []struct {
		runID                    string
		rerun, preserved, reused []any
	}{
		{root.ID, []any{"outer"}, []any{"root-join", "repeat"}, []any{middleSibling}},
		{middle.ID, []any{"inner"}, []any{"middle-join"}, []any{leafSibling}},
		{leaf.ID, []any{"build", "publish", "notify"}, []any{"independent"}, []any{}},
	} {
		level := levels[i].(map[string]any)
		require.Equal(t, want.runID, level["dagRunId"])
		require.Equal(t, want.rerun, level["rerunSteps"])
		require.Equal(t, want.preserved, level["preservedSteps"])
		require.Equal(t, want.reused, level["reusedSubDAGRunIds"])
	}

	stepOnly := maps.Clone(args)
	stepOnly["includeDownstream"] = false
	result = callTool(t, ctx, session, toolExecute, stepOnly)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	levels = structuredMap(t, result)["retryPlan"].([]any)
	require.Equal(t, []any{"build"}, levels[2].(map[string]any)["rerunSteps"])
	require.Equal(t, []any{"independent", "publish", "notify"}, levels[2].(map[string]any)["preservedSteps"])

	missingChild := maps.Clone(args)
	missingChild["subDAGRunId"] = "not-a-child"
	missingStep := maps.Clone(args)
	missingStep["stepName"] = "not-a-step"
	unrelatedChild := maps.Clone(args)
	unrelatedChild["subDAGRunId"] = "unrelated-leaf"
	rootMissingStep := maps.Clone(missingStep)
	delete(rootMissingStep, "subDAGRunId")
	handlerStep := maps.Clone(args)
	handlerStep["stepName"] = "onSuccess"
	orphanedChild := maps.Clone(args)
	orphanedChild["subDAGRunId"] = "orphan-leaf"
	repeatedChild := maps.Clone(args)
	repeatedChild["subDAGRunId"] = repeated.ID
	for _, invalid := range []struct {
		input map[string]any
		code  string
	}{
		{missingChild, executeErrorResourceNotFound},
		{missingStep, executeErrorResourceNotFound},
		{unrelatedChild, executeErrorConflict},
		{rootMissingStep, executeErrorResourceNotFound},
		{handlerStep, executeErrorResourceNotFound},
		{orphanedChild, executeErrorConflict},
		{repeatedChild, executeErrorConflict},
	} {
		for _, preview := range []bool{true, false} {
			invalid.input["dryRun"] = preview
			result := callTool(t, ctx, session, toolExecute, invalid.input)
			require.True(t, result.IsError, "invalid request dispatched: %v", invalid.input)
			require.Equal(t, invalid.code, structuredMap(t, result)["code"], "%v", invalid.input)
			require.Empty(t, dispatches.tasks)
		}
	}
	denied := connectTestClient(t, ctx, NewServer(newAPI(false)))
	viewer := auth.WithUser(ctx, &auth.User{Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud})
	staleRetry := maps.Clone(args)
	delete(staleRetry, "dryRun")
	staleRetry["failureId"] = ir.FailureID(leafAttempt.ID(), 0)
	for _, target := range []*mcpsdk.ClientSession{denied, session} {
		result := callTool(t, ctx, target, toolExecute, staleRetry)
		require.True(t, result.IsError)
		want := executeErrorConflict
		if target == denied {
			want = executeErrorUnauthorized
		}
		require.Equal(t, want, structuredMap(t, result)["code"])
		require.Empty(t, dispatches.tasks)
	}
	for _, preview := range []bool{true, false} {
		args["dryRun"] = preview
		result := callTool(t, ctx, denied, toolExecute, args)
		require.True(t, result.IsError)
		require.Equal(t, executeErrorUnauthorized, structuredMap(t, result)["code"])

		raw, err := json.Marshal(args)
		require.NoError(t, err)
		for _, caller := range []context.Context{
			viewer,
			auth.WithUser(ctx, &auth.User{
				Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
				WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
					{Workspace: root.Name, Role: auth.RoleOperator},
					{Workspace: leaf.Name, Role: auth.RoleOperator},
				}},
			}),
			auth.WithUser(ctx, &auth.User{
				Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
				WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
					{Workspace: root.Name, Role: auth.RoleOperator},
					{Workspace: middle.Name, Role: auth.RoleOperator},
					{Workspace: leaf.Name, Role: auth.RoleViewer},
				}},
			}),
		} {
			result, err = allowed.executeTool(caller, &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{Name: toolExecute, Arguments: raw}})
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Equal(t, executeErrorUnauthorized, structuredMap(t, result)["code"])
			require.NotContains(t, structuredMap(t, result), "retryPlan")
		}
	}
	require.Empty(t, dispatches.tasks)
	for i, ref := range []ir.DAGRunRef{root, middle, leaf} {
		var latest dagrun.Attempt
		var err error
		if ref == root {
			latest, err = repo.FindAttempt(ctx, root)
		} else {
			latest, err = repo.FindSubAttempt(ctx, root, ref.ID)
		}
		require.NoError(t, err)
		require.Equal(t, attempts[i].ID(), latest.ID())
		status, err := latest.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, previous[i], status)
	}

	delete(args, "dryRun")
	result = callTool(t, ctx, session, toolExecute, args)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	require.Len(t, dispatches.tasks, 1)
	require.Equal(t, leaf.ID, structuredMap(t, result)["subDAGRunId"])
	task := dispatches.tasks[0]
	require.True(t, task.IncludeDownstream)
	require.Equal(t, "outer", task.Step)
	path, err := dagrun.ParseRetryPath(task.RetryPath)
	require.NoError(t, err)
	require.Equal(t, dagrun.RetryPath{
		Step: "build", Hops: []dagrun.RetryHop{{Step: "outer", RunID: middle.ID}, {Step: "inner", RunID: leaf.ID}},
	}, path)

	args["dagRunId"] = "latest"
	result = callTool(t, ctx, session, toolExecute, args)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	submitted := structuredMap(t, result)
	require.Equal(t, root.ID, submitted["dagRunId"])
	require.Equal(t, runURI(root.Name, root.ID), submitted["runUri"])
	require.Equal(t, runLogsURI(root.Name, root.ID), submitted["logsUri"])
	require.Len(t, dispatches.tasks, 2)
	require.Equal(t, task.RetryPath, dispatches.tasks[1].RetryPath)

	// The original whole-run retry contract still dispatches without a path.
	result = callTool(t, ctx, session, toolExecute, map[string]any{"action": "retry", "name": root.Name, "dagRunId": "latest"})
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	submitted = structuredMap(t, result)
	require.Equal(t, root.ID, submitted["dagRunId"])
	require.Equal(t, runURI(root.Name, root.ID), submitted["runUri"])
	require.Equal(t, runLogsURI(root.Name, root.ID), submitted["logsUri"])
	require.Len(t, dispatches.tasks, 3)
	require.Empty(t, dispatches.tasks[2].RetryPath)
	require.Empty(t, dispatches.tasks[2].Step)
}

// An external child definition resolved by a worker is outside the local
// server's preview authority, even when both saved attempts are readable.
func TestPreviewExternalWorkerChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	ref := ir.NewDAGRunRef("parent", "root-run")
	call := ir.Step{Name: "invoke", SubDAG: &ir.SubDAG{Name: "child"}}
	parent := &ir.DAG{Name: ref.Name, Steps: []ir.Step{call}, WorkerSelector: map[string]string{"region": "test"}}
	child := &ir.DAG{Name: "child", YamlData: []byte("name: child"), Steps: []ir.Step{{Name: "work"}}}
	for _, dag := range []*ir.DAG{parent, child} {
		runID := ref.ID
		var parentRef ir.DAGRunRef
		nodes := ir.NewNodesFromSteps(dag.Steps)
		if dag == child {
			runID, parentRef = "child-run", ref
		} else {
			nodes[0].SubRuns = []ir.SubDAGRun{{DAGRunID: "child-run", DAGName: child.Name}}
		}
		attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{RootDAGRun: parentRef})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: runID, Root: ref, Parent: parentRef, AttemptID: attempt.ID(), Status: ir.Succeeded, Nodes: nodes,
		}))
		require.NoError(t, attempt.Close(ctx))
	}
	recorder := &retryDispatchRecorder{}
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	api := frontendapi.New(nil, repo, nil, nil, runtime.NewManager(repo, nil, cfg), cfg, recorder, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))
	result := callTool(t, ctx, session, toolExecute, map[string]any{
		"action": "retry", "name": parent.Name, "dagRunId": ref.ID, "subDAGRunId": "child-run", "stepName": "work", "dryRun": true,
	})
	require.True(t, result.IsError)
	out := structuredMap(t, result)
	require.Equal(t, executeErrorConflict, out["code"])
	require.Contains(t, out["message"], "worker resolves this external child definition")
	require.Empty(t, recorder.tasks)
}

func TestBuildRetryPreview(t *testing.T) {
	t.Parallel()
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("nested_%t", nested), func(t *testing.T) {
			ctx := t.Context()
			repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
			build := &ir.DAG{Name: "build", Type: ir.TypeBuild, YamlData: []byte("name: build"),
				Steps: []ir.Step{{Name: "work"}, {Name: "publish", Depends: []string{"work"}}}}
			rootRef := ir.NewDAGRunRef(build.Name, "root")
			write := func(dag *ir.DAG, runID string, parent ir.DAGRunRef, nodes []*ir.Node) {
				t.Helper()
				opts := persis.DAGRunCreateAttemptOptions{}
				if !parent.Zero() {
					opts.RootDAGRun = rootRef
				}
				attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), runID, opts)
				require.NoError(t, err)
				require.NoError(t, attempt.Open(ctx))
				require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
					Name: dag.Name, DAGRunID: runID, Root: rootRef, Parent: parent, AttemptID: attempt.ID(),
					Status: ir.Succeeded, Nodes: nodes,
				}))
				require.NoError(t, attempt.Close(ctx))
			}
			args := map[string]any{"action": "retry", "dagRunId": rootRef.ID, "stepName": "work", "dryRun": true}
			if nested {
				rootRef.Name = "parent"
				call := ir.Step{Name: "invoke", SubDAG: &ir.SubDAG{Name: build.Name}}
				root := &ir.DAG{Name: rootRef.Name, Steps: []ir.Step{call}, LocalDAGs: map[string]*ir.DAG{build.Name: build}}
				write(root, rootRef.ID, ir.DAGRunRef{}, []*ir.Node{{Step: call, Status: ir.NodeSucceeded,
					SubRuns: []ir.SubDAGRun{{DAGRunID: "child", DAGName: build.Name}}}})
				write(build, "child", rootRef, ir.NewNodesFromSteps(build.Steps))
				args["subDAGRunId"] = "child"
			} else {
				write(build, rootRef.ID, ir.DAGRunRef{}, ir.NewNodesFromSteps(build.Steps))
			}
			args["name"] = rootRef.Name
			cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
			api := frontendapi.New(nil, repo, nil, nil, runtime.NewManager(repo, nil, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)
			session := connectTestClient(t, ctx, NewServer(api))

			result := callTool(t, ctx, session, toolExecute, args)
			require.False(t, result.IsError, "%+v", result.StructuredContent)
			plan := structuredMap(t, result)["retryPlan"].([]any)
			require.Equal(t, []any{"work"}, plan[len(plan)-1].(map[string]any)["rerunSteps"])

			args["includeDownstream"] = true
			result = callTool(t, ctx, session, toolExecute, args)
			require.True(t, result.IsError)
			require.Equal(t, executeErrorInvalidToolInput, structuredMap(t, result)["code"])
		})
	}
}

func TestRetryPreviewLeavesStaleServiceUntouched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Paths.DataDir = t.TempDir()
	cfg.Paths.DAGRunsDir = filepath.Join(cfg.Paths.DataDir, "runs")
	cfg.Paths.ProcDir = filepath.Join(cfg.Paths.DataDir, "proc")
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	api := frontendapi.New(nil, runs, nil, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	dag := &ir.DAG{Name: "service", RestartPolicy: ir.RestartPolicyAlways, Steps: []ir.Step{{Name: "work"}}}
	for i, id := range []string{"old", "stale"} {
		started := time.Now().Add(time.Duration(i-3) * time.Hour)
		attempt, err := runs.CreateAttempt(ctx, dag, started, id, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		status := []ir.Status{ir.Failed, ir.Running}[i]
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: id, AttemptID: attempt.ID(), Status: status,
			CreatedAt: started.UnixMilli(), StartedAt: started.Format(time.RFC3339), Nodes: ir.NewNodesFromSteps(dag.Steps),
		}))
		require.NoError(t, attempt.Close(ctx))
	}
	read := func() *ir.DAGRunStatus {
		t.Helper()
		attempt, err := runs.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, "stale"))
		require.NoError(t, err)
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		return status
	}
	before := read()
	require.Equal(t, ir.Running, before.Status)
	result := callTool(t, ctx, session, toolExecute, map[string]any{
		"action": "retry", "name": dag.Name, "dagRunId": "old", "stepName": "work", "dryRun": true,
	})
	require.Equal(t, before, read())
	require.True(t, result.IsError)
	require.Equal(t, executeErrorConflict, structuredMap(t, result)["code"])
}

func TestExecuteInputValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		wantField string
	}{
		{name: "missing action", input: `{}`, wantField: executeFieldAction},
		{name: "unknown action", input: `{"action":"restart"}`, wantField: executeFieldAction},
		{name: "unknown field", input: `{"action":"start","name":"etl","force":true}`, wantField: "force"},
		{name: "start requires name", input: `{"action":"start"}`, wantField: executeFieldName},
		{name: "inline spec requires spec", input: `{"action":"start","targetType":"inline_spec","name":"inline"}`, wantField: executeFieldSpec},
		{name: "inline spec requires name", input: `{"action":"start","spec":"steps: []"}`, wantField: executeFieldName},
		{name: "stop requires dagRunId", input: `{"action":"stop","name":"etl"}`, wantField: executeFieldDAGRunID},
		{name: "run target only for run actions", input: `{"action":"start","name":"etl","targetType":"run"}`, wantField: executeFieldTargetType},
		{name: "stored DAG rejects spec", input: `{"action":"start","targetType":"dag","name":"etl","spec":"steps: []"}`, wantField: executeFieldSpec},
		{name: "stored DAG rejects empty spec", input: `{"action":"start","targetType":"dag","name":"etl","spec":""}`, wantField: executeFieldSpec},
		{name: "start rejects queue", input: `{"action":"start","name":"etl","queue":"batch"}`, wantField: executeFieldQueue},
		{name: "enqueue rejects step name", input: `{"action":"enqueue","name":"etl","stepName":"build"}`, wantField: executeFieldStepName},
		{name: "retry rejects params", input: `{"action":"retry","name":"etl","dagRunId":"run-1","params":"x=1"}`, wantField: executeFieldParams},
		{name: "retry rejects disabled no reuse", input: `{"action":"retry","name":"etl","dagRunId":"run-1","noReuse":false}`, wantField: executeFieldNoReuse},
		{name: "retry rejects profile", input: `{"action":"retry","name":"etl","dagRunId":"run-1","profile":"prod"}`, wantField: executeFieldProfile},
		{name: "stop rejects step name", input: `{"action":"stop","name":"etl","dagRunId":"run-1","stepName":"build"}`, wantField: executeFieldStepName},
		{name: "stop rejects disabled downstream", input: `{"action":"stop","name":"etl","dagRunId":"run-1","includeDownstream":false}`, wantField: executeFieldIncludeDownstream},
		{name: "stop rejects empty labels", input: `{"action":"stop","name":"etl","dagRunId":"run-1","labels":[]}`, wantField: executeFieldLabels},
		{name: "retry rejects target nodes", input: `{"action":"retry","name":"etl","dagRunId":"run-1","targetNodes":["web01"]}`, wantField: executeFieldTargetNodes},
		{name: "target nodes must be strings", input: `{"action":"start","name":"etl","targetNodes":"web01"}`, wantField: executeFieldTargetNodes},
		{name: "wait timeout requires wait", input: `{"action":"start","name":"etl","waitTimeoutSeconds":30}`, wantField: executeFieldWaitTimeoutSeconds},
		{name: "wait timeout rejects zero", input: `{"action":"start","name":"etl","wait":true,"waitTimeoutSeconds":0}`, wantField: executeFieldWaitTimeoutSeconds},
		{name: "wait timeout range", input: `{"action":"start","name":"etl","wait":true,"waitTimeoutSeconds":301}`, wantField: executeFieldWaitTimeoutSeconds},
		{name: "params must be string or object", input: `{"action":"start","name":"etl","params":[1]}`, wantField: executeFieldParams},
		{name: "approve requires step name", input: `{"action":"approve","name":"etl","dagRunId":"run-1"}`, wantField: executeFieldStepName},
		{name: "reject requires dagRunId", input: `{"action":"reject","name":"etl","stepName":"gate"}`, wantField: executeFieldDAGRunID},
		{name: "push back requires run target", input: `{"action":"push_back","targetType":"dag","name":"etl","dagRunId":"run-1","stepName":"gate"}`, wantField: executeFieldTargetType},
		{name: "inputs must be object", input: `{"action":"approve","name":"etl","dagRunId":"run-1","stepName":"gate","inputs":"ticket=1"}`, wantField: executeFieldInputs},
		{name: "reject rejects inputs", input: `{"action":"reject","name":"etl","dagRunId":"run-1","stepName":"gate","inputs":{}}`, wantField: executeFieldInputs},
		{name: "approve rejects reason", input: `{"action":"approve","name":"etl","dagRunId":"run-1","stepName":"gate","reason":"no"}`, wantField: executeFieldReason},
		{name: "approve rejects downstream", input: `{"action":"approve","name":"etl","dagRunId":"run-1","stepName":"gate","includeDownstream":true}`, wantField: executeFieldIncludeDownstream},
		{name: "retry rejects attempt", input: `{"action":"retry","name":"etl","dagRunId":"run-1","attemptId":"a-1"}`, wantField: executeFieldAttemptID},
		{name: "stop rejects sub-DAG run ID", input: `{"action":"stop","name":"etl","dagRunId":"run-1","subDAGRunId":"child-1"}`, wantField: executeFieldSubDAGRunID},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, executeErr := parseExecuteToolInput(json.RawMessage(test.input), false)
			require.NotNil(t, executeErr)
			require.Equal(t, executeErrorInvalidToolInput, executeErr.Code)
			require.Equal(t, test.wantField, executeErr.Field)
		})
	}
}

func TestExecuteInputDefaultsAndParams(t *testing.T) {
	t.Parallel()

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"start","name":"etl","params":{"TARGET":"orders","LIMIT":10}}`,
	), false)
	require.Nil(t, executeErr)
	require.Equal(t, executeTargetTypeDAG, input.TargetType)
	require.JSONEq(t, `{"TARGET":"orders","LIMIT":10}`, input.Params)

	input, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"start","name":"etl","params":"  KEY=value  "}`,
	), false)
	require.Nil(t, executeErr)
	require.Equal(t, "KEY=value", input.Params)

	input, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"retry","name":"etl","dagRunId":"run-1","params":"  "}`,
	), false)
	require.Nil(t, executeErr)
	require.Empty(t, input.Params)

	input, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"enqueue","name":"inline","spec":"steps: []"}`,
	), false)
	require.Nil(t, executeErr)
	require.Equal(t, executeTargetTypeInlineSpec, input.TargetType)

	input, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"stop","name":"etl","dagRunId":"run-1"}`,
	), false)
	require.Nil(t, executeErr)
	require.Equal(t, executeTargetTypeRun, input.TargetType)
}

func TestExecuteToolSupportsNoReuse(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	schema, err := json.Marshal(findTool(t, result.Tools, toolExecute).InputSchema)
	require.NoError(t, err)
	require.Contains(t, string(schema), `"noReuse"`)

	startBody := executeBody(executeInput{NoReuse: true})
	require.NotNil(t, startBody.NoReuse)
	require.True(t, *startBody.NoReuse)

	enqueueBody := enqueueBody(executeInput{NoReuse: true})
	require.NotNil(t, enqueueBody.NoReuse)
	require.True(t, *enqueueBody.NoReuse)
}

// A selected profile reaches both launch request bodies, and an omitted one
// leaves the server's default profile resolution untouched.
func TestExecuteToolSupportsProfile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	schema, err := json.Marshal(findTool(t, result.Tools, toolExecute).InputSchema)
	require.NoError(t, err)
	require.Contains(t, string(schema), `"profile"`)

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"enqueue","name":"etl","profile":"  parent-example  "}`,
	), false)
	require.Nil(t, executeErr)
	require.Equal(t, "parent-example", input.Profile)

	startBody := executeBody(input)
	require.NotNil(t, startBody.Profile)
	require.Equal(t, "parent-example", string(*startBody.Profile))

	queuedBody := enqueueBody(input)
	require.NotNil(t, queuedBody.Profile)
	require.Equal(t, "parent-example", string(*queuedBody.Profile))

	require.Nil(t, executeBody(executeInput{Name: "etl"}).Profile)
	require.Nil(t, enqueueBody(executeInput{Name: "etl"}).Profile)
}

// Every launch handler receives the selected profile: a profile the server
// does not know is refused before the run is created, for stored DAGs and
// inline specs alike.
func TestExecuteLaunchHandlersForwardProfile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, dagStore.Create(ctx, "profile-run", []byte("name: profile-run\nsteps:\n  - run: echo hello\n")))
	profileStore, err := persiststore.NewProfileStore(persisttestutil.NewMemoryBackend().Collection(persis.CollectionProfiles))
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true, config.PermissionWriteDAGs: true}
	api := frontendapi.New(
		dagStore,
		testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		runtime.Manager{},
		cfg,
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
		frontendapi.WithProfileStore(profileStore),
	)
	session := connectTestClient(t, ctx, NewServer(api))

	for _, action := range []string{executeActionStart, executeActionEnqueue} {
		for _, target := range []map[string]any{
			{"targetType": executeTargetTypeDAG, "name": "profile-run"},
			{"targetType": executeTargetTypeInlineSpec, "name": "inline-profile", "spec": "steps:\n  - run: echo hello\n"},
		} {
			arguments := map[string]any{"action": action, "profile": "missing"}
			maps.Copy(arguments, target)
			result := callTool(t, ctx, session, toolExecute, arguments)
			require.True(t, result.IsError, "%s %s", action, target["targetType"])
			output := structuredMap(t, result)
			require.Equal(t, executeErrorResourceNotFound, output["code"], "%s %s", action, target["targetType"])
			require.Equal(t, "runtime profile missing not found", output["message"], "%s %s", action, target["targetType"])
		}
	}
}

// While the service admits no run, a start, an enqueue, or a retry returns
// the message that the API refuses it with, for stored DAGs and inline specs
// alike.
func TestExecuteRefusedWhileAdmissionClosed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, dagStore.Create(ctx, "held", []byte("name: held\nsteps:\n  - run: echo hello\n")))
	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true, config.PermissionWriteDAGs: true}
	gate := new(intake.Gate)
	gate.Close("Dagu is stopping and admits no new runs")
	api := frontendapi.New(
		dagStore,
		testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		runtime.Manager{},
		cfg,
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
		frontendapi.WithAdmission(gate),
	)
	session := connectTestClient(t, ctx, NewServer(api))

	for _, arguments := range []map[string]any{
		{"action": executeActionStart, "targetType": executeTargetTypeDAG, "name": "held"},
		{"action": executeActionEnqueue, "targetType": executeTargetTypeDAG, "name": "held"},
		{"action": executeActionStart, "targetType": executeTargetTypeInlineSpec, "name": "inline", "spec": "steps:\n  - run: echo hello\n"},
		{"action": executeActionEnqueue, "targetType": executeTargetTypeInlineSpec, "name": "inline", "spec": "steps:\n  - run: echo hello\n"},
		{"action": executeActionRetry, "name": "held", "dagRunId": "run-1"},
	} {
		result := callTool(t, ctx, session, toolExecute, arguments)
		require.True(t, result.IsError, "%v", arguments)
		output := structuredMap(t, result)
		require.Equal(t, executeErrorResourceUnavailable, output["code"], "%v", arguments)
		require.Equal(t, "Dagu is stopping and admits no new runs", output["message"], "%v", arguments)
	}
}

func TestExecuteBodiesUseRequestedDAGName(t *testing.T) {
	t.Parallel()

	input := executeInput{Name: "renamed-dag"}
	startBody := executeBody(input)
	require.NotNil(t, startBody.DagName)
	require.Equal(t, input.Name, *startBody.DagName)

	enqueueBody := enqueueBody(input)
	require.NotNil(t, enqueueBody.DagName)
	require.Equal(t, input.Name, *enqueueBody.DagName)
}

func TestServerAdvertisesSupportedCapabilities(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result := session.InitializeResult()
	require.NotNil(t, result)
	require.Equal(t, &mcpsdk.PromptCapabilities{}, result.Capabilities.Prompts)
	require.Equal(t, &mcpsdk.ResourceCapabilities{Subscribe: true}, result.Capabilities.Resources)
	require.Equal(t, &mcpsdk.ToolCapabilities{}, result.Capabilities.Tools)
	apps, ok := result.Capabilities.Extensions[mcpAppsExtensionURI].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{mcpAppMIMEType}, apps["mimeTypes"])
	require.Equal(t, map[string]any{}, result.Capabilities.Extensions[skillsExtensionID])
}

// Agents follow the reference topics the instructions name, so each one
// must resolve to a readable resource.
func TestInstructionsNameReadableReferences(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	matches := regexp.MustCompile(`target=reference name=([a-z-]+)`).
		FindAllStringSubmatch(session.InitializeResult().Instructions, -1)
	topics := make([]string, 0, len(matches))
	for _, match := range matches {
		topics = append(topics, match[1])
	}
	require.Equal(t, []string{"authoring", "feedback"}, topics)

	for _, topic := range topics {
		got, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/" + topic})
		require.NoError(t, err)
		require.Len(t, got.Contents, 1)
		require.NotEmpty(t, got.Contents[0].Text)
	}
}

// The authoring reference sends agents to files of the bundled skill, so each
// one must be there.
func TestAuthoringNamesReadableSkillFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))
	authoring, ok := referenceByTopic("authoring")
	require.True(t, ok)

	uris := regexp.MustCompile(`skill://[a-z/-]+\.md`).FindAllString(authoring.text, -1)
	require.Contains(t, uris, "skill://dagu/references/identity.md")
	for _, uri := range uris {
		got, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
		require.NoError(t, err, uri)
		require.Len(t, got.Contents, 1)
		require.NotEmpty(t, got.Contents[0].Text)
	}
}

func TestServerExposesMCPAppRunInspector(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	for _, name := range []string{toolRead, toolExecute} {
		tool := findTool(t, tools.Tools, name)
		require.Equal(t, runInspectorURI, tool.Meta[runInspectorMetaKey])
		ui, ok := tool.Meta["ui"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, runInspectorURI, ui["resourceUri"])
		require.Equal(t, []any{"model", "app"}, ui["visibility"])
	}

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)
	resource := findResource(t, resources.Resources, runInspectorURI)
	require.Equal(t, mcpAppMIMEType, resource.MIMEType)
	require.NotEmpty(t, resource.Meta)

	result, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: runInspectorURI})
	require.NoError(t, err)
	require.Len(t, result.Contents, 1)
	require.Equal(t, mcpAppMIMEType, result.Contents[0].MIMEType)
	require.Contains(t, result.Contents[0].Text, "<!doctype html>")
	require.Contains(t, result.Contents[0].Text, `name: "`+toolExecute+`"`)
	require.NotEmpty(t, result.Contents[0].Meta)
}

func TestServerExposesStepLogResource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	templates, err := session.ListResourceTemplates(ctx, nil)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(templates.ResourceTemplates, func(template *mcpsdk.ResourceTemplate) bool {
		return template.URITemplate == "dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs"
	}))

	const expectedURI = "dagu://runs/demo%20dag/run%2F1/steps/build%2Foutput/logs"
	require.Equal(t, expectedURI, stepLogURI("demo dag", "run/1", "build/output"))
	input, readErr := parseReadResourceURI(expectedURI, false)
	require.Nil(t, readErr)
	require.Equal(t, readTargetStepLog, input.Target)
	require.Equal(t, "demo dag", input.Name)
	require.Equal(t, "run/1", input.DAGRunID)
	require.Equal(t, "build/output", input.StepName)

	input, readErr = parseReadToolInput(json.RawMessage(`{
		"target":"step_log",
		"name":"demo dag",
		"dagRunId":"run/1",
		"stepName":"build/output"
	}`), false)
	require.Nil(t, readErr)
	require.Equal(t, expectedURI, input.URI)
}

func TestStepLogQueryValidation(t *testing.T) {
	t.Parallel()

	valid := []string{"tail=10000", "head=10000", "offset=10001&limit=10000", "limit=10", "stream=stderr", "tail=5&stream=stdout"}
	for _, query := range valid {
		input, readErr := parseReadResourceURI("dagu://runs/demo/run-1/steps/main/logs?"+query, false)
		require.Nil(t, readErr, query)
		require.Equal(t, readTargetStepLog, input.Target)
		require.Equal(t, query, input.Query)
	}

	invalid := []string{
		"tail=0",
		"tail=x",
		"head=10001",
		"tail=10001",
		"limit=10001",
		"tail=10&head=10",
		"tail=10&limit=10",
		"head=10&offset=10",
		"stream=both",
		"unknown=1",
	}
	for _, query := range invalid {
		_, readErr := parseReadResourceURI("dagu://runs/demo/run-1/steps/main/logs?"+query, false)
		require.NotNil(t, readErr, query)
		require.Equal(t, readErrorInvalidResourceURI, readErr.Code, query)
	}

	input, readErr := parseReadToolInput(json.RawMessage(`{
		"target":"step_log",
		"name":"demo",
		"dagRunId":"run-1",
		"stepName":"main",
		"query":"tail=25&stream=stderr"
	}`), false)
	require.Nil(t, readErr)
	require.Equal(t, "dagu://runs/demo/run-1/steps/main/logs?tail=25&stream=stderr", input.URI)

	opts := stepLogReadOptions(input.Query)
	require.Equal(t, 25, opts.Tail)
	require.Equal(t, "stderr", opts.Stream)
}

func TestReadToolValidatesDAGQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		query     string
		wantError bool
	}{
		{name: "active true", query: "active=true"},
		{name: "active false", query: "active=false"},
		{name: "numeric active", query: "active=1", wantError: true},
		{name: "uppercase active", query: "active=TRUE", wantError: true},
		{name: "unsupported parameter", query: "unknown=value", wantError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, err := json.Marshal(readInput{Target: readTargetDAGs, Query: test.query})
			require.NoError(t, err)

			input, readErr := parseReadToolInput(payload, false)
			if test.wantError {
				require.NotNil(t, readErr)
				require.Equal(t, readErrorInvalidToolInput, readErr.Code)
				require.Equal(t, readFieldQuery, readErr.Field)
				return
			}
			require.Nil(t, readErr)
			require.Equal(t, test.query, input.Query)
		})
	}
}

// A client that speaks only 2026-07-28, such as ChatGPT, stops when
// server/discover leaves that revision out, so the handler serves that
// revision without a session. Clients on earlier revisions keep the session
// they initialize. Both get the same tools, resources, and subscriptions.
func TestHTTPHandlerServesEveryRevision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		version     string
		withSession bool
	}{
		{version: sessionRevision, withSession: true},
		{version: sessionlessRevision, withSession: false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), testConnectTimeout)
			defer cancel()
			httpServer := httptest.NewServer(NewHTTPHandler(nil, nil))
			t.Cleanup(httpServer.Close)

			session := connectHTTPTestClient(t, ctx, httpServer.URL, tc.version, nil, false)
			require.Equal(t, tc.version, session.InitializeResult().ProtocolVersion)
			require.Equal(t, tc.withSession, session.ID() != "")
			require.True(t, session.InitializeResult().Capabilities.Resources.Subscribe)

			result, err := session.ListTools(ctx, nil)
			require.NoError(t, err)
			require.Len(t, result.Tools, 4)
			resource, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: runInspectorURI})
			require.NoError(t, err)
			require.Len(t, resource.Contents, 1)
		})
	}
}

// A reverse proxy on the same host reaches Dagu at a loopback address and
// can pass on the public name. The server checks the names itself, so the
// handler takes any.
func TestHTTPHandlerServesALocalProxy(t *testing.T) {
	t.Parallel()

	httpServer := httptest.NewServer(NewHTTPHandler(nil, nil))
	t.Cleanup(httpServer.Close)
	target, err := url.Parse(httpServer.URL)
	require.NoError(t, err)
	proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = "dagu.example.com"
	}})
	t.Cleanup(proxy.Close)

	for _, version := range []string{sessionRevision, sessionlessRevision} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), testConnectTimeout)
			defer cancel()

			session := connectHTTPTestClient(t, ctx, proxy.URL, version, nil, false)
			result, err := session.ListTools(ctx, nil)
			require.NoError(t, err)
			require.NotEmpty(t, result.Tools)
		})
	}
}

// A sessionless client cannot cancel a call with a notification, which comes
// in a request of its own, so the call ends when its request ends.
func TestHTTPHandlerEndsASessionlessCallWithItsRequest(t *testing.T) {
	t.Parallel()

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "v0.0.0"}, nil)
	started, ended := make(chan struct{}), make(chan struct{})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "block"},
		func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			close(started)
			<-ctx.Done()
			close(ended)
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "block",
			"arguments": map[string]any{},
			"_meta": map[string]any{
				mcpsdk.MetaKeyProtocolVersion:    sessionlessRevision,
				mcpsdk.MetaKeyClientInfo:         map[string]any{"name": "dagu-mcp-test", "version": "v0.0.0"},
				mcpsdk.MetaKeyClientCapabilities: map[string]any{},
			},
		},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", sessionlessRevision)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "block")
	served := make(chan struct{})
	go func() {
		defer close(served)
		newHTTPHandler(server, sseHeartbeatInterval, sessionIdleTimeout).ServeHTTP(httptest.NewRecorder(), req)
	}()

	select {
	case <-started:
	case <-time.After(testConnectTimeout):
		t.Fatal("the tool did not start")
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(testConnectTimeout):
		t.Fatal("the tool kept running after its request ended")
	}
	<-served
}

// Each call from Dagu Cloud stands alone, so the handler keeps no sessions
// and offers no subscriptions.
func TestCloudHandlerIsStateless(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), testConnectTimeout)
	defer cancel()
	httpServer := httptest.NewServer(NewCloudHandler(nil, func(context.Context) bool { return false }, nil))
	t.Cleanup(httpServer.Close)

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "dagu-cloud-test", Version: "v0.0.0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             httpServer.URL,
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	require.Empty(t, session.ID())
	require.False(t, session.InitializeResult().Capabilities.Resources.Subscribe)

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, result.Tools, 4)

	res, err := http.Get(httpServer.URL)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
}

// Turning remote access off ends the calls in flight, so a tool's work must
// end with its request even in protocol versions where the SDK keeps it going.
func TestCloudHandlerEndsAToolWithItsRequest(t *testing.T) {
	t.Parallel()

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "v0.0.0"}, nil)
	started, ended := make(chan struct{}), make(chan struct{})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "block"},
		func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			close(started)
			<-ctx.Done()
			close(ended)
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	served := make(chan struct{})
	go func() {
		defer close(served)
		newCloudHandler(server).ServeHTTP(httptest.NewRecorder(), req)
	}()

	select {
	case <-started:
	case <-time.After(testConnectTimeout):
		t.Fatal("the tool did not start")
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(testConnectTimeout):
		t.Fatal("the tool kept running after its request ended")
	}
	<-served
}

func TestServerExposesReferenceResourcesAndPrompts(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)
	require.NotEmpty(t, resources.Resources)

	got, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/tools"})
	require.NoError(t, err)
	require.Len(t, got.Contents, 1)
	require.Contains(t, got.Contents[0].Text, "dagu_execute")
	require.Contains(t, got.Contents[0].Text, "retry")
	require.Contains(t, got.Contents[0].Text, "stop")

	execute, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/execute-tool"})
	require.NoError(t, err)
	require.Len(t, execute.Contents, 1)
	require.Contains(t, execute.Contents[0].Text, "noReuse")

	authoring, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/authoring"})
	require.NoError(t, err)
	require.Len(t, authoring.Contents, 1)
	require.Contains(t, authoring.Contents[0].Text, "human.task")
	require.Contains(t, authoring.Contents[0].Text, "Human task form properties")
	require.Contains(t, authoring.Contents[0].Text, "type: build")
	require.Contains(t, authoring.Contents[0].Text, "${outputs.name}")
	require.Contains(t, authoring.Contents[0].Text, "Build workflows are local-only")
	require.Contains(t, authoring.Contents[0].Text, "schedule profile is an activation filter")
	require.Contains(t, authoring.Contents[0].Text, "target=dag_profile")
	require.Contains(t, authoring.Contents[0].Text, "output_schema answers through a forced respond tool")

	feedback, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/feedback"})
	require.NoError(t, err)
	require.Len(t, feedback.Contents, 1)
	require.Contains(t, feedback.Contents[0].Text, issuesURL+"/new?title=")
	require.Contains(t, feedback.Contents[0].Text, "Dagu version "+config.Version)

	prompts, err := session.ListPrompts(ctx, nil)
	require.NoError(t, err)
	names := make([]string, 0, len(prompts.Prompts))
	for _, prompt := range prompts.Prompts {
		names = append(names, prompt.Name)
	}
	require.Contains(t, names, "dagu_create_dag")
	require.Contains(t, names, "dagu_edit_dag")
	require.Contains(t, names, "dagu_create_wiki_page")
	require.Contains(t, names, "dagu_edit_wiki_page")
	require.Contains(t, names, "dagu_debug_failed_run")
}

func TestReadToolListsAndReadsAltDAGsDir(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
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
	api := frontendapi.New(repo, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	list := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGs})
	require.False(t, list.IsError)
	require.NotEmpty(t, list.Content)
	listText, ok := list.Content[0].(*mcpsdk.TextContent)
	require.True(t, ok)
	require.Contains(t, listText.Text, "Dagu read completed.")
	require.Contains(t, listText.Text, `"name": "alt-dag"`)
	require.Contains(t, listText.Text, `"uri": "dagu://dags/alt-dag/spec"`)
	require.Contains(t, listText.Text, `"name": "main-dag"`)
	require.Contains(t, listText.Text, `"uri": "dagu://dags/main-dag/spec"`)
	listJSON := structuredJSON(t, list)
	require.Contains(t, listJSON, "dagu://dags/alt-dag/spec")
	require.Contains(t, listJSON, "dagu://dags/main-dag/spec")

	filtered := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGs, Query: "name=alt-dag"})
	require.False(t, filtered.IsError)
	filteredJSON := structuredJSON(t, filtered)
	require.Contains(t, filteredJSON, "dagu://dags/alt-dag/spec")
	require.NotContains(t, filteredJSON, "dagu://dags/main-dag/spec")

	spec := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGSpec, Name: "alt-dag"})
	require.False(t, spec.IsError)
	require.Contains(t, structuredJSON(t, spec), "name: alt-dag")
}

func TestReferenceCollectionResource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)
	collection := findResource(t, resources.Resources, readResourceReferenceCollectionURI)
	require.Equal(t, resourceMIMEJSON, collection.MIMEType)

	read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: readResourceReferenceCollectionURI})
	require.NoError(t, err)
	require.Len(t, read.Contents, 1)
	require.Equal(t, readResourceReferenceCollectionURI, read.Contents[0].URI)
	require.Equal(t, resourceMIMEJSON, read.Contents[0].MIMEType)
	require.Contains(t, read.Contents[0].Text, `"uri":"dagu://reference/authoring"`)
	require.Contains(t, read.Contents[0].Text, `"uri":"dagu://reference/read-tool"`)

	// Reference resources accept no query parameters.
	svc := &Service{}
	_, _, err = svc.readResourceText(ctx, readResourceReferenceCollectionURI+"?unknown=1")
	require.Error(t, err)
}

func TestRunsCollectionResource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagStore := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, dagStore.Create(ctx, "run-dag", []byte("name: run-dag\nsteps: []\n")))

	runRepo := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "run-dag", Labels: ir.NewLabels([]string{"env=prod", "team=backend"})}
	attempt, err := runRepo.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.InitialStatus(dag)
	status.DAGRunID = "run-1"
	status.Status = ir.Succeeded
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	api := frontendapi.New(dagStore, runRepo, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)
	collection := findResource(t, resources.Resources, readResourceRunsCollectionURI)
	require.Equal(t, resourceMIMEJSON, collection.MIMEType)

	read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: readResourceRunsCollectionURI})
	require.NoError(t, err)
	require.Len(t, read.Contents, 1)
	require.Equal(t, readResourceRunsCollectionURI, read.Contents[0].URI)
	require.Equal(t, resourceMIMEJSON, read.Contents[0].MIMEType)
	require.Contains(t, read.Contents[0].Text, `"name":"run-dag"`)
	require.Contains(t, read.Contents[0].Text, `"dagRunId":"run-1"`)
	require.Contains(t, read.Contents[0].Text, `"uri":"dagu://runs/run-dag/run-1"`)

	// Query-bearing collection URIs route through the resource template and
	// follow the same query rules as dagu_read URI mode.
	filtered, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{
		URI: readResourceRunsCollectionURI + "?name=run-dag&limit=10",
	})
	require.NoError(t, err)
	require.Len(t, filtered.Contents, 1)
	require.Equal(t, resourceMIMEJSON, filtered.Contents[0].MIMEType)
	require.Contains(t, filtered.Contents[0].Text, `"dagRunId":"run-1"`)

	assertCollectionQueryEncoding(t, ctx, session, readResourceRunsCollectionURI, dag.Name)

	_, err = session.ReadResource(ctx, &mcpsdk.ReadResourceParams{
		URI: readResourceRunsCollectionURI + "?bogus=*",
	})
	require.Error(t, err)
}

func TestDAGsCollectionResource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	altDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(altDir, "alt-dag.yaml"), []byte("name: alt-dag\nlabels: [env=prod, team=backend]\nsteps: []\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "main-dag.yaml"), []byte("name: main-dag\nsteps: []\n"), 0600))

	cfg := &config.Config{}
	cfg.Paths.DAGsDir = baseDir
	cfg.Paths.AltDAGsDir = altDir
	cfg.Core.SkipExamples = true

	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSearchPaths([]string{altDir}))
	require.NoError(t, err)
	api := frontendapi.New(repo, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)
	collection := findResource(t, resources.Resources, readResourceDAGsCollectionURI)
	require.Equal(t, resourceMIMEJSON, collection.MIMEType)

	read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: readResourceDAGsCollectionURI})
	require.NoError(t, err)
	require.Len(t, read.Contents, 1)
	require.Equal(t, readResourceDAGsCollectionURI, read.Contents[0].URI)
	require.Equal(t, resourceMIMEJSON, read.Contents[0].MIMEType)
	require.Contains(t, read.Contents[0].Text, `"name":"alt-dag"`)
	require.Contains(t, read.Contents[0].Text, `"uri":"dagu://dags/alt-dag/spec"`)
	require.Contains(t, read.Contents[0].Text, `"name":"main-dag"`)
	require.Contains(t, read.Contents[0].Text, `"uri":"dagu://dags/main-dag/spec"`)

	filtered, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{
		URI: readResourceDAGsCollectionURI + "?name=alt-dag&perPage=20",
	})
	require.NoError(t, err)
	require.Len(t, filtered.Contents, 1)
	require.Equal(t, resourceMIMEJSON, filtered.Contents[0].MIMEType)
	require.Contains(t, filtered.Contents[0].Text, `"name":"alt-dag"`)
	require.NotContains(t, filtered.Contents[0].Text, `"name":"main-dag"`)

	assertCollectionQueryEncoding(t, ctx, session, readResourceDAGsCollectionURI, "alt-dag")

	// Serving the filtered form must not widen the accepted parameter set.
	_, err = session.ReadResource(ctx, &mcpsdk.ReadResourceParams{
		URI: readResourceDAGsCollectionURI + "?bogus=*",
	})
	require.Error(t, err)
}

func assertCollectionQueryEncoding(t *testing.T, ctx context.Context, session *mcpsdk.ClientSession, baseURI, wantName string) {
	t.Helper()

	for _, query := range []string{
		"labels=env=pr*",
		"labels=env%3Dpr%2A",
		"labels=env%3Dprod%2C+team%3Dbackend",
		"labels=env%3Dprod%2C%20team%3Dbackend",
	} {
		t.Run(query, func(t *testing.T) {
			tool := callTool(t, ctx, session, toolRead, readInput{URI: baseURI + "?" + query})
			require.False(t, tool.IsError)
			data, err := json.Marshal(structuredMap(t, tool)["data"])
			require.NoError(t, err)
			require.Contains(t, string(data), `"name":"`+wantName+`"`)

			// Resource links must remain readable with the tool's query encoding.
			require.Len(t, tool.Content, 2)
			link, ok := tool.Content[1].(*mcpsdk.ResourceLink)
			require.True(t, ok)
			read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: link.URI})
			require.NoError(t, err)
			require.Len(t, read.Contents, 1)
			require.Equal(t, resourceMIMEJSON, read.Contents[0].MIMEType)
			require.JSONEq(t, string(data), read.Contents[0].Text)
		})
	}
}

func TestReadToolCanReadReferenceResource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      toolRead,
		Arguments: readInput{Target: "reference", Name: "notifications"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.NotEmpty(t, result.Content)
	require.NotNil(t, result.StructuredContent)
}

func TestPromptMentionsPreviewBeforeApply(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	result, err := session.GetPrompt(ctx, &mcpsdk.GetPromptParams{
		Name:      "dagu_create_dag",
		Arguments: map[string]string{"goal": "print hello"},
	})
	require.NoError(t, err)
	require.Len(t, result.Messages, 1)

	data, err := result.Messages[0].Content.MarshalJSON()
	require.NoError(t, err)
	text := string(data)
	require.True(t, strings.Contains(text, "mode=preview"))
	require.True(t, strings.Contains(text, "dagu_change"))
}

func TestWikiPagePromptsIncludeRequiredUpsertFields(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))

	tests := []struct {
		name           string
		arguments      map[string]string
		request        string
		wantFieldBlock string
	}{
		{
			name: "dagu_create_wiki_page",
			arguments: map[string]string{
				"workspace": "operations",
				"path":      "runbooks/restart",
				"goal":      "Describe a safe restart.",
			},
			request:        "Describe a safe restart.",
			wantFieldBlock: "mode=preview, type=upsert_wiki_page, workspace=operations, path=runbooks/restart, and content set to the complete drafted Markdown",
		},
		{
			name: "dagu_edit_wiki_page",
			arguments: map[string]string{
				"workspace": "operations",
				"path":      "runbooks/restart",
				"change":    "Add the rollback steps.",
			},
			request:        "Add the rollback steps.",
			wantFieldBlock: "mode=preview, type=upsert_wiki_page, workspace=operations, path=runbooks/restart, and content set to the complete edited Markdown",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := session.GetPrompt(ctx, &mcpsdk.GetPromptParams{
				Name:      test.name,
				Arguments: test.arguments,
			})
			require.NoError(t, err)
			require.Len(t, result.Messages, 1)

			data, err := result.Messages[0].Content.MarshalJSON()
			require.NoError(t, err)
			var content struct {
				Text string `json:"text"`
			}
			require.NoError(t, json.Unmarshal(data, &content))

			requestText, instruction, ok := strings.Cut(content.Text, "\n\nCall dagu_change with ")
			require.True(t, ok)
			require.Contains(t, requestText, test.request)
			fieldBlock, _, ok := strings.Cut(instruction, ". Apply only ")
			require.True(t, ok)
			require.Equal(t, test.wantFieldBlock, fieldBlock)
		})
	}
}

func TestRankNameSuggestions(t *testing.T) {
	t.Parallel()

	candidates := []string{"nightly-report", "nightly-cleanup", "billing-export", "etl"}

	require.Equal(t, []string{"nightly-report"}, rankNameSuggestions("nightly-reprot", candidates))
	// Substring matches rank ahead of larger edit distances.
	require.Equal(t, []string{"nightly-cleanup", "nightly-report"}, rankNameSuggestions("nightly", candidates))
	// The exact name is not suggested back and unrelated names are dropped.
	require.Empty(t, rankNameSuggestions("etl", []string{"etl"}))
	require.Empty(t, rankNameSuggestions("zzzz", candidates))
}

func TestReadToolNotFoundSuggestsCloseDAGNames(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	require.NoError(t, store.Create(ctx, "nightly-report", []byte("name: nightly-report\nsteps: []\n")))
	api := frontendapi.New(store, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	result := callTool(t, ctx, session, toolRead, readInput{Target: readTargetDAGSpec, Name: "nightly-reprot"})
	require.True(t, result.IsError)
	output := structuredMap(t, result)
	require.Equal(t, readErrorResourceNotFound, output["code"])
	details, ok := output["details"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"nightly-report"}, details["didYouMean"])
}

// A run that is stored but holds no status yet exists, so reading it or
// acting on it is unavailable. Only a run that is not stored is not found.
func TestRunWithoutStatusIsUnavailable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	cfg.Paths.DAGRunsDir = filepath.Join(dataDir, "dag-runs")
	cfg.Paths.ProcDir = filepath.Join(dataDir, "proc")
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	dags := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	api := frontendapi.New(dags, runs, nil, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	create := func(name, runID string, root ir.DAGRunRef, write bool) {
		dag := &ir.DAG{Name: name}
		attempt, err := runs.CreateAttempt(ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		if write {
			status := ir.InitialStatus(dag)
			status.DAGRunID = runID
			status.AttemptID = attempt.ID()
			status.Status = ir.Succeeded
			require.NoError(t, attempt.Write(ctx, status))
		}
		require.NoError(t, attempt.Close(ctx))
	}
	create("parent_dag", "parent", ir.DAGRunRef{}, true)
	create("parent_dag", "sub", ir.NewDAGRunRef("parent_dag", "parent"), false)
	create("statusless_dag", "only", ir.DAGRunRef{}, false)

	for _, tc := range []struct {
		input readInput
		want  string
	}{
		{readInput{Target: readTargetRun, Name: "statusless_dag", DAGRunID: "only"}, readErrorResourceUnavailable},
		{readInput{Target: readTargetRun, Name: "statusless_dag", DAGRunID: "latest"}, readErrorResourceUnavailable},
		{readInput{Target: readTargetRun, Name: "parent_dag", DAGRunID: "parent", SubRunID: "sub"}, readErrorResourceUnavailable},
		{readInput{Target: readTargetRun, Name: "parent_dag", DAGRunID: "absent"}, readErrorResourceNotFound},
		{readInput{Target: readTargetRun, Name: "never_ran", DAGRunID: "latest"}, readErrorResourceNotFound},
		{readInput{Target: readTargetRun, Name: "parent_dag", DAGRunID: "parent", SubRunID: "absent"}, readErrorResourceNotFound},
	} {
		result := callTool(t, ctx, session, toolRead, tc.input)
		require.True(t, result.IsError, tc.input)
		output := structuredMap(t, result)
		require.Equal(t, tc.want, output["code"], tc.input)
		if tc.want == readErrorResourceUnavailable {
			require.NotContains(t, output["message"], "not found", tc.input)
		}
	}

	result := callTool(t, ctx, session, toolExecute, map[string]any{
		"action": executeActionRetry, "targetType": executeTargetTypeRun, "name": "statusless_dag", "dagRunId": "only",
	})
	require.True(t, result.IsError)
	require.Equal(t, executeErrorResourceUnavailable, structuredMap(t, result)["code"])
}

func TestDAGSearchInputValidation(t *testing.T) {
	t.Parallel()

	input, readErr := parseReadToolInput(json.RawMessage(`{"target":"dag_search","search":"postgres","limit":10}`), false)
	require.Nil(t, readErr)
	require.Equal(t, readTargetDAGSearch, input.Target)
	require.Equal(t, "postgres", input.Search)
	require.Equal(t, "all", input.Workspace)
	require.Equal(t, 10, input.Limit)

	_, readErr = parseReadToolInput(json.RawMessage(`{"target":"dag_search"}`), false)
	require.NotNil(t, readErr)
	require.Equal(t, readErrorInvalidToolInput, readErr.Code)
	require.Equal(t, readFieldSearch, readErr.Field)

	_, readErr = parseReadToolInput(json.RawMessage(`{"target":"dag_search","search":"x","prefix":"guides"}`), false)
	require.NotNil(t, readErr)
	require.Equal(t, readFieldPrefix, readErr.Field)

	_, readErr = parseReadToolInput(json.RawMessage(`{"target":"dag_search","search":"x","query":"page=1"}`), false)
	require.NotNil(t, readErr)
	require.Equal(t, readFieldQuery, readErr.Field)
}

func TestNormalizeRunDetailsIncludesStepsAndFailureDetails(t *testing.T) {
	t.Parallel()

	stepError := "exit status 1"
	queuedAt := "2026-08-23T01:00:00Z"
	params := `{"TARGET":"orders"}`
	attemptID := "attempt-1"
	raw := daguapi.GetDAGRunDetails200JSONResponse{
		DagRunDetails: daguapi.DAGRunDetails{
			Name:        "etl",
			DagRunId:    "run-1",
			AttemptId:   &attemptID,
			Status:      2,
			StatusLabel: "failed",
			StartedAt:   "2026-08-23T01:00:05Z",
			FinishedAt:  "2026-08-23T01:00:09Z",
			QueuedAt:    &queuedAt,
			Params:      &params,
			Nodes: []daguapi.Node{
				{
					Step:        daguapi.Step{Name: "extract"},
					Status:      4,
					StatusLabel: "finished",
					StartedAt:   "2026-08-23T01:00:05Z",
					FinishedAt:  "2026-08-23T01:00:06Z",
				},
				{
					Step:         daguapi.Step{Name: "load"},
					Status:       2,
					StatusLabel:  "failed",
					Error:        &stepError,
					FailureId:    new("failed-load"),
					RetryRefusal: new("The run is stopping."),
				},
			},
			OnFailure: &daguapi.Node{
				Step:        daguapi.Step{Name: "onFailure"},
				Status:      4,
				StatusLabel: "finished",
			},
		},
	}

	data, err := normalizeRunDetails(raw, runAddress{})
	require.NoError(t, err)
	require.Equal(t, "etl", data["name"])
	require.Equal(t, "run-1", data["dagRunId"])
	require.Equal(t, "dagu://runs/etl/run-1", data["uri"])
	require.Equal(t, "dagu://runs/etl/run-1/logs", data["logsUri"])
	require.Equal(t, attemptID, data["attemptId"])
	require.Equal(t, "2026-08-23T01:00:05Z", data["startedAt"])
	require.Equal(t, "2026-08-23T01:00:09Z", data["finishedAt"])
	require.Equal(t, queuedAt, data["queuedAt"])
	require.Equal(t, params, data["params"])
	require.NotContains(t, data, "rootRun")
	require.NotContains(t, data, "parentRun")

	steps, ok := data["steps"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, steps, 2)
	require.Equal(t, "extract", steps[0]["name"])
	require.NotContains(t, steps[0], "error")
	require.Equal(t, "load", steps[1]["name"])
	require.Equal(t, stepError, steps[1]["error"])
	require.Equal(t, "failed-load", steps[1]["failureId"])
	require.Equal(t, "The run is stopping.", steps[1]["retryRefusal"])
	require.NotContains(t, steps[0], "failureId")
	require.NotContains(t, steps[0], "retryRefusal")
	require.Equal(t, "dagu://runs/etl/run-1/steps/load/logs", steps[1]["logUri"])
	require.NotContains(t, steps[1], "startedAt")

	handlers, ok := data["handlers"].(map[string]any)
	require.True(t, ok)
	require.Len(t, handlers, 1)
	handler, ok := handlers["onFailure"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "onFailure", handler["name"])
}

func TestNormalizeRunDetailsIncludesRunHierarchy(t *testing.T) {
	t.Parallel()

	parentID := "parent-run"
	parentName := "root-dag"
	subDAGName := "child-dag"
	repeatedSubDAGName := "repeated-child-dag"
	raw := daguapi.GetDAGRunDetails200JSONResponse{
		DagRunDetails: daguapi.DAGRunDetails{
			Name:             "middle-dag",
			DagRunId:         "run-2",
			Status:           4,
			StatusLabel:      "finished",
			RootDAGRunId:     "root-run",
			RootDAGRunName:   "root-dag",
			ParentDAGRunId:   &parentID,
			ParentDAGRunName: &parentName,
			Nodes: []daguapi.Node{
				{
					Step:        daguapi.Step{Name: "call-child"},
					Status:      4,
					StatusLabel: "finished",
					SubRuns: &[]daguapi.SubDAGRun{
						{DagName: &subDAGName, DagRunId: "child-run"},
					},
					SubRunsRepeated: &[]daguapi.SubDAGRun{
						{DagName: &repeatedSubDAGName, DagRunId: "repeated-child-run"},
					},
				},
			},
		},
	}

	data, err := normalizeRunDetails(raw, runAddress{})
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"name":     "root-dag",
		"dagRunId": "root-run",
		"uri":      "dagu://runs/root-dag/root-run",
	}, data["rootRun"])
	require.Equal(t, map[string]any{"name": "root-dag", "dagRunId": "parent-run"}, data["parentRun"])

	steps, ok := data["steps"].([]map[string]any)
	require.True(t, ok)
	subRuns, ok := steps[0]["subRuns"].([]map[string]any)
	require.True(t, ok)
	require.Equal(t, []map[string]any{
		{
			"dagName":  "child-dag",
			"dagRunId": "child-run",
			"uri":      "dagu://runs/middle-dag/run-2/sub/child-run",
		},
		{
			"dagName":  "repeated-child-dag",
			"dagRunId": "repeated-child-run",
			"uri":      "dagu://runs/middle-dag/run-2/sub/repeated-child-run",
		},
	}, subRuns)
}

func TestNormalizeRunDetailsDescribesWaitingSteps(t *testing.T) {
	t.Parallel()

	form := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"environment": map[string]any{"type": "string"},
		},
	}
	stepID := "release_review"
	approvalPrompt := "Approve the deployment"
	approvalInput := []string{"ticket"}
	rewindTo := "build"
	raw := daguapi.GetDAGRunDetails200JSONResponse{
		DagRunDetails: daguapi.DAGRunDetails{
			Name:        "release",
			DagRunId:    "run-1",
			Status:      daguapi.StatusWaiting,
			StatusLabel: "waiting",
			Nodes: []daguapi.Node{
				{
					Step: daguapi.Step{
						Name:      "release_review",
						Id:        &stepID,
						HumanTask: &daguapi.HumanTaskConfig{Prompt: "Choose the release target", Form: &form},
					},
					Status:      daguapi.NodeStatusWaiting,
					StatusLabel: "waiting",
				},
				{
					// An acknowledgement-only task declares no form.
					Step: daguapi.Step{
						Name:      "acknowledge",
						HumanTask: &daguapi.HumanTaskConfig{Prompt: "Confirm maintenance has started"},
					},
					Status:      daguapi.NodeStatusWaiting,
					StatusLabel: "waiting",
				},
				{
					// An approval gate parks a step the same way a human task does.
					// rewindTo describes push-back, which is not the approver's input.
					Step: daguapi.Step{
						Name: "deploy_gate",
						Approval: &daguapi.ApprovalConfig{
							Prompt:   &approvalPrompt,
							Input:    &approvalInput,
							Required: &approvalInput,
							RewindTo: &rewindTo,
						},
					},
					ApprovalIteration: new(2),
					Status:            daguapi.NodeStatusWaiting,
					StatusLabel:       "waiting",
				},
				{
					// A step on hold has not opened its task yet.
					Step: daguapi.Step{
						Name:      "held",
						HumanTask: &daguapi.HumanTaskConfig{Prompt: "Confirm the rollout"},
					},
					Status:      daguapi.NodeStatusOnHold,
					StatusLabel: "on_hold",
				},
			},
		},
	}

	data, err := normalizeRunDetails(raw, runAddress{})
	require.NoError(t, err)

	steps, ok := data["steps"].([]map[string]any)
	require.True(t, ok)
	require.Equal(t, map[string]any{
		"prompt":    "Choose the release target",
		"form":      form,
		"iteration": 0,
	}, steps[0]["humanTask"])
	require.Equal(t, map[string]any{"prompt": "Confirm maintenance has started", "iteration": 0}, steps[1]["humanTask"])
	require.Equal(t, map[string]any{
		"prompt":    approvalPrompt,
		"input":     approvalInput,
		"required":  approvalInput,
		"iteration": 2,
	}, steps[2]["approval"])
	require.NotContains(t, steps[3], "humanTask")
}

// A run whose human-task input was accepted still reports itself as waiting
// until its retry is queued, with no step waiting on an operator.
func TestNormalizeRunDetailsFlagsPendingHumanTaskResume(t *testing.T) {
	t.Parallel()

	resumePending := true
	raw := daguapi.GetDAGRunDetails200JSONResponse{
		DagRunDetails: daguapi.DAGRunDetails{
			Name:                   "release",
			DagRunId:               "run-2",
			Status:                 daguapi.StatusWaiting,
			StatusLabel:            "waiting",
			HumanTaskResumePending: &resumePending,
			Nodes: []daguapi.Node{
				{
					Step: daguapi.Step{
						Name:      "release_review",
						HumanTask: &daguapi.HumanTaskConfig{Prompt: "Choose the release target"},
					},
					Status:      daguapi.NodeStatusSuccess,
					StatusLabel: "finished",
				},
			},
		},
	}

	data, err := normalizeRunDetails(raw, runAddress{})
	require.NoError(t, err)
	require.Equal(t, true, data["humanTaskResumePending"])

	steps, ok := data["steps"].([]map[string]any)
	require.True(t, ok)
	require.NotContains(t, steps[0], "humanTask")
}

// A run that fails before any step starts records why only on the run, so
// the run details must carry that error.
func TestNormalizeRunDetailsReportsRunError(t *testing.T) {
	t.Parallel()

	runErr := "command failed: fork/exec /tmp/dagu: no such file or directory"
	raw := daguapi.GetDAGRunDetails200JSONResponse{
		DagRunDetails: daguapi.DAGRunDetails{
			Name:        "release",
			DagRunId:    "run-3",
			Status:      daguapi.StatusFailed,
			StatusLabel: "failed",
			Error:       &runErr,
			Nodes: []daguapi.Node{
				{
					Step:        daguapi.Step{Name: "build"},
					Status:      daguapi.NodeStatusNotStarted,
					StatusLabel: "not_started",
				},
			},
		},
	}

	data, err := normalizeRunDetails(raw, runAddress{})
	require.NoError(t, err)
	require.Equal(t, runErr, data["error"])
}

func TestHasWaitingStep(t *testing.T) {
	t.Parallel()

	waitingHumanTask := daguapi.Node{
		Step:   daguapi.Step{Name: "release_review", HumanTask: &daguapi.HumanTaskConfig{Prompt: "Choose the release target"}},
		Status: daguapi.NodeStatusWaiting,
	}
	waitingApproval := daguapi.Node{
		Step:   daguapi.Step{Name: "deploy_gate", Approval: &daguapi.ApprovalConfig{}},
		Status: daguapi.NodeStatusWaiting,
	}
	answered := daguapi.Node{
		Step:   daguapi.Step{Name: "release_review", HumanTask: &daguapi.HumanTaskConfig{Prompt: "Choose the release target"}},
		Status: daguapi.NodeStatusSuccess,
	}

	tests := []struct {
		name  string
		nodes []daguapi.Node
		want  bool
	}{
		{name: "open human task", nodes: []daguapi.Node{answered, waitingHumanTask}, want: true},
		{name: "open approval gate", nodes: []daguapi.Node{answered, waitingApproval}, want: true},
		{name: "step on hold", nodes: []daguapi.Node{answered, {Status: daguapi.NodeStatusOnHold}}, want: true},
		// The run still reports itself as waiting here, but it resumes on its
		// own once the retry is queued, so there is nobody to prompt.
		{name: "answered with resume not yet queued", nodes: []daguapi.Node{answered}, want: false},
		{name: "no steps", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			run := daguapi.DAGRunDetails{Status: daguapi.StatusWaiting, Nodes: tt.nodes}
			require.Equal(t, tt.want, hasWaitingStep(run, false))
		})
	}
}

func TestNormalizeRunListIncludesTimestampsAndCursor(t *testing.T) {
	t.Parallel()

	cursor := "opaque-cursor"
	raw := daguapi.DAGRunsPageResponse{
		DagRuns: []daguapi.DAGRunSummary{
			{
				Name:        "etl",
				DagRunId:    "run-1",
				Status:      4,
				StatusLabel: "finished",
				StartedAt:   "2026-08-23T01:00:05Z",
				FinishedAt:  "2026-08-23T01:00:09Z",
			},
			{
				Name:        "etl",
				DagRunId:    "run-0",
				Status:      0,
				StatusLabel: "not started",
				StartedAt:   "-",
				FinishedAt:  "-",
			},
		},
		NextCursor: &cursor,
	}

	data, err := normalizeRunList(raw)
	require.NoError(t, err)
	require.Equal(t, cursor, data["nextCursor"])

	items, ok := data["items"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, items, 2)
	require.Equal(t, "2026-08-23T01:00:05Z", items[0]["startedAt"])
	require.Equal(t, "2026-08-23T01:00:09Z", items[0]["finishedAt"])
	require.NotContains(t, items[1], "startedAt")
	require.NotContains(t, items[1], "finishedAt")
}

// Fire times keep the offset of the zone each schedule runs in, so an agent
// can read the wall-clock time a run starts.
func TestNormalizeDAGDetailsIncludesUpcomingRuns(t *testing.T) {
	t.Parallel()

	tokyo := time.FixedZone("JST", 9*60*60)
	raw := daguapi.GetDAGDetails200JSONResponse{
		Dag: &daguapi.DAGDetails{
			Name:     "payroll",
			Schedule: &[]daguapi.Schedule{{Expression: "CRON_TZ=Asia/Tokyo 0 9 25 * *"}},
			UpcomingRuns: &[]daguapi.UpcomingRun{
				{Time: time.Date(2027, 1, 25, 9, 0, 0, 0, tokyo), Timezone: "Asia/Tokyo"},
				{Time: time.Date(2027, 2, 25, 9, 0, 0, 0, tokyo), Timezone: "Asia/Tokyo"},
			},
		},
	}

	data, err := normalizeDAGDetails(raw, "payroll")
	require.NoError(t, err)
	require.Equal(t, []string{"2027-01-25T09:00:00+09:00", "2027-02-25T09:00:00+09:00"}, data["upcomingRuns"])
}

func TestNormalizeDAGListIncludesSummaryFields(t *testing.T) {
	t.Parallel()

	description := "Nightly ETL"
	nextRun := time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)
	restartPolicy := daguapi.RestartPolicyAlways
	raw := daguapi.ListDAGs200JSONResponse{
		Dags: []daguapi.DAGFile{
			{
				FileName: "etl",
				Dag: daguapi.DAG{
					Name:        "etl",
					Description: &description,
					Schedule:    &[]daguapi.Schedule{{Expression: "0 2 * * *"}},
				},
				Suspended: true,
				NextRun:   &nextRun,
				LatestDAGRun: daguapi.DAGRunSummary{
					Name:        "etl",
					DagRunId:    "run-1",
					Status:      2,
					StatusLabel: "failed",
					StartedAt:   "2026-08-23T02:00:00Z",
					FinishedAt:  "2026-08-23T02:00:05Z",
				},
			},
			{FileName: "never-ran", Dag: daguapi.DAG{Name: "never-ran"}},
			{FileName: "worker", Dag: daguapi.DAG{Name: "worker", RestartPolicy: &restartPolicy}},
		},
		Pagination: daguapi.Pagination{CurrentPage: 1, TotalPages: 1, TotalRecords: 3},
	}

	data, err := normalizeDAGList(raw)
	require.NoError(t, err)
	require.Equal(t, daguapi.Pagination{CurrentPage: 1, TotalPages: 1, TotalRecords: 3}, data["pagination"])

	items, ok := data["items"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, items, 3)

	require.Equal(t, "etl", items[0]["name"])
	require.Equal(t, description, items[0]["description"])
	require.Equal(t, []string{"0 2 * * *"}, items[0]["schedule"])
	require.Equal(t, true, items[0]["suspended"])
	require.Equal(t, "2026-08-24T02:00:00Z", items[0]["nextRun"])
	latest, ok := items[0]["latestRun"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "run-1", latest["dagRunId"])
	require.Equal(t, "dagu://runs/etl/run-1", latest["uri"])

	require.Equal(t, "never-ran", items[1]["name"])
	require.NotContains(t, items[1], "latestRun")
	require.NotContains(t, items[1], "description")
	require.NotContains(t, items[1], "restartPolicy")

	require.Equal(t, "always", items[2]["restartPolicy"])
}

func TestRunLogsURIWithQueryPreservesQuery(t *testing.T) {
	t.Parallel()

	require.Equal(t,
		"dagu://runs/demo%20dag/run%2F1/logs?node=step%201&tail=true",
		runLogsURIWithQuery("demo dag", "run/1", "node=step%201&tail=true"),
	)
}

func TestWatchStateObserve(t *testing.T) {
	t.Parallel()

	type poll struct {
		status int
		notify bool
		stop   bool
	}
	tests := []struct {
		name  string
		polls []poll
	}{
		{
			name: "a checkpoint is announced once, not once per poll",
			polls: []poll{
				{status: int(ir.Running)},
				{status: int(ir.Waiting), notify: true},
				{status: int(ir.Waiting)},
				{status: int(ir.Waiting)},
			},
		},
		{
			name: "a second checkpoint is announced after the run resumes",
			polls: []poll{
				{status: int(ir.Waiting), notify: true},
				{status: int(ir.Running)},
				{status: int(ir.Waiting), notify: true},
			},
		},
		{
			name: "a resumed run still reports its terminal state",
			polls: []poll{
				{status: int(ir.Waiting), notify: true},
				{status: int(ir.Running)},
				{status: int(ir.Succeeded), notify: true, stop: true},
			},
		},
		{
			name: "pre-terminal states stay silent",
			polls: []poll{
				{status: int(ir.NotStarted)},
				{status: int(ir.Queued)},
				{status: int(ir.Running)},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var state watchState
			for i, p := range tt.polls {
				notify, stop := state.observe(p.status)
				require.Equalf(t, p.notify, notify, "poll %d notify", i)
				require.Equalf(t, p.stop, stop, "poll %d stop", i)
			}
		})
	}
}

func TestWatchStateObserveStopsOnEveryTerminalStatus(t *testing.T) {
	t.Parallel()

	for _, status := range []ir.Status{ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected} {
		var state watchState
		notify, stop := state.observe(int(status))
		require.Truef(t, notify, "%s must be announced", status)
		require.Truef(t, stop, "%s must end the watch", status)
	}
}

func TestRunWatcherStopsAfterPersistentErrors(t *testing.T) {
	t.Parallel()

	const uri = "dagu://runs/missing/run-1"
	svc := &Service{
		watchers:          map[string]*resourceWatcher{uri: {id: 1}},
		watchPollInterval: 10 * time.Millisecond,
		watchMaxErrors:    2,
	}

	ctx, cancel := context.WithTimeout(context.Background(), testConnectTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.watchRunResource(ctx, uri, 1)
	}()

	require.Eventually(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		_, ok := svc.watchers[uri]
		return !ok
	}, time.Second, 10*time.Millisecond)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("run watcher did not exit after persistent polling errors")
	}
}

func connectTestClient(t *testing.T, ctx context.Context, server *mcpsdk.Server) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "dagu-mcp-test", Version: "v0.0.0"}, nil)
	return connectClient(t, ctx, server, client)
}

func connectClient(t *testing.T, ctx context.Context, server *mcpsdk.Server, client *mcpsdk.Client) *mcpsdk.ClientSession {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, testConnectTimeout)
	t.Cleanup(cancel)

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })

	clientSession, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })

	return clientSession
}

func findTool(t *testing.T, tools []*mcpsdk.Tool, name string) *mcpsdk.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func findResource(t *testing.T, resources []*mcpsdk.Resource, uri string) *mcpsdk.Resource {
	t.Helper()
	for _, resource := range resources {
		if resource.URI == uri {
			return resource
		}
	}
	t.Fatalf("resource %q not found", uri)
	return nil
}

func TestForeachResourceURIs(t *testing.T) {
	t.Parallel()

	addr := runAddress{name: "demo dag", dagRunID: "run/1"}
	for _, tc := range []struct {
		uri        string
		target     string
		subRunID   string
		item       string
		bodyStep   string
		linkName   string
		queryAllow bool
	}{
		{uri: addr.foreachItemsURI("each"), target: readTargetForeachItems, linkName: "dag_run_foreach_items", queryAllow: true},
		{uri: addr.foreachItemURI("each", "2.inner.0"), target: readTargetForeachItem, item: "2.inner.0", linkName: "dag_run_foreach_item"},
		{uri: addr.foreachStepLogURI("each", "0", "body step"), target: readTargetStepLog, item: "0", bodyStep: "body step", linkName: "dag_run_foreach_step_log", queryAllow: true},
		{uri: addr.subRunAddress("child").foreachItemsURI("each"), target: readTargetForeachItems, subRunID: "child", linkName: "sub_dag_run_foreach_items", queryAllow: true},
		{uri: addr.subRunAddress("child").foreachStepLogURI("each", "0", "body"), target: readTargetStepLog, subRunID: "child", item: "0", bodyStep: "body", linkName: "sub_dag_run_foreach_step_log", queryAllow: true},
	} {
		input, readErr := parseReadResourceURI(tc.uri, false)
		require.Nil(t, readErr, tc.uri)
		require.Equal(t, tc.target, input.Target, tc.uri)
		require.Equal(t, "demo dag", input.Name)
		require.Equal(t, "run/1", input.DAGRunID)
		require.Equal(t, tc.subRunID, input.SubRunID)
		require.Equal(t, "each", input.StepName)
		require.Equal(t, tc.item, input.Item)
		require.Equal(t, tc.bodyStep, input.BodyStepName)
		require.Equal(t, tc.uri, input.URI)

		links := readResourceLinks(tc.uri)
		require.Len(t, links, 1)
		require.Equal(t, tc.linkName, links[0].name)

		_, readErr = parseReadResourceURI(tc.uri+"?page=2", false)
		require.Equal(t, tc.queryAllow && tc.target == readTargetForeachItems, readErr == nil, tc.uri)
	}

	// Target mode builds the same URIs and insists on item and bodyStepName together.
	input, readErr := parseReadToolInput(json.RawMessage(`{"target":"foreach_items","name":"demo dag","dagRunId":"run/1","stepName":"each","query":"status=failed&perPage=10"}`), false)
	require.Nil(t, readErr)
	require.Equal(t, addr.foreachItemsURI("each")+"?status=failed&perPage=10", input.URI)
	query := foreachItemsQuery(input.Query)
	require.Equal(t, "failed", query.Status)
	require.Equal(t, 10, query.PerPage)

	input, readErr = parseReadToolInput(json.RawMessage(`{"target":"step_log","name":"demo dag","dagRunId":"run/1","stepName":"each","item":"0","bodyStepName":"body step"}`), false)
	require.Nil(t, readErr)
	require.Equal(t, addr.foreachStepLogURI("each", "0", "body step"), input.URI)

	for _, raw := range []string{
		`{"target":"step_log","name":"demo","dagRunId":"run-1","stepName":"each","item":"0"}`,
		`{"target":"step_log","name":"demo","dagRunId":"run-1","stepName":"each","bodyStepName":"body"}`,
		`{"target":"foreach_item","name":"demo","dagRunId":"run-1","stepName":"each"}`,
		`{"target":"foreach_items","name":"demo","dagRunId":"run-1"}`,
		`{"target":"foreach_items","name":"demo","dagRunId":"run-1","stepName":"each","query":"status=weird"}`,
		`{"target":"foreach_items","name":"demo","dagRunId":"run-1","stepName":"each","query":"perPage=501"}`,
		`{"target":"run","name":"demo","dagRunId":"run-1","item":"0"}`,
	} {
		_, readErr := parseReadToolInput(json.RawMessage(raw), false)
		require.NotNil(t, readErr, raw)
		require.Equal(t, readErrorInvalidToolInput, readErr.Code, raw)
	}
}

func runOutputs(attemptID string, values map[string]string) *ir.DAGRunOutputs {
	return &ir.DAGRunOutputs{Metadata: ir.OutputsMetadata{AttemptID: attemptID}, Outputs: values}
}

func TestBoundedRunOutputs(t *testing.T) {
	t.Parallel()

	require.Nil(t, boundedRunOutputs(nil, "a1", nil))
	require.Nil(t, boundedRunOutputs(runOutputs("a1", map[string]string{}), "a1", nil))

	require.Equal(t, map[string]any{"outputs": map[string]string{"count": "3", "greeting": "hello"}},
		boundedRunOutputs(runOutputs("a1", map[string]string{"greeting": "hello", "count": "3"}), "a1", nil))

	require.Equal(t, map[string]any{"outputsError": "outputs could not be read"},
		boundedRunOutputs(nil, "a1", errors.New("error reading outputs: open /data/outputs.json: permission denied")))

	// Outputs of another attempt are not the returned attempt's outputs.
	fields := boundedRunOutputs(runOutputs("a2", map[string]string{"greeting": "hello"}), "a1", nil)
	require.NotContains(t, fields, "outputs")
	require.Contains(t, fields["outputsError"], "attempt a2")
}

// A value over a limit is left out whole and counted; the values kept are
// never cut.
func TestBoundedRunOutputsLimits(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("x", runOutputValueMaxBytes+1)
	fields := boundedRunOutputs(runOutputs("", map[string]string{"big": big, "small": "ok"}), "a1", nil)
	require.Equal(t, map[string]any{"outputs": map[string]string{"small": "ok"}, "outputsOmitted": 1}, fields)

	many := make(map[string]string)
	for i := range runOutputsMaxCount + 5 {
		many[fmt.Sprintf("k%03d", i)] = "v"
	}
	fields = boundedRunOutputs(runOutputs("a1", many), "a1", nil)
	require.Len(t, fields["outputs"], runOutputsMaxCount)
	require.Equal(t, 5, fields["outputsOmitted"])

	value := strings.Repeat("y", runOutputValueMaxBytes)
	large := make(map[string]string)
	for i := range 10 {
		large[fmt.Sprintf("k%d", i)] = value
	}
	fields = boundedRunOutputs(runOutputs("a1", large), "a1", nil)
	kept := fields["outputs"].(map[string]string)
	total := 0
	for key, v := range kept {
		require.Equal(t, value, v)
		total += len(key) + len(v)
	}
	require.LessOrEqual(t, total, runOutputsMaxBytes)
	require.Equal(t, 10-len(kept), fields["outputsOmitted"])

	// When no value fits, there is no outputs field, only the count.
	fields = boundedRunOutputs(runOutputs("a1", map[string]string{"big": big}), "a1", nil)
	require.Equal(t, map[string]any{"outputsOmitted": 1}, fields)
}

// A run resource keeps the REST body and adds the output fields next to
// dagRunDetails. Without outputs, or for an unexpected response, the body is
// returned as it is.
func TestWithRunOutputs(t *testing.T) {
	t.Parallel()

	attemptID := "a1"
	details := daguapi.GetDAGRunDetails200JSONResponse{DagRunDetails: daguapi.DAGRunDetails{AttemptId: &attemptID}}

	require.Equal(t, details, withRunOutputs(frontendapi.DAGRunDetailsWithOutputs{Details: details}))
	require.Equal(t, "other", withRunOutputs(frontendapi.DAGRunDetailsWithOutputs{
		Details: "other",
		Outputs: runOutputs("a1", map[string]string{"greeting": "hello"}),
	}))

	require.Equal(t, map[string]any{
		"dagRunDetails": details.DagRunDetails,
		"outputs":       map[string]string{"greeting": "hello"},
	}, withRunOutputs(frontendapi.DAGRunDetailsWithOutputs{
		Details: details,
		Outputs: runOutputs("a1", map[string]string{"greeting": "hello"}),
	}))
}
