// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	testhelper "github.com/dagucloud/dagu/v2/internal/test"
	workspacepkg "github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuntimeProfilesAPI_CreateSetEntriesDoesNotReturnPlaintext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api, profileStore, secretStore := newRuntimeProfilesTestAPI(t)

	resp, err := api.CreateRuntimeProfile(ctx, apigen.CreateRuntimeProfileRequestObject{
		Body: &apigen.CreateRuntimeProfileRequest{
			Name:        "local",
			Description: new("Local development"),
			Protected:   new(true),
		},
	})
	require.NoError(t, err)
	created, ok := resp.(apigen.CreateRuntimeProfile201JSONResponse)
	require.True(t, ok)
	assert.Equal(t, "local", created.Name)
	assert.Equal(t, apigen.RuntimeProfileStatusActive, created.Status)
	assert.True(t, created.Protected)

	variableResp, err := api.SetRuntimeProfileVariable(ctx, apigen.SetRuntimeProfileVariableRequestObject{
		ProfileName: "local",
		Key:         "LOG_LEVEL",
		Body: &apigen.SetRuntimeProfileVariableRequest{
			Value: "debug",
		},
	})
	require.NoError(t, err)
	_, ok = variableResp.(apigen.SetRuntimeProfileVariable200JSONResponse)
	require.True(t, ok)

	plainSecret := "profile-secret-value"
	secretResp, err := api.SetRuntimeProfileSecret(ctx, apigen.SetRuntimeProfileSecretRequestObject{
		ProfileName: "local",
		Key:         "DB_PASSWORD",
		Body: &apigen.SetRuntimeProfileSecretRequest{
			Value: &plainSecret,
		},
	})
	require.NoError(t, err)
	withSecret, ok := secretResp.(apigen.SetRuntimeProfileSecret200JSONResponse)
	require.True(t, ok)
	assert.NotContains(t, mustJSON(t, withSecret), plainSecret)

	require.Len(t, withSecret.Entries, 2)
	entryByKey := map[string]apigen.RuntimeProfileEntryResponse{}
	for _, entry := range withSecret.Entries {
		entryByKey[entry.Key] = entry
	}
	assert.Equal(t, apigen.RuntimeProfileEntryKindVariable, entryByKey["LOG_LEVEL"].Kind)
	require.NotNil(t, entryByKey["LOG_LEVEL"].Value)
	assert.Equal(t, "debug", *entryByKey["LOG_LEVEL"].Value)
	assert.Equal(t, apigen.RuntimeProfileEntryKindSecret, entryByKey["DB_PASSWORD"].Kind)
	assert.Nil(t, entryByKey["DB_PASSWORD"].Value)
	require.NotNil(t, entryByKey["DB_PASSWORD"].SecretId)

	resolved, version, err := secretStore.ResolveValue(ctx, *entryByKey["DB_PASSWORD"].SecretId)
	require.NoError(t, err)
	assert.Equal(t, plainSecret, resolved)
	assert.Equal(t, 1, version.Version)

	stored, err := profileStore.GetByName(ctx, "local")
	require.NoError(t, err)
	require.Len(t, stored.Entries, 2)

	listResp, err := api.ListRuntimeProfiles(ctx, apigen.ListRuntimeProfilesRequestObject{})
	require.NoError(t, err)
	listed, ok := listResp.(apigen.ListRuntimeProfiles200JSONResponse)
	require.True(t, ok)
	require.Len(t, listed.Profiles, 1)
	assert.NotContains(t, mustJSON(t, listed), plainSecret)
}

func TestRuntimeProfilesAPI_RejectsReservedDaguKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api, _, _ := newRuntimeProfilesTestAPI(t)

	resp, err := api.CreateRuntimeProfile(ctx, apigen.CreateRuntimeProfileRequestObject{
		Body: &apigen.CreateRuntimeProfileRequest{Name: "local"},
	})
	require.NoError(t, err)
	_, ok := resp.(apigen.CreateRuntimeProfile201JSONResponse)
	require.True(t, ok)

	setResp, err := api.SetRuntimeProfileVariable(ctx, apigen.SetRuntimeProfileVariableRequestObject{
		ProfileName: "local",
		Key:         "DAGU_HOME",
		Body: &apigen.SetRuntimeProfileVariableRequest{
			Value: "/tmp/dagu",
		},
	})
	require.NoError(t, err)
	rejected, ok := setResp.(apigen.SetRuntimeProfileVariable400JSONResponse)
	require.True(t, ok)
	assert.Contains(t, rejected.Message, "reserved")
}

