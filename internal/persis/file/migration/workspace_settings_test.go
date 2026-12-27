// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/view"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sub-DAG run's record lies in its root run's directory, while v2 kept its
// logs by the sub-DAG's name. When the root DAG and the sub-DAG land in
// different namespaces, the sub-DAG run's logs and artifacts move to the
// namespace of its record, both from a workspace into the default namespace and
// back.
func TestRunMovesSubRunLogsToRecord(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	runs := filepath.Join(in.root, "data", "dag-runs")
	logs := in.cfg.Paths.LogDir
	artifacts := in.cfg.Paths.ArtifactDir
	cleanupArtifacts := filepath.Join(artifacts, "2026", "01", "02", "120000_cleanup_"+artifactpath.RunSuffix("sub_c"))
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
	// A sub-DAG run that logs in a directory a DAG set, which other runs
	// share, leaves that directory where it is.
	in.writeSubRun(t, runs, "invoices", "root_s", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_s", Status: ir.Succeeded,
		Log: filepath.Join(logs, "shared", "team", "sub_s.log"),
	})
	writeFile(t, filepath.Join(logs, "shared", "team", "sub_s.log"))
	writeFile(t, filepath.Join(logs, "shared", "team", "other.log"))
	// A sub-DAG run that logs in a DAG's own directory inside a log
	// directory the DAG set moves that directory alone.
	in.writeSubRun(t, runs, "invoices", "root_n", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_n", Status: ir.Succeeded,
		Log: filepath.Join(logs, "team", "cleanup", "dag-run_sub_n", "run.log"),
	})
	writeFile(t, filepath.Join(logs, "team", "cleanup", "dag-run_sub_n", "run.log"))
	writeFile(t, filepath.Join(logs, "team", "cleanup", "dag-run_other", "run.log"))
	// The steps of a sub-DAG run in its parent's process log in a runner
	// directory of the log directory itself, named for the attempt.
	in.writeSubRun(t, runs, "invoices", "root_p", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_p", AttemptID: "att_p", Status: ir.Succeeded,
		Log:   filepath.Join(logs, "sub_p.log"),
		Nodes: []*ir.Node{{Stdout: filepath.Join(logs, "run_20260102_030405Z_att_p", "step.out")}},
	})
	writeFile(t, filepath.Join(logs, "sub_p.log"))
	writeFile(t, filepath.Join(logs, "run_20260102_030405Z_att_p", "step.out"))
	// A sub-DAG run in its own process keeps its runner directory inside
	// its run's directory, which moves as one.
	in.writeSubRun(t, runs, "invoices", "root_o", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_o", AttemptID: "att_o", Status: ir.Succeeded,
		Log:   filepath.Join(logs, "cleanup", "dag-run_sub_o", "run.log"),
		Nodes: []*ir.Node{{Stdout: filepath.Join(logs, "cleanup", "dag-run_sub_o", "run_20260102_030405Z_att_o", "step.out")}},
	})
	writeFile(t, filepath.Join(logs, "cleanup", "dag-run_sub_o", "run.log"))
	writeFile(t, filepath.Join(logs, "cleanup", "dag-run_sub_o", "run_20260102_030405Z_att_o", "step.out"))
	// So do artifacts kept by date inside an artifact directory the DAG set.
	nestedArtifacts := filepath.Join(artifacts, "custom", "2026", "01", "02", "120000_cleanup_"+artifactpath.RunSuffix("sub_n"))
	writeFile(t, filepath.Join(nestedArtifacts, "out.md"))
	in.writeSubRun(t, runs, "invoices", "root_a", ir.DAGRunStatus{
		Name: "cleanup", DAGRunID: "sub_n", Status: ir.Succeeded, ArchiveDir: nestedArtifacts,
	})

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	state := filepath.Join(in.cfg.Paths.DataDir, "namespaces")
	assert.FileExists(t, filepath.Join(state, "billing/logs/cleanup/dag-run_sub_c/run.log"))
	assert.NoDirExists(t, filepath.Join(state, "default/logs/cleanup/dag-run_sub_c"))
	assert.FileExists(t, filepath.Join(state, "billing/artifacts/2026/01/02", filepath.Base(cleanupArtifacts), "out.md"))
	assert.FileExists(t, filepath.Join(state, "default/logs/invoices/dag-run_sub_i/run.log"))
	assert.NoDirExists(t, filepath.Join(state, "billing/logs/invoices/dag-run_sub_i"))
	// The rest of each DAG's logs stays with the DAG.
	assert.FileExists(t, filepath.Join(state, "billing/logs/invoices/dag-run_1/run.log"))
	assert.FileExists(t, filepath.Join(state, "default/logs/shared/team/other.log"))
	assert.NoDirExists(t, filepath.Join(state, "billing/logs/shared"))
	assert.FileExists(t, filepath.Join(state, "billing/logs/team/cleanup/dag-run_sub_n/run.log"))
	assert.FileExists(t, filepath.Join(state, "default/logs/team/cleanup/dag-run_other/run.log"))
	assert.FileExists(t, filepath.Join(state, "billing/logs/run_20260102_030405Z_att_p/step.out"))
	assert.FileExists(t, filepath.Join(state, "billing/logs/sub_p.log"))
	assert.FileExists(t, filepath.Join(state, "billing/logs/cleanup/dag-run_sub_o/run_20260102_030405Z_att_o/step.out"))
	assert.FileExists(t, filepath.Join(state, "billing/artifacts/custom/2026/01/02", filepath.Base(nestedArtifacts), "out.md"))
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

