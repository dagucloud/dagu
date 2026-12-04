// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sub-DAG run's record lies in its root run's directory, while v2 kept its
// logs by the sub-DAG's name. When the root DAG and the sub-DAG land in
// different projects, the sub-DAG run's logs and artifacts move to the
// project of its record, both from a workspace into the default project and
// back.
func TestRunMovesSubRunLogsToRecord(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	runs := filepath.Join(in.root, "data", "dag-runs")
	logs := in.cfg.Paths.LogDir
	artifacts := in.cfg.Paths.ArtifactDir
	cleanupArtifacts := filepath.Join(artifacts, "2026", "01", "02", "120000_cleanup_"+"0123456789abcdef")
	writeFile(t, filepath.Join(cleanupArtifacts, "out.md"))
	in.writeSubRun(t, runs, "invoices", "root_b", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_c", Status: ir.Succeeded,
		Log:        filepath.Join(logs, "cleanup", "dag-run_sub_c", "run.log"),
		ArchiveDir: cleanupArtifacts,
	})
	in.writeSubRun(t, runs, "cleanup", "root_d", ir.DAGRunStatus{
		Name: "invoices", DAGRunID: "sub_i", Status: ir.Succeeded,
		Log: filepath.Join(logs, "invoices", "dag-run_sub_i", "run.log"),
	})
	writeFile(t, filepath.Join(logs, "cleanup", "dag-run_sub_c", "run.log"))
	writeFile(t, filepath.Join(logs, "invoices", "dag-run_sub_i", "run.log"))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "projects")
	assert.FileExists(t, filepath.Join(state, "billing/logs/cleanup/dag-run_sub_c/run.log"))
	assert.NoDirExists(t, filepath.Join(state, "default/logs/cleanup/dag-run_sub_c"))
	assert.FileExists(t, filepath.Join(state, "billing/artifacts/2026/01/02/120000_cleanup_0123456789abcdef/out.md"))
	assert.FileExists(t, filepath.Join(state, "default/logs/invoices/dag-run_sub_i/run.log"))
	assert.NoDirExists(t, filepath.Join(state, "billing/logs/invoices/dag-run_sub_i"))
	// The rest of each DAG's logs stays with the DAG.
	assert.FileExists(t, filepath.Join(state, "billing/logs/invoices/dag-run_1/run.log"))
}

// writeSubRun records a run of the DAG called root in the v2 run directory
// runs, with one sub-DAG run whose attempt records sub.
func (in *workspaceInstall) writeSubRun(t *testing.T, runs, root, runID string, sub ir.DAGRunStatus) {
	t.Helper()
	ctx := context.Background()
	at := persis.NewUTC(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	dataRoot := filedagrun.NewDataRoot(runs, root)
	run, err := dataRoot.CreateDAGRun(at, runID)
	require.NoError(t, err)
	child, err := run.CreateSubDAGRun(ctx, sub.DAGRunID)
	require.NoError(t, err)
	attempt, err := child.CreateAttempt(ctx, at, nil, "a1")
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, sub))
	require.NoError(t, attempt.Close(ctx))
}

// v2Settings writes the settings of a v2 install into the directories
// where v2 keeps them.
type v2Settings struct {
	secrets       *store.SecretStore
	profiles      profile.Store
	notifications notification.Store
	incidents     incident.Store
}

func newV2Settings(t *testing.T, cfg *config.Config) v2Settings {
	t.Helper()
	backend := persisfile.NewBackend(cfg.Paths)
	enc, err := persisfile.NewServerStores(cfg).Encryptor()
	require.NoError(t, err)
	secrets, err := store.NewSecretStore(backend.Collection(persis.CollectionSecrets), enc)
	require.NoError(t, err)
	profiles, err := store.NewProfileStore(backend.Collection(persis.CollectionProfiles))
	require.NoError(t, err)
	notifications, err := persisfile.NewNotificationStore(backend.Collection(persis.CollectionNotifications),
		backend.Collection(persis.CollectionNotificationChannels), enc)
	require.NoError(t, err)
	incidents, err := persisfile.NewIncidentStore(backend.Collection(persis.CollectionIncidents),
		backend.Collection(persis.CollectionIncidentProviders), enc)
	require.NoError(t, err)
	return v2Settings{secrets: secrets, profiles: profiles, notifications: notifications, incidents: incidents}
}

// putSecret stores a secret of ws, "" for a global one, with two versions,
// the latest value, and returns its ID.
func (s v2Settings) putSecret(t *testing.T, ws, ref, value string) string {
	t.Helper()
	ctx := context.Background()
	sec, err := secret.New(secret.CreateInput{Workspace: ws, Ref: ref, ProviderType: secret.ProviderDaguManaged}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, s.secrets.Create(ctx, sec, &secret.WriteValueInput{Value: "old-" + value}))
	_, err = s.secrets.WriteValue(ctx, sec.ID, secret.WriteValueInput{Value: value})
	require.NoError(t, err)
	return sec.ID
}