func TestRuntimeProfilesAPI_GlobalDefaultsUseProfileStoreAndMaskSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api, profileStore, secretStore := newRuntimeProfilesTestAPI(t)

	getResp, err := api.GetGlobalRuntimeProfileDefaults(ctx, apigen.GetGlobalRuntimeProfileDefaultsRequestObject{})
	require.NoError(t, err)
	virtualDefaults, ok := getResp.(apigen.GetGlobalRuntimeProfileDefaults200JSONResponse)
	require.True(t, ok)
	assert.Equal(t, "_global", virtualDefaults.Name)
	assert.Equal(t, apigen.InheritedRuntimeProfileScopeGlobal, virtualDefaults.Scope)
	assert.Nil(t, virtualDefaults.Id)
	assert.Empty(t, virtualDefaults.Entries)

	variableResp, err := api.SetGlobalRuntimeProfileDefaultVariable(ctx, apigen.SetGlobalRuntimeProfileDefaultVariableRequestObject{
		Key: "LOG_LEVEL",
		Body: &apigen.SetRuntimeProfileVariableRequest{
			Value: "debug",
		},
	})
	require.NoError(t, err)
	_, ok = variableResp.(apigen.SetGlobalRuntimeProfileDefaultVariable200JSONResponse)
	require.True(t, ok)

	plainSecret := "global-default-secret"
	secretResp, err := api.SetGlobalRuntimeProfileDefaultSecret(ctx, apigen.SetGlobalRuntimeProfileDefaultSecretRequestObject{
		Key: "DB_PASSWORD",
		Body: &apigen.SetRuntimeProfileSecretRequest{
			Value: &plainSecret,
		},
	})
	require.NoError(t, err)
	withSecret, ok := secretResp.(apigen.SetGlobalRuntimeProfileDefaultSecret200JSONResponse)
	require.True(t, ok)
	assert.NotContains(t, mustJSON(t, withSecret), plainSecret)

	require.Len(t, withSecret.Entries, 2)
	entryByKey := map[string]apigen.RuntimeProfileEntryResponse{}
	for _, entry := range withSecret.Entries {
		entryByKey[entry.Key] = entry
	}
	assert.Equal(t, apigen.RuntimeProfileEntryKindVariable, entryByKey["LOG_LEVEL"].Kind)
	assert.Equal(t, apigen.RuntimeProfileEntryKindSecret, entryByKey["DB_PASSWORD"].Kind)
	assert.Nil(t, entryByKey["DB_PASSWORD"].Value)

	globalRef := profile.GlobalInheritedRef()
	stored, err := profileStore.GetInherited(ctx, globalRef)
	require.NoError(t, err)
	require.Len(t, stored.Entries, 2)

	sec, err := secretStore.GetByRef(ctx, "", globalRef.SecretRef("DB_PASSWORD"))
	require.NoError(t, err)
	resolved, _, err := secretStore.ResolveValue(ctx, sec.ID)
	require.NoError(t, err)
	assert.Equal(t, plainSecret, resolved)

	listResp, err := api.ListRuntimeProfiles(ctx, apigen.ListRuntimeProfilesRequestObject{})
	require.NoError(t, err)
	listed, ok := listResp.(apigen.ListRuntimeProfiles200JSONResponse)
	require.True(t, ok)
	assert.Empty(t, listed.Profiles)

	deleteResp, err := api.DeleteGlobalRuntimeProfileDefaultEntry(ctx, apigen.DeleteGlobalRuntimeProfileDefaultEntryRequestObject{
		Key: "LOG_LEVEL",
	})
	require.NoError(t, err)
	_, ok = deleteResp.(apigen.DeleteGlobalRuntimeProfileDefaultEntry204Response)
	require.True(t, ok)
}