// Workspace billing's namespace gets billing's settings and a copy of each
// global one billing inherited on v2, keeping billing's own entry of a
// name. Workspace con's route and policy sets did not inherit, so its
// namespace gets only its own. The default namespace keeps the global settings
// and loses the workspaces'.
func TestRunGivesNamespacesWorkspaceSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)

	v2.putSecret(t, "", "db/pass", "global-pass")
	v2.putSecret(t, "", "api/token", "global-token")
	v2.putSecret(t, "billing", "db/pass", "billing-pass")
	v2.putSecret(t, "con", "con/only", "con-value")
	// A global secret whose ref looks like billing's profile defaults, but
	// which no profile default points at, stays global.
	lookalike := "runtime-profile-defaults/workspaces/" + hex.EncodeToString([]byte("billing")) + "/key-00"
	v2.putSecret(t, "", lookalike, "lookalike")
	// billing's ordinary secret holds the ref billing's TOKEN default takes
	// in the namespace. Both keep their values.
	tokenRef := profile.GlobalInheritedRef().SecretRef("TOKEN")
	v2.putSecret(t, "billing", tokenRef, "ordinary")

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

	// An open incident of billing's invoices moves; one of the default
	// namespace's cleanup, labelled billing after an earlier release, stays.
	for _, dag := range []string{"invoices", "cleanup"} {
		require.NoError(t, v2.incidents.SaveState(ctx, &incident.IncidentState{
			ID: dag, ProviderID: "pd", PolicyID: "global", Workspace: "billing", DAGName: dag,
			DedupKey: dag, Status: incident.IncidentStatusOpen, OpenedAt: time.Now(),
		}))
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	server := persisfile.NewServerStores(in.cfg)
	open := func(name string) (*persisfile.NamespaceSettings, secret.Store) {
		settings, err := persisfile.NewNamespaceSettings(in.cfg, server, name)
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
	runtime, err := profile.NewNamespaceResolver(billingSettings.ProfileStore(ctx), billingSecrets).
		ResolveRuntime(ctx, profile.RuntimeRequest{ProfileName: "prod"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"REGION": "eu", "TIER": "billing"}, runtime.Defaults.Variables)
	assert.Equal(t, map[string]string{"TOKEN": "billing-default"}, runtime.Defaults.Secrets)
	assert.Equal(t, map[string]string{"PROD_KEY": "prod-secret"}, runtime.Selected.Secrets)

	billingRoutes, err := billingSettings.NotificationStore()
	require.NoError(t, err)
	routes, err := billingRoutes.GetRouteSet(ctx, notification.RouteScopeGlobal, "")
	require.NoError(t, err)
	assert.Equal(t, []notification.Route{route("slack")}, routes.Routes,
		"billing inherited the global routes; its own, which v2 did not send by, are dropped")
	_, err = billingRoutes.GetByDAGName(ctx, "invoices")
	require.NoError(t, err)
	billingPolicies, err := billingSettings.IncidentStore()
	require.NoError(t, err)
	policies, err := billingPolicies.GetPolicySet(ctx, incident.PolicyScopeGlobal, "", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"global"}, policyIDs(policies))
	_, err = billingPolicies.GetPolicySet(ctx, incident.PolicyScopeDAG, "", "invoices")
	require.NoError(t, err)
	_, err = billingPolicies.GetState(ctx, "pd", "invoices")
	require.NoError(t, err)
	_, err = billingPolicies.GetState(ctx, "pd", "cleanup")
	require.Error(t, err)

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

	defaultSettings, defaultSecrets := open(namespace.DefaultName)
	assert.Equal(t, "global-pass", resolve(defaultSecrets, "db/pass"))
	assert.Equal(t, "lookalike", resolve(defaultSecrets, lookalike))
	assert.Equal(t, "lookalike", resolve(billingSecrets, lookalike))
	assert.Equal(t, "ordinary", resolve(billingSecrets, tokenRef))
	left, err := defaultSecrets.List(ctx, secret.ListOptions{})
	require.NoError(t, err)
	for _, sec := range left {
		assert.Equal(t, secret.GlobalWorkspace, sec.Workspace, sec.Ref)
		assert.True(t, sec.Ref == lookalike || !strings.HasPrefix(sec.Ref, "runtime-profile-defaults/workspaces/"), sec.Ref)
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

// A view v2 saved for workspace billing moves to billing's namespace, where it
// serves the whole namespace, as billing's other settings do. A view of every
// workspace stays in the default namespace.
func TestRunGivesNamespacesWorkspaceViews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2Views := store.NewViewStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionViews))
	for _, v := range []*view.View{
		{ID: "billing-runs", Name: "Billing runs", Type: view.TypeRun, Workspace: "billing", Default: true},
		{ID: "all-runs", Name: "All runs", Type: view.TypeRun},
	} {
		v.Normalize()
		require.NoError(t, v2Views.Create(ctx, v))
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	server := persisfile.NewServerStores(in.cfg)
	views := func(name string) []*view.View {
		t.Helper()
		settings, err := persisfile.NewNamespaceSettings(in.cfg, server, name)
		require.NoError(t, err)
		list, err := settings.ViewStore().List(ctx)
		require.NoError(t, err)
		return list
	}
	billing := views("billing")
	require.Len(t, billing, 1)
	assert.Equal(t, "billing-runs", billing[0].ID)
	assert.Empty(t, billing[0].Workspace)
	assert.Equal(t, view.WorkspaceScopeAll, billing[0].WorkspaceScope)
	assert.True(t, billing[0].Default)
	defaults := views(namespace.DefaultName)
	require.Len(t, defaults, 1)
	assert.Equal(t, "all-runs", defaults[0].ID)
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

// A user, API key, or service account limited to workspaces gets its role
// in each as a grant on the workspace's namespace, and viewer on the default
// namespace. One with every workspace keeps its server-wide role and gets no
// grant.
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
	// v2's OIDC mapping limited a user no group matched to no workspace,
	// which still showed it the DAGs without a workspace.
	mapped := auth.NewUser("mapped", "hash", auth.RoleViewer)
	mapped.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	require.NoError(t, users.Create(ctx, mapped))
	require.NoError(t, users.Create(ctx, limited))
	require.NoError(t, users.Create(ctx, everyone))
	keys, err := server.APIKeyStore()
	require.NoError(t, err)
	key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "key-hash", "dagu_ci", "admin")
	require.NoError(t, err)
	key.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "con", Role: auth.RoleDeveloper}}}
	key.ServiceAccountID = "sa-ci"
	require.NoError(t, keys.Create(ctx, key))
	// A key that holds namespace grants keeps them as they are.
	namespaceKey, err := auth.NewAPIKey("deploy", "", auth.RoleViewer, "deploy-hash", "dagu_deploy", "admin")
	require.NoError(t, err)
	namespaceKey.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	namespaceKey.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: "p-1", Role: auth.RoleOperator}}
	require.NoError(t, keys.Create(ctx, namespaceKey))
	// A service-account key's account holds the same access as the key.
	accounts := server.ServiceAccountStore()
	account := &auth.ServiceAccount{
		ID: key.ServiceAccountID, Name: "ci", Role: key.Role, WorkspaceAccess: key.WorkspaceAccess,
	}
	require.NoError(t, accounts.Create(ctx, account))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	registry := namespaceregistry.New(in.cfg.Paths.DataDir)
	id := func(name string) string {
		p, err := registry.Get(ctx, name)
		require.NoError(t, err)
		return p.ID
	}
	users, err = server.UserStore()
	require.NoError(t, err)
	got, err := users.GetByID(ctx, limited.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []auth.NamespaceGrant{
		{NamespaceID: id("billing"), Role: auth.RoleOperator},
		{NamespaceID: id("con-2"), Role: auth.RoleViewer},
		{NamespaceID: id(namespace.DefaultName), Role: auth.RoleViewer, Fallback: true},
	}, got.NamespaceGrants)
	assert.Equal(t, auth.RoleNone, auth.ServerRole(got.Role, got.WorkspaceAccess))
	got, err = users.GetByID(ctx, everyone.ID)
	require.NoError(t, err)
	assert.Empty(t, got.NamespaceGrants)
	got, err = users.GetByID(ctx, mapped.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: id(namespace.DefaultName), Role: auth.RoleViewer, Fallback: true}}, got.NamespaceGrants)

	keys, err = server.APIKeyStore()
	require.NoError(t, err)
	gotKey, err := keys.GetByID(ctx, key.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []auth.NamespaceGrant{
		{NamespaceID: id("con-2"), Role: auth.RoleDeveloper},
		{NamespaceID: id(namespace.DefaultName), Role: auth.RoleViewer, Fallback: true},
	}, gotKey.NamespaceGrants)
	gotAccount, err := accounts.GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, gotKey.NamespaceGrants, gotAccount.NamespaceGrants, "an account gets the grants its key gets")
	gotKey, err = keys.GetByID(ctx, namespaceKey.ID)
	require.NoError(t, err)
	assert.Equal(t, namespaceKey.NamespaceGrants, gotKey.NamespaceGrants)
}