// Workspace billing's project gets billing's settings and a copy of each
// global one billing inherited on v2, keeping billing's own entry of a
// name. Workspace con's route and policy sets did not inherit, so its
// project gets only its own. The default project keeps the global settings
// and loses the workspaces'.
func TestRunGivesProjectsWorkspaceSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)

	v2.putSecret(t, "", "db/pass", "global-pass")
	v2.putSecret(t, "", "api/token", "global-token")
	v2.putSecret(t, "billing", "db/pass", "billing-pass")
	v2.putSecret(t, "con", "con/only", "con-value")

	// Named profile, global defaults, and billing's defaults, each with a
	// secret entry.
	manager := profile.NewManager(v2.profiles, v2.secrets)
	named, err := profile.New(profile.CreateInput{Name: "prod"}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, v2.profiles.Create(ctx, named))
	_, err = manager.SetSecret(ctx, named, "PROD_KEY", "prod-secret", "")
	require.NoError(t, err)
	global, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, global.SetVariable("REGION", "eu", "", time.Time{}))
	require.NoError(t, global.SetVariable("TIER", "global", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, global))
	_, err = manager.SetSecret(ctx, global, "TOKEN", "global-default", "")
	require.NoError(t, err)
	billingRef, err := profile.WorkspaceInheritedRef("billing")
	require.NoError(t, err)
	billing, err := profile.NewInherited(billingRef, profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, billing.SetVariable("TIER", "billing", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, billing))
	_, err = manager.SetSecret(ctx, billing, "TOKEN", "billing-default", "")
	require.NoError(t, err)

	route := func(channel string) notification.Route {
		return notification.Route{ID: "r-" + channel, ChannelID: channel, Enabled: true}
	}
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "g", Scope: notification.RouteScopeGlobal, Enabled: true, Routes: []notification.Route{route("slack")},
	}))
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "b", Scope: notification.RouteScopeWorkspace, Workspace: "billing", Enabled: true, InheritGlobal: true,
		Routes: []notification.Route{route("email")},
	}))
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "c", Scope: notification.RouteScopeWorkspace, Workspace: "con", Enabled: true,
		Routes: []notification.Route{route("teams")},
	}))
	invoicesRoutes, err := notification.NewSettings("invoices", "")
	require.NoError(t, err)
	require.NoError(t, v2.notifications.Save(ctx, invoicesRoutes))

	policy := func(id string) incident.Policy {
		return incident.Policy{ID: id, ProviderID: "pd", Enabled: true, Severity: incident.SeverityCritical}
	}
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "g", Scope: incident.PolicyScopeGlobal, Enabled: true, Policies: []incident.Policy{policy("global")},
	}))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "c", Scope: incident.PolicyScopeWorkspace, Workspace: "con", Enabled: true,
		Policies: []incident.Policy{policy("con")},
	}))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "d", Scope: incident.PolicyScopeDAG, DAGName: "invoices", Enabled: true, InheritParent: true,
	}))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	server := persisfile.NewServerStores(in.cfg)
	open := func(name string) (*persisfile.ProjectSettings, secret.Store) {
		settings, err := persisfile.NewProjectSettings(in.cfg, server, name)
		require.NoError(t, err)
		secrets := settings.SecretStore(ctx)
		require.NotNil(t, secrets)
		return settings, secrets
	}
	resolve := func(secrets secret.Store, ref string) string {
		t.Helper()
		sec, err := secrets.GetByRef(ctx, "", ref)
		require.NoError(t, err, ref)
		value, version, err := secrets.ResolveValue(ctx, sec.ID)
		require.NoError(t, err)
		assert.Equal(t, 2, version.Version, "%s keeps its versions", ref)
		return value
	}

	billingSettings, billingSecrets := open("billing")
	assert.Equal(t, "billing-pass", resolve(billingSecrets, "db/pass"))
	assert.Equal(t, "global-token", resolve(billingSecrets, "api/token"))
	runtime, err := profile.NewProjectResolver(billingSettings.ProfileStore(ctx), billingSecrets).
		ResolveRuntime(ctx, profile.RuntimeRequest{ProfileName: "prod"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"REGION": "eu", "TIER": "billing"}, runtime.Defaults.Variables)
	assert.Equal(t, map[string]string{"TOKEN": "billing-default"}, runtime.Defaults.Secrets)
	assert.Equal(t, map[string]string{"PROD_KEY": "prod-secret"}, runtime.Selected.Secrets)

	billingRoutes, err := billingSettings.NotificationStore()
	require.NoError(t, err)
	routes, err := billingRoutes.GetRouteSet(ctx, notification.RouteScopeGlobal, "")
	require.NoError(t, err)
	assert.Equal(t, []notification.Route{route("slack"), {ID: "r-email", ChannelID: "email"}}, routes.Routes,
		"billing inherited the global routes; its own, which v2 did not send by, stay disabled")
	_, err = billingRoutes.GetByDAGName(ctx, "invoices")
	require.NoError(t, err)
	billingPolicies, err := billingSettings.IncidentStore()
	require.NoError(t, err)
	policies, err := billingPolicies.GetPolicySet(ctx, incident.PolicyScopeGlobal, "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"global"}, policyIDs(policies))
	_, err = billingPolicies.GetPolicySet(ctx, incident.PolicyScopeDAG, "", "invoices")
	require.NoError(t, err)

	conSettings, conSecrets := open("con-2")
	assert.Equal(t, "con-value", resolve(conSecrets, "con/only"))
	assert.Equal(t, "global-pass", resolve(conSecrets, "db/pass"))
	conRoutes, err := conSettings.NotificationStore()
	require.NoError(t, err)
	routes, err = conRoutes.GetRouteSet(ctx, notification.RouteScopeGlobal, "")
	require.NoError(t, err)
	assert.Equal(t, []notification.Route{route("teams")}, routes.Routes)
	conPolicies, err := conSettings.IncidentStore()
	require.NoError(t, err)
	policies, err = conPolicies.GetPolicySet(ctx, incident.PolicyScopeGlobal, "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"con"}, policyIDs(policies))

	defaultSettings, defaultSecrets := open(project.DefaultName)
	assert.Equal(t, "global-pass", resolve(defaultSecrets, "db/pass"))
	left, err := defaultSecrets.List(ctx, secret.ListOptions{})
	require.NoError(t, err)
	for _, sec := range left {
		assert.Equal(t, secret.GlobalWorkspace, sec.Workspace, sec.Ref)
		assert.False(t, isWorkspaceDefaultsRef(sec.Ref), sec.Ref)
	}
	_, err = defaultSettings.ProfileStore(ctx).GetInherited(ctx, billingRef)
	assert.ErrorIs(t, err, profile.ErrNotFound)
	defaultRoutes, err := defaultSettings.NotificationStore()
	require.NoError(t, err)
	_, err = defaultRoutes.GetRouteSet(ctx, notification.RouteScopeWorkspace, "billing")
	assert.ErrorIs(t, err, notification.ErrRouteSetNotFound)
	_, err = defaultRoutes.GetByDAGName(ctx, "invoices")
	assert.ErrorIs(t, err, notification.ErrSettingsNotFound)
	_, err = defaultRoutes.GetRouteSet(ctx, notification.RouteScopeGlobal, "")
	require.NoError(t, err)
}

func policyIDs(set *incident.PolicySet) []string {
	var ids []string
	for _, p := range set.Policies {
		if p.Enabled {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// A user or API key limited to workspaces gets its role in each as a grant
// on the workspace's project, and viewer on the default project. One with
// every workspace keeps its server-wide role and gets no grant.
func TestRunGrantsWorkspaceRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	server := persisfile.NewServerStores(in.cfg)
	users, err := server.UserStore()
	require.NoError(t, err)
	limited := auth.NewUser("limited", "hash", auth.RoleViewer)
	limited.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
		{Workspace: "billing", Role: auth.RoleOperator},
		{Workspace: "con", Role: auth.RoleViewer},
		{Workspace: "deleted", Role: auth.RoleManager},
	}}
	everyone := auth.NewUser("everyone", "hash", auth.RoleDeveloper)
	require.NoError(t, users.Create(ctx, limited))
	require.NoError(t, users.Create(ctx, everyone))
	keys, err := server.APIKeyStore()
	require.NoError(t, err)
	key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "key-hash", "dagu_ci", "admin")
	require.NoError(t, err)
	key.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "con", Role: auth.RoleDeveloper}}}
	require.NoError(t, keys.Create(ctx, key))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	registry := projectregistry.New(in.cfg.Paths.DataDir)
	id := func(name string) string {
		p, err := registry.Get(ctx, name)
		require.NoError(t, err)
		return p.ID
	}
	users, err = server.UserStore()
	require.NoError(t, err)
	got, err := users.GetByID(ctx, limited.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []auth.ProjectGrant{
		{ProjectID: id("billing"), Role: auth.RoleOperator},
		{ProjectID: id("con-2"), Role: auth.RoleViewer},
		{ProjectID: id(project.DefaultName), Role: auth.RoleViewer},
	}, got.ProjectGrants)
	assert.Equal(t, auth.RoleNone, auth.ServerRole(got.Role, got.WorkspaceAccess))
	got, err = users.GetByID(ctx, everyone.ID)
	require.NoError(t, err)
	assert.Empty(t, got.ProjectGrants)

	keys, err = server.APIKeyStore()
	require.NoError(t, err)
	gotKey, err := keys.GetByID(ctx, key.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []auth.ProjectGrant{
		{ProjectID: id("con-2"), Role: auth.RoleDeveloper},
		{ProjectID: id(project.DefaultName), Role: auth.RoleViewer},
	}, gotKey.ProjectGrants)
}