func TestRuntimeProfilesAPI_WorkspaceDefaultsUseProfileStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	profileStore, err := persiststore.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor("test-key-for-workspace-runtime-profile-defaults")
	require.NoError(t, err)
	secretStore, err := persiststore.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)
	workspaceStore, err := persiststore.NewWorkspaceStore(backend.Collection("workspaces"))
	require.NoError(t, err)
	require.NoError(t, workspaceStore.Create(ctx, workspacepkg.NewWorkspace("ops", "")))

	api := newRuntimeProfilesTestAPIWithStoresAndOptions(
		t,
		profileStore,
		secretStore,
		apiv1.WithWorkspaceStore(workspaceStore),
	)

	workspaceName := apigen.WorkspaceName("ops")
	variableResp, err := api.SetWorkspaceRuntimeProfileDefaultVariable(ctx, apigen.SetWorkspaceRuntimeProfileDefaultVariableRequestObject{
		WorkspaceName: workspaceName,
		Key:           "LOG_LEVEL",
		Body: &apigen.SetRuntimeProfileVariableRequest{
			Value: "info",
		},
	})
	require.NoError(t, err)
	updated, ok := variableResp.(apigen.SetWorkspaceRuntimeProfileDefaultVariable200JSONResponse)
	require.True(t, ok)
	assert.Equal(t, "_workspaces/ops", updated.Name)
	assert.Equal(t, apigen.InheritedRuntimeProfileScopeWorkspace, updated.Scope)
	require.NotNil(t, updated.Workspace)
	assert.Equal(t, "ops", *updated.Workspace)

	ref, err := profile.WorkspaceInheritedRef("ops")
	require.NoError(t, err)
	stored, err := profileStore.GetInherited(ctx, ref)
	require.NoError(t, err)
	require.Len(t, stored.Entries, 1)
	assert.Equal(t, "LOG_LEVEL", stored.Entries[0].Key)

	listResp, err := api.ListRuntimeProfiles(ctx, apigen.ListRuntimeProfilesRequestObject{})
	require.NoError(t, err)
	listed, ok := listResp.(apigen.ListRuntimeProfiles200JSONResponse)
	require.True(t, ok)
	assert.Empty(t, listed.Profiles)
}

func TestRuntimeProfilesAPI_WorkspaceDefaultProfileSetGetClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	profileStore, err := persiststore.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor("test-key-for-workspace-default-profile")
	require.NoError(t, err)
	secretStore, err := persiststore.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)
	workspaceStore, err := persiststore.NewWorkspaceStore(backend.Collection("workspaces"))
	require.NoError(t, err)
	require.NoError(t, workspaceStore.Create(ctx, workspacepkg.NewWorkspace("ops", "")))

	local, err := profile.New(profile.CreateInput{Name: "local"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, local))
	disabled, err := profile.New(profile.CreateInput{Name: "disabled"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, disabled.SetStatus(profile.StatusDisabled, "test", time.Now()))
	require.NoError(t, profileStore.Create(ctx, disabled))

	api := newRuntimeProfilesTestAPIWithStoresAndOptions(
		t,
		profileStore,
		secretStore,
		apiv1.WithWorkspaceStore(workspaceStore),
	)

	defaultProfile := "local"
	workspaceName := apigen.WorkspaceName("ops")
	resp, err := api.UpdateWorkspaceRuntimeProfileDefaults(ctx, apigen.UpdateWorkspaceRuntimeProfileDefaultsRequestObject{
		WorkspaceName: workspaceName,
		Body: &apigen.UpdateInheritedRuntimeProfileRequest{
			DefaultProfile: &defaultProfile,
		},
	})
	require.NoError(t, err)
	updated, ok := resp.(apigen.UpdateWorkspaceRuntimeProfileDefaults200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, updated.DefaultProfile)
	assert.Equal(t, "local", *updated.DefaultProfile)

	getResp, err := api.GetWorkspaceRuntimeProfileDefaults(ctx, apigen.GetWorkspaceRuntimeProfileDefaultsRequestObject{
		WorkspaceName: workspaceName,
	})
	require.NoError(t, err)
	got, ok := getResp.(apigen.GetWorkspaceRuntimeProfileDefaults200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, got.DefaultProfile)
	assert.Equal(t, "local", *got.DefaultProfile)

	ref, err := profile.WorkspaceInheritedRef("ops")
	require.NoError(t, err)
	stored, err := profileStore.GetInherited(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, "local", stored.DefaultProfile)

	emptyProfile := ""
	clearResp, err := api.UpdateWorkspaceRuntimeProfileDefaults(ctx, apigen.UpdateWorkspaceRuntimeProfileDefaultsRequestObject{
		WorkspaceName: workspaceName,
		Body: &apigen.UpdateInheritedRuntimeProfileRequest{
			DefaultProfile: &emptyProfile,
		},
	})
	require.NoError(t, err)
	cleared, ok := clearResp.(apigen.UpdateWorkspaceRuntimeProfileDefaults200JSONResponse)
	require.True(t, ok)
	assert.Nil(t, cleared.DefaultProfile)

	stored, err = profileStore.GetInherited(ctx, ref)
	require.NoError(t, err)
	assert.Empty(t, stored.DefaultProfile)

	globalResp, err := api.UpdateGlobalRuntimeProfileDefaults(ctx, apigen.UpdateGlobalRuntimeProfileDefaultsRequestObject{
		Body: &apigen.UpdateInheritedRuntimeProfileRequest{
			DefaultProfile: &defaultProfile,
		},
	})
	require.NoError(t, err)
	_, ok = globalResp.(apigen.UpdateGlobalRuntimeProfileDefaults400JSONResponse)
	require.True(t, ok)
	_, err = profileStore.GetInherited(ctx, profile.GlobalInheritedRef())
	require.ErrorIs(t, err, profile.ErrNotFound)

	for _, tt := range []struct {
		name       string
		profile    string
		httpStatus int
	}{
		{name: "missing", profile: "missing", httpStatus: http.StatusNotFound},
		{name: "disabled", profile: "disabled", httpStatus: http.StatusBadRequest},
		{name: "invalid", profile: "bad/name", httpStatus: http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err = api.UpdateWorkspaceRuntimeProfileDefaults(ctx, apigen.UpdateWorkspaceRuntimeProfileDefaultsRequestObject{
				WorkspaceName: workspaceName,
				Body: &apigen.UpdateInheritedRuntimeProfileRequest{
					DefaultProfile: &tt.profile,
				},
			})
			var serviceErr *apiv1.Error
			require.True(t, errors.As(err, &serviceErr))
			assert.Equal(t, tt.httpStatus, serviceErr.HTTPStatus)
		})
	}
}