// Settings a namespace saved after an earlier release migrated it stay: the
// routes, policies, and open incident of a DAG are not replaced by v2's.
func TestRunKeepsSettingsSavedAfterEarlierRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	stale, err := notification.NewSettings("invoices", "v2")
	require.NoError(t, err)
	require.NoError(t, v2.notifications.Save(ctx, stale))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "v2", Scope: incident.PolicyScopeDAG, DAGName: "invoices", Enabled: true,
	}))
	billingRef, err := profile.WorkspaceInheritedRef("billing")
	require.NoError(t, err)
	v2Defaults, err := profile.NewInherited(billingRef, profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, v2Defaults.SetVariable("TIER", "billing", "", time.Time{}))
	require.NoError(t, v2Defaults.SetVariable("REGION", "v2", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, v2Defaults))
	_, err = profile.NewManager(v2.profiles, v2.secrets).SetSecret(ctx, v2Defaults, "TOKEN", "billing-default", "")
	require.NoError(t, err)

	errStop := errors.New("stopped after the earlier release's moves")
	earlier := newStateMigrator(t, in.cfg)
	planned := earlier.planMoves
	earlier.planMoves = func(ctx context.Context, version int) ([]move, error) {
		if version > 3 {
			return nil, errStop
		}
		return planned(ctx, version)
	}
	require.ErrorIs(t, earlier.Run(ctx), errStop)

	settings, err := persisfile.NewNamespaceSettings(in.cfg, persisfile.NewServerStores(in.cfg), "billing")
	require.NoError(t, err)
	routes, err := settings.NotificationStore()
	require.NoError(t, err)
	live, err := notification.NewSettings("invoices", "billing-admin")
	require.NoError(t, err)
	require.NoError(t, routes.Save(ctx, live))
	policies, err := settings.IncidentStore()
	require.NoError(t, err)
	require.NoError(t, policies.SavePolicySet(ctx, &incident.PolicySet{
		ID: "live", Scope: incident.PolicyScopeDAG, DAGName: "invoices", Enabled: true,
	}))
	liveDefaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, liveDefaults.SetVariable("REGION", "live", "", time.Time{}))
	require.NoError(t, settings.ProfileStore(ctx).Create(ctx, liveDefaults))
	// A TOKEN default the namespace set and then removed leaves its secret,
	// which holds the ref billing's TOKEN takes.
	secrets := settings.SecretStore(ctx)
	require.NotNil(t, secrets)
	manager := profile.NewManager(settings.ProfileStore(ctx), secrets)
	withToken, err := manager.SetSecret(ctx, liveDefaults, "TOKEN", "removed", "")
	require.NoError(t, err)
	require.NoError(t, manager.DeleteEntry(ctx, withToken, "TOKEN", ""))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	got, err := routes.GetByDAGName(ctx, "invoices")
	require.NoError(t, err)
	assert.Equal(t, "billing-admin", got.UpdatedBy)
	set, err := policies.GetPolicySet(ctx, incident.PolicyScopeDAG, "", "invoices")
	require.NoError(t, err)
	assert.Equal(t, "live", set.ID)
	defaults, err := settings.ProfileStore(ctx).GetInherited(ctx, profile.GlobalInheritedRef())
	require.NoError(t, err)
	values := make(map[string]string)
	for _, entry := range defaults.Entries {
		values[entry.Key] = entry.Value
	}
	assert.Equal(t, map[string]string{"REGION": "live", "TIER": "billing", "TOKEN": ""}, values,
		"the namespace's own key stays and the workspace's other keys join it")
	resolved, err := profile.NewNamespaceResolver(settings.ProfileStore(ctx), settings.SecretStore(ctx)).
		ResolveRuntime(ctx, profile.RuntimeRequest{})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"TOKEN": "billing-default"}, resolved.Defaults.Secrets)
	// The secret the removed entry left stays, since a DAG may read it.
	left, err := secrets.GetByRef(ctx, "", profile.GlobalInheritedRef().SecretRef("TOKEN"))
	require.NoError(t, err)
	value, _, err := secrets.ResolveValue(ctx, left.ID)
	require.NoError(t, err)
	assert.Equal(t, "removed", value)
}
