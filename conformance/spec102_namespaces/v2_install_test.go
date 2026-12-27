// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/secret"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// v2Install writes the state of a v2 install into the directories where v2
// keeps it, for the tests of the first start that migrates it. Every dagu
// command migrates the install before it writes state, so no command can
// write this state.
type v2Install struct {
	home    string
	cfg     *config.Config
	backend *persisfile.Backend
}

// newV2Install returns the v2 state of the install whose Dagu home is home.
func newV2Install(t *testing.T, home string) *v2Install {
	t.Helper()
	cfg, err := config.NewConfigLoader(viper.New(), config.WithAppHomeDir(home)).Load()
	require.NoError(t, err)
	return &v2Install{home: home, cfg: cfg, backend: persisfile.NewBackend(cfg.Paths)}
}

// run runs the DAG file to its end and requires it to succeed.
func (v *v2Install) run(t *testing.T, dagFile string) {
	t.Helper()
	status, err := v.start(t, dagFile).Wait(t.Context())
	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
}

// start starts a run of the DAG file and returns it. The embedded engine
// keeps its runs and their logs where v2 does.
func (v *v2Install) start(t *testing.T, dagFile string, opts ...dagu.RunOption) *dagu.Run {
	t.Helper()
	engine, err := dagu.New(t.Context(), dagu.Options{HomeDir: v.home})
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	run, err := engine.RunFile(t.Context(), dagFile, opts...)
	require.NoError(t, err)
	return run
}

// workspace creates the workspace name.
func (v *v2Install) workspace(t *testing.T, name string) {
	t.Helper()
	workspaces, err := persisfile.NewServerStores(v.cfg).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(t.Context(), workspace.NewWorkspace(name, "")))
}

// apiKey creates an API key whose only role is role in workspace ws, and
// returns the key.
func (v *v2Install) apiKey(t *testing.T, ws string, role auth.Role) string {
	t.Helper()
	stores := persisfile.NewServerStores(v.cfg)
	keys, err := stores.APIKeyStore()
	require.NoError(t, err)
	created, err := authservice.New(nil, authservice.Config{}, authservice.WithAPIKeyStore(keys, stores.ServiceAccountStore())).
		CreateAPIKey(t.Context(), authservice.CreateAPIKeyInput{
			Name:            ws + "-" + string(role),
			Role:            auth.RoleViewer,
			WorkspaceAccess: workspaceGrant(ws, role),
			AllowedSurfaces: auth.DefaultAPIKeySurfaces(),
		}, "admin")
	require.NoError(t, err)
	return created.FullKey
}

// user creates the user name with password, whose only role is role in
// workspace ws.
func (v *v2Install) user(t *testing.T, name, password, ws string, role auth.Role) {
	t.Helper()
	users, err := persisfile.NewServerStores(v.cfg).UserStore()
	require.NoError(t, err)
	_, err = authservice.New(users, authservice.Config{}).CreateUser(t.Context(), authservice.CreateUserInput{
		Username:        name,
		Password:        password,
		Role:            auth.RoleViewer,
		WorkspaceAccess: workspaceGrant(ws, role),
	})
	require.NoError(t, err)
}

// workspaceGrant is the v2 access limited to role in workspace ws.
func workspaceGrant(ws string, role auth.Role) *auth.WorkspaceAccess {
	return &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: ws, Role: role}}}
}

// gitSyncPull pulls git_sync of config.yaml into the DAG directory.
func (v *v2Install) gitSyncPull(t *testing.T) {
	t.Helper()
	paths := v.cfg.Paths
	_, err := gitsync.NewService(gitsync.NewConfigFromGlobal(v.cfg.GitSync),
		paths.DAGsDir, paths.WikiDir, paths.CalendarsDir, paths.DataDir).Pull(t.Context())
	require.NoError(t, err)
}

// secret stores the Dagu-managed secret ref of ws, or a global one when ws
// is empty, with value.
func (v *v2Install) secret(t *testing.T, ws, ref, value string) {
	t.Helper()
	secrets := v.secretStore(t)
	sec, err := secret.New(secret.CreateInput{Workspace: ws, Ref: ref, ProviderType: secret.ProviderDaguManaged}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, secrets.Create(t.Context(), sec, &secret.WriteValueInput{Value: value}))
}

// profileDefault sets the profile default key of ws, or a global one when
// ws is empty, to value.
func (v *v2Install) profileDefault(t *testing.T, ws, key, value string) {
	t.Helper()
	ref := profile.GlobalInheritedRef()
	if ws != "" {
		var err error
		ref, err = profile.WorkspaceInheritedRef(ws)
		require.NoError(t, err)
	}
	profiles := v.profileStore(t)
	_, err := profile.NewManager(profiles, v.secretStore(t)).SetVariable(t.Context(), v.defaults(t, ref), key, value, "admin")
	require.NoError(t, err)
}

// profile makes the profile name with its variable key set to value.
func (v *v2Install) profile(t *testing.T, name, key, value string) {
	t.Helper()
	profiles := v.profileStore(t)
	named, err := profile.New(profile.CreateInput{Name: name}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, profiles.Create(t.Context(), named))
	_, err = profile.NewManager(profiles, v.secretStore(t)).SetVariable(t.Context(), named, key, value, "admin")
	require.NoError(t, err)
}

// defaultProfile selects profile name as the default profile of workspace
// ws.
func (v *v2Install) defaultProfile(t *testing.T, ws, name string) {
	t.Helper()
	ref, err := profile.WorkspaceInheritedRef(ws)
	require.NoError(t, err)
	defaults := v.defaults(t, ref)
	defaults.DefaultProfile = name
	require.NoError(t, v.profileStore(t).Update(t.Context(), defaults))
}

// defaults returns the profile defaults of ref, made empty when ref has none.
func (v *v2Install) defaults(t *testing.T, ref profile.InheritedRef) *profile.Profile {
	t.Helper()
	profiles := v.profileStore(t)
	defaults, err := profiles.GetInherited(t.Context(), ref)
	if err == nil {
		return defaults
	}
	require.ErrorIs(t, err, profile.ErrNotFound)
	defaults, err = profile.NewInherited(ref, profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, profiles.Create(t.Context(), defaults))
	return defaults
}

func (v *v2Install) profileStore(t *testing.T) *store.ProfileStore {
	t.Helper()
	profiles, err := store.NewProfileStore(v.backend.Collection(persis.CollectionProfiles))
	require.NoError(t, err)
	return profiles
}

// webhook gives the DAG named dagName a webhook and returns its token.
func (v *v2Install) webhook(t *testing.T, dagName string) string {
	t.Helper()
	enc, err := persisfile.NewServerStores(v.cfg).Encryptor()
	require.NoError(t, err)
	hooks, err := store.NewWebhookStore(v.backend.Collection(persis.CollectionWebhooks),
		v.backend.Collection(persis.CollectionWebhookDAGClaims), enc)
	require.NoError(t, err)
	created, err := authservice.New(nil, authservice.Config{}, authservice.WithWebhookStore(hooks)).
		CreateWebhook(t.Context(), dagName, "admin")
	require.NoError(t, err)
	return created.FullToken
}

func (v *v2Install) secretStore(t *testing.T) *store.SecretStore {
	t.Helper()
	enc, err := persisfile.NewServerStores(v.cfg).Encryptor()
	require.NoError(t, err)
	secrets, err := store.NewSecretStore(v.backend.Collection(persis.CollectionSecrets), enc)
	require.NoError(t, err)
	return secrets
}