func TestRuntimeProfilesAPI_WorkspaceDefaultsAuthorizeBeforeWorkspaceLookup(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	viewerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "profile-viewer", "viewerpass1", apigen.UserRoleViewer,
	)

	server.Client().Post("/api/v1/workspaces", apigen.CreateWorkspaceRequest{
		Name: "ops",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Get("/api/v1/profiles/_workspaces/ops").
		WithBearerToken(viewerToken).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get("/api/v1/profiles/_workspaces/missing").
		WithBearerToken(viewerToken).ExpectStatus(http.StatusForbidden).Send(t)
}

func TestRuntimeProfilesAPI_CopyProtected(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	managerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "copy-manager", "managerpass1", apigen.UserRoleManager,
	)
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:        "prod",
		Description: new("Production profile"),
		Protected:   new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Patch("/api/v1/profiles/prod", apigen.UpdateRuntimeProfileJSONRequestBody{
		Status: new(apigen.RuntimeProfileStatusDisabled),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Put("/api/v1/profiles/prod/variables/LOG_LEVEL", apigen.SetRuntimeProfileVariableJSONRequestBody{
		Value: "debug",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Put("/api/v1/profiles/prod/secrets/API_TOKEN", apigen.SetRuntimeProfileSecretJSONRequestBody{
		Value: new("test-secret"),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	request := apigen.CopyRuntimeProfileJSONRequestBody{
		Name:      "staging",
		Protected: new(false),
	}
	const copyPath = "/api/v1/profiles/prod/copies"
	server.Client().Post(copyPath, request).
		WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)
	response := server.Client().Post(copyPath, request).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	var copied apigen.RuntimeProfileResponse
	response.Unmarshal(t, &copied)
	assert.Equal(t, "staging", copied.Name)
	assert.True(t, copied.Protected)
	assert.Equal(t, new("Production profile"), copied.Description)
	assert.Equal(t, apigen.RuntimeProfileStatusDisabled, copied.Status)
	require.Len(t, copied.Entries, 1)
	assert.Equal(t, "LOG_LEVEL", copied.Entries[0].Key)
	assert.Equal(t, apigen.RuntimeProfileEntryKindVariable, copied.Entries[0].Kind)
	assert.Equal(t, new("debug"), copied.Entries[0].Value)

	var source apigen.RuntimeProfileResponse
	server.Client().Get("/api/v1/profiles/prod").WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &source)
	assert.NotEqual(t, source.Id, copied.Id)
	assert.Len(t, source.Entries, 2)

	server.Client().Post(copyPath, request).
		WithBearerToken(adminToken).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Post("/api/v1/profiles/missing/copies", request).
		WithBearerToken(adminToken).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestRuntimeProfilesAPI_ProtectedProfileUseRequiresAdmin(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	managerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "profile-manager", "managerpass1", apigen.UserRoleManager,
	)
	operatorToken := createRuntimeProfileUserToken(
		t, server, adminToken, "profile-operator", "operatorpass1", apigen.UserRoleOperator,
	)

	dagName := "protected_profile_run_dag"
	spec := `
steps:
  - name: main
    run: echo runtime profile
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name: "local",
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	localProfile := apigen.RuntimeProfileOverride("local")
	managerRunID := "manager-unprotected-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &managerRunID,
		Profile:  &localProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusOK).Send(t)

	operatorRunID := "operator-unprotected-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &operatorRunID,
		Profile:  &localProfile,
	}).WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)

	protectedProfile := apigen.RuntimeProfileOverride("prod")
	forbiddenRunID := "manager-protected-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &forbiddenRunID,
		Profile:  &protectedProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	adminRunID := "admin-protected-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &adminRunID,
		Profile:  &protectedProfile,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
}

// A backfill runs every slot with its profile, so naming a protected profile
// needs an administrator, as it does for a single run. The DAG's saved
// default needs none, protected or not: an administrator already chose it.
func TestRuntimeProfilesAPI_ProtectedProfileBackfillRequiresAdmin(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	operatorToken := createRuntimeProfileUserToken(
		t, server, adminToken, "backfill-operator", "operatorpass1", apigen.UserRoleOperator,
	)

	dagName := "protected_profile_backfill_dag"
	spec := `
schedule: "0 2 * * *"
steps:
  - name: main
    run: echo backfill
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name: "local",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	backfill := func(token, profile string, status int) {
		t.Helper()
		from, to := "2025-10-01T00:00:00Z", "2025-10-02T23:00:00Z"
		override := apigen.RuntimeProfileOverride(profile)
		server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/backfills", dagName), apigen.BackfillRequest{
			From:    &from,
			To:      &to,
			DryRun:  new(true),
			Profile: &override,
		}).WithBearerToken(token).ExpectStatus(status).Send(t)
	}

	backfill(operatorToken, "", http.StatusOK)
	backfill(operatorToken, "local", http.StatusOK)
	backfill(operatorToken, "prod", http.StatusForbidden)
	backfill(adminToken, "prod", http.StatusOK)
	backfill(operatorToken, "missing", http.StatusNotFound)

	prod := apigen.RuntimeProfileName("prod")
	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &prod,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
	backfill(operatorToken, "", http.StatusOK)
	backfill(operatorToken, "prod", http.StatusForbidden)
	server.Client().Get(fmt.Sprintf("/api/v1/dags/%s/slots?from=2025-10-01&to=2025-10-02", dagName)).
		WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)
}

func TestRuntimeProfilesAPI_DAGDefaultProfile(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	managerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "default-profile-manager", "managerpass1", apigen.UserRoleManager,
	)
	operatorToken := createRuntimeProfileUserToken(
		t, server, adminToken, "default-profile-operator", "operatorpass1", apigen.UserRoleOperator,
	)

	dagName := "default_profile_dag"
	spec := `
steps:
  - name: main
    run: echo default profile
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name: "local",
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)
	protected := true
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: &protected,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	localProfile := apigen.RuntimeProfileName("local")
	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &localProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusOK).Send(t)

	var settings apigen.DAGSettings
	server.Client().Get(fmt.Sprintf("/api/v1/dags/%s/settings", dagName)).
		WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &settings)
	require.NotNil(t, settings.Profile)
	assert.Equal(t, "local", *settings.Profile)

	protectedProfile := apigen.RuntimeProfileName("prod")
	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &protectedProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &protectedProfile,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	defaultRunID := "uses-protected-default"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &defaultRunID,
	}).WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)
	defaultStatus := waitForStoredDAGRunStatus(t, server, dagName, defaultRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.ProfileName == "prod"
	})
	assert.Equal(t, "prod", defaultStatus.ProfileName)

	noProfile := apigen.RuntimeProfileOverride("")
	noProfileRunID := "bypasses-default-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &noProfileRunID,
		Profile:  &noProfile,
	}).WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)
	noProfileStatus := waitForStoredDAGRunStatus(t, server, dagName, noProfileRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.DAGRunID == noProfileRunID
	})
	assert.Empty(t, noProfileStatus.ProfileName)
}

// The default profile that workspace ops names applies to a started run of
// a DAG labelled with ops only while namespaces are off.
func TestRuntimeProfilesAPI_WorkspaceDefaultProfileNeedsNamespacesOff(t *testing.T) {
	t.Parallel()

	for namespacesOn, want := range map[bool]string{false: "prod", true: ""} {
		t.Run(fmt.Sprintf("NamespacesOn=%t", namespacesOn), func(t *testing.T) {
			t.Parallel()

			server := testhelper.SetupServer(t, testhelper.WithConfigMutator(func(cfg *config.Config) {
				cfg.NamespacesEnabled = namespacesOn
			}))
			server.Client().Post("/api/v1/workspaces", apigen.CreateWorkspaceJSONRequestBody{Name: "ops"}).
				ExpectStatus(http.StatusCreated).Send(t)
			server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{Name: "prod"}).
				ExpectStatus(http.StatusCreated).Send(t)
			server.Client().Patch("/api/v1/profiles/_workspaces/ops", apigen.UpdateWorkspaceRuntimeProfileDefaultsJSONRequestBody{
				DefaultProfile: new("prod"),
			}).ExpectStatus(http.StatusOK).Send(t)
			const dagName = "workspace-default-profile"
			spec := "labels: [workspace=ops]\nsteps:\n  - run: echo ok\n"
			server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
				ExpectStatus(http.StatusCreated).Send(t)

			var started apigen.ExecuteDAG200JSONResponse
			server.Client().Post("/api/v1/dags/"+dagName+"/start", apigen.ExecuteDAGJSONRequestBody{}).
				ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
			status := waitForStoredDAGRunStatus(t, server, dagName, started.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
				return status.Status == ir.Succeeded
			})
			assert.Equal(t, want, status.ProfileName)
		})
	}
}

// A run of an unsaved edit takes the default profile of the DAG file it is a
// draft of, as a start of that file would, also a protected one without an
// administrator. Without draftOf it runs without a profile.
func TestRuntimeProfilesAPI_DraftUsesTheDefaultProfileOfItsFile(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	developerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "draft-profile-developer", "developerpass1", apigen.UserRoleDeveloper,
	)

	dagName := "draft_profile_dag"
	spec := `
steps:
  - name: main
    run: echo draft
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	protectedProfile := apigen.RuntimeProfileName("prod")
	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &protectedProfile,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	draftRunID := "draft-takes-default"
	server.Client().Post("/api/v1/dag-runs", apigen.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec:     spec,
		Name:     &dagName,
		DraftOf:  &dagName,
		DagRunId: &draftRunID,
	}).WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
	status := waitForStoredDAGRunStatus(t, server, dagName, draftRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.ProfileName == "prod"
	})
	assert.Equal(t, "prod", status.ProfileName)

	plainRunID := "plain-spec-run"
	server.Client().Post("/api/v1/dag-runs", apigen.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec:     spec,
		Name:     &dagName,
		DagRunId: &plainRunID,
	}).WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
	plain := waitForStoredDAGRunStatus(t, server, dagName, plainRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.DAGRunID == plainRunID
	})
	assert.Empty(t, plain.ProfileName)

	missing := "no_such_dag"
	server.Client().Post("/api/v1/dag-runs", apigen.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec:    spec,
		Name:    &dagName,
		DraftOf: &missing,
	}).WithBearerToken(developerToken).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestRuntimeProfilesAPI_WorkspaceDefaultProfileRun(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	managerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "workspace-default-profile-manager", "managerpass1", apigen.UserRoleManager,
	)
	operatorToken := createRuntimeProfileUserToken(
		t, server, adminToken, "workspace-default-profile-operator", "operatorpass1", apigen.UserRoleOperator,
	)

	server.Client().Post("/api/v1/workspaces", apigen.CreateWorkspaceRequest{
		Name: "ops",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name: "local",
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	protectedProfile := apigen.RuntimeProfileName("prod")
	server.Client().Patch("/api/v1/profiles/_workspaces/ops", apigen.UpdateWorkspaceRuntimeProfileDefaultsJSONRequestBody{
		DefaultProfile: &protectedProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	localProfile := apigen.RuntimeProfileName("local")
	server.Client().Patch("/api/v1/profiles/_workspaces/ops", apigen.UpdateWorkspaceRuntimeProfileDefaultsJSONRequestBody{
		DefaultProfile: &localProfile,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusOK).Send(t)

	dagName := "workspace_default_profile_dag"
	spec := `
labels:
  - workspace=ops
steps:
  - name: main
    run: echo workspace default profile
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)

	runID := "uses-workspace-default-profile"
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), apigen.ExecuteDAGJSONRequestBody{
		DagRunId: &runID,
	}).WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)

	status := waitForStoredDAGRunStatus(t, server, dagName, runID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.ProfileName == "local"
	})
	assert.Equal(t, "local", status.ProfileName)
}

func TestRuntimeProfilesAPI_ProtectedProfileManagementRequiresAdmin(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	managerToken := createRuntimeProfileUserToken(
		t, server, adminToken, "profile-manager", "managerpass1", apigen.UserRoleManager,
	)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "manager-protected",
		Protected: new(true),
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name: "local",
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Patch("/api/v1/profiles/local", apigen.UpdateRuntimeProfileJSONRequestBody{
		Protected: new(true),
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	listResp := server.Client().Get("/api/v1/profiles").
		WithBearerToken(managerToken).ExpectStatus(http.StatusOK).Send(t)
	var list apigen.RuntimeProfileListResponse
	listResp.Unmarshal(t, &list)
	require.Len(t, list.Profiles, 1)
	assert.Equal(t, "local", list.Profiles[0].Name)

	server.Client().Get("/api/v1/profiles/prod").
		WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Get("/api/v1/profiles/prod").
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	server.Client().Put("/api/v1/profiles/prod/variables/API_TOKEN", apigen.SetRuntimeProfileVariableJSONRequestBody{
		Value: "manager-value",
	}).WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Put("/api/v1/profiles/prod/variables/API_TOKEN", apigen.SetRuntimeProfileVariableJSONRequestBody{
		Value: "admin-value",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	server.Client().Delete("/api/v1/profiles/prod/entries/API_TOKEN").
		WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Delete("/api/v1/profiles/prod").
		WithBearerToken(managerToken).ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Delete("/api/v1/profiles/prod/entries/API_TOKEN").
		WithBearerToken(adminToken).ExpectStatus(http.StatusNoContent).Send(t)
}

func TestRuntimeProfilesAPI_RetryInheritsProtectedProfileWithoutAdmin(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "protected-profile-retry", MaxActiveRuns: 1},
		}
	})
	adminToken := getAdminToken(t, server)
	operatorToken := createRuntimeProfileUserToken(
		t, server, adminToken, "protected-profile-retry-operator", "operatorpass1", apigen.UserRoleOperator,
	)

	dagName := "protected_profile_retry_dag"
	spec := `
queue: protected-profile-retry
steps:
  - name: main
    run: echo retry inherited profile
`
	server.Client().Post("/api/v1/dags", apigen.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/profiles", apigen.CreateRuntimeProfileJSONRequestBody{
		Name:      "prod",
		Protected: new(true),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	protectedProfile := apigen.RuntimeProfileName("prod")
	server.Client().Put(fmt.Sprintf("/api/v1/dags/%s/settings", dagName), apigen.UpdateDAGSettingsJSONRequestBody{
		Profile: &protectedProfile,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	dag, err := server.DAGRepository.GetMetadata(server.Context, dagName)
	require.NoError(t, err)

	seedLatestDAGRunStatus(t, server, dag, "protected-profile-source-run", ir.Failed, seedDAGRunStatusOptions{
		errorText:   "source run failed",
		profileName: "prod",
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", dagName, "protected-profile-source-run"),
		apigen.RetryDAGRunJSONRequestBody{DagRunId: "protected-profile-source-run"},
	).WithBearerToken(operatorToken).ExpectStatus(http.StatusOK).Send(t)

	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dagName, "protected-profile-source-run"))
	require.NoError(t, err)

	status, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, status.Status)
	assert.Equal(t, "prod", status.ProfileName)
}

func TestRuntimeProfilesAPI_SetSecretDeletesCreatedSecretWhenProfileUpdateFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, profileStore, secretStore := newRuntimeProfilesTestAPI(t)

	prof, err := profile.New(profile.CreateInput{Name: "local", CreatedBy: "test"}, nowForRuntimeProfileTest())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))

	api := newRuntimeProfilesTestAPIWithStores(t, failingUpdateProfileStore{
		Store: profileStore,
		err:   fmt.Errorf("forced profile update failure"),
	}, secretStore)

	plainSecret := "new-value"
	_, err = api.SetRuntimeProfileSecret(ctx, apigen.SetRuntimeProfileSecretRequestObject{
		ProfileName: "local",
		Key:         "API_TOKEN",
		Body: &apigen.SetRuntimeProfileSecretRequest{
			Value: &plainSecret,
		},
	})
	require.Error(t, err)

	_, err = secretStore.GetByRef(ctx, "", profile.SecretRef("local", "API_TOKEN"))
	require.ErrorIs(t, err, secretpkg.ErrNotFound)
}

func TestRuntimeProfilesAPI_SetSecretDoesNotRotateExistingSecretWhenProfileUpdateFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, profileStore, secretStore := newRuntimeProfilesTestAPI(t)

	prof, err := profile.New(profile.CreateInput{Name: "local", CreatedBy: "test"}, nowForRuntimeProfileTest())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))

	sec, err := secretpkg.New(secretpkg.CreateInput{
		Workspace:    "",
		Ref:          profile.SecretRef("local", "API_TOKEN"),
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "test",
	}, nowForRuntimeProfileTest())
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{
		Value:     "old-value",
		CreatedBy: "test",
	}))

	api := newRuntimeProfilesTestAPIWithStores(t, failingUpdateProfileStore{
		Store: profileStore,
		err:   fmt.Errorf("forced profile update failure"),
	}, secretStore)

	plainSecret := "new-value"
	_, err = api.SetRuntimeProfileSecret(ctx, apigen.SetRuntimeProfileSecretRequestObject{
		ProfileName: "local",
		Key:         "API_TOKEN",
		Body: &apigen.SetRuntimeProfileSecretRequest{
			Value: &plainSecret,
		},
	})
	require.Error(t, err)

	resolved, _, err := secretStore.ResolveValue(ctx, sec.ID)
	require.NoError(t, err)
	assert.Equal(t, "old-value", resolved)
}

func newRuntimeProfilesTestAPI(t *testing.T) (*apiv1.API, profile.Store, secretpkg.Store) {
	t.Helper()

	backend := testutil.NewMemoryBackend()
	profileStore, err := persiststore.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	enc, err := crypto.NewEncryptor("test-key-for-runtime-profiles")
	require.NoError(t, err)
	secretStore, err := persiststore.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)

	return newRuntimeProfilesTestAPIWithStores(t, profileStore, secretStore), profileStore, secretStore
}

func newRuntimeProfilesTestAPIWithStores(t *testing.T, profileStore profile.Store, secretStore secretpkg.Store) *apiv1.API {
	t.Helper()
	return newRuntimeProfilesTestAPIWithStoresAndOptions(t, profileStore, secretStore)
}

func newRuntimeProfilesTestAPIWithStoresAndOptions(
	t *testing.T,
	profileStore profile.Store,
	secretStore secretpkg.Store,
	options ...apiv1.APIOption,
) *apiv1.API {
	t.Helper()

	cfg := &config.Config{}
	options = append([]apiv1.APIOption{
		apiv1.WithProfileStore(profileStore),
		apiv1.WithSecretStore(secretStore),
	}, options...)
	return apiv1.New(
		nil,
		nil,
		nil,
		nil,
		runtime.Manager{},
		cfg,
		nil,
		nil,
		prometheus.NewRegistry(),
		nil,
		options...,
	)
}

func createRuntimeProfileUserToken(t *testing.T, server testhelper.Server, adminToken, username, password string, role apigen.UserRole) string {
	t.Helper()

	server.Client().Post("/api/v1/users", apigen.CreateUserRequest{
		Username: username,
		Password: password,
		Role:     role,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	resp := server.Client().Post("/api/v1/auth/login", apigen.LoginRequest{
		Username: username,
		Password: password,
	}).ExpectStatus(http.StatusOK).Send(t)

	var login apigen.LoginResponse
	resp.Unmarshal(t, &login)
	require.NotEmpty(t, login.Token)
	return login.Token
}

func nowForRuntimeProfileTest() time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
}

type failingUpdateProfileStore struct {
	profile.Store
	err error
}

func (s failingUpdateProfileStore) Update(context.Context, *profile.Profile) error {
	return s.err
}
