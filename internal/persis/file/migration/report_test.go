// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/view"
	// The build of a DAG reads the skills of a step only for the actions
	// that the built-in executors register.
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The preview of a v2 install with workspaces names the namespace each
// workspace becomes, the files that run in place, the paths that move, and
// each item that needs attention, and leaves every file of the install as it
// was.
func TestPreviewChangesNothing(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Queues.Enabled = true
	in.writeFile(t, "dags/nightly.yaml", "labels:\n  - workspace: billing\nqueue: batch\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/backup.yaml", "queue: batch\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/shared.yaml", "labels:\n  - workspace: billing\nqueue: shared\nsteps:\n  - run: echo\n")
	in.writeFile(t, "logs/admin/audit/audit.jsonl", "{}\n")
	in.writeFile(t, "dags/workspaces/con/base.yaml", "queue: batch\n")
	in.writeRun(t, in.cfg.Paths.DAGRunsDir, "cleanup", "run_g", []string{"workspace=gone"}, 1)
	before := snapshot(t, in.root)

	report, err := Preview(context.Background(), in.cfg, []string{"cleanup:run_1"})
	require.NoError(t, err)

	assert.Equal(t, before, snapshot(t, in.root))
	require.Len(t, report.Namespaces, 2)
	billing, con := report.Namespaces[0], report.Namespaces[1]
	assert.Equal(t, "billing", billing.Name)
	assert.Equal(t, "billing", billing.DisplayName)
	assert.Len(t, billing.Files, 3)
	assert.False(t, billing.BaseConfigCopied, "the workspace had no base config")
	assert.True(t, con.BaseConfigCopied)
	assert.Equal(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing"), billing.StateDir)
	assert.Equal(t, "con-2", con.Name)
	assert.Equal(t, "con", con.DisplayName)
	assert.Contains(t, report.Moves, ReportMove{
		From: filepath.Join(in.root, "data", "dag-runs"),
		To:   filepath.Join(in.cfg.Paths.DataDir, "namespaces", "default", "runs"),
	})
	// The run logs move out of the log directory; the admin logs stay.
	logs := slices.IndexFunc(report.Moves, func(mv ReportMove) bool { return mv.From == in.cfg.Paths.LogDir })
	require.GreaterOrEqual(t, logs, 0)
	assert.Equal(t, []string{in.cfg.Paths.AdminLogsDir}, report.Moves[logs].Stays)

	kinds := make([]string, 0, len(report.Attention))
	for _, group := range report.Attention {
		kinds = append(kinds, group.Kind)
		assert.NotEmpty(t, group.Title)
		assert.NotEmpty(t, group.Action)
	}
	assert.Equal(t, []string{
		attentionLiveRun, attentionRenamed, attentionInPlace, attentionCopiedBaseConfig, attentionUnsettled,
		attentionUnsettledRun, attentionSharedQueue,
	}, kinds)
	assert.Equal(t, []string{"cleanup:run_1"}, report.Attention[0].Items)
	assert.Equal(t, []string{`workspace "con" becomes namespace "con-2", since "con" is not a valid namespace name`},
		report.Attention[1].Items)
	assert.Equal(t, []string{fmt.Sprintf("%s (from %s)",
		filepath.Join(in.cfg.Paths.NamespacesDir, "con-2", "base.yaml"),
		filepath.Join(in.cfg.Paths.DAGsDir, "workspaces", "con", "base.yaml"))}, report.Attention[3].Items)
	require.Len(t, report.Attention[4].Items, 1)
	assert.Contains(t, report.Attention[4].Items[0], "typo.yaml (workspace=nowhere)")
	assert.Equal(t, []string{"cleanup (1 run)"}, report.Attention[5].Items)
	// The queue that config.yaml defines stays one queue. The DAG of con
	// sets no queue and takes the one of its workspace's base config.
	assert.Equal(t, []string{"batch (namespaces billing, con-2, default)"}, report.Attention[6].Items)
}

// The preview lists each global setting that a workspace's namespace gets a
// copy of: each global secret but one whose ref the workspace has a secret
// of, each named profile, each global profile default but one of a key the
// workspace's defaults set, and the global routes and policies of a
// workspace whose own set inherited them. It reads the settings without
// writing.
func TestPreviewListsCopiedSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	v2.putSecret(t, "", "db/pass", "global-pass")
	v2.putSecret(t, "", "api/token", "global-token")
	v2.putSecret(t, "billing", "db/pass", "billing-pass")

	manager := profile.NewManager(v2.profiles, v2.secrets)
	named, err := profile.New(profile.CreateInput{Name: "prod"}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, v2.profiles.Create(ctx, named))
	_, err = manager.SetSecret(ctx, named, "PROD_KEY", "prod-secret", "")
	require.NoError(t, err)
	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, defaults.SetVariable("REGION", "eu", "", time.Time{}))
	require.NoError(t, defaults.SetVariable("TIER", "global", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, defaults))
	billingRef, err := profile.WorkspaceInheritedRef("billing")
	require.NoError(t, err)
	billingDefaults, err := profile.NewInherited(billingRef, profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, billingDefaults.SetVariable("TIER", "billing", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, billingDefaults))

	route := notification.Route{ID: "r", ChannelID: "slack", Enabled: true}
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "g", Scope: notification.RouteScopeGlobal, Enabled: true, Routes: []notification.Route{route},
	}))
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "c", Scope: notification.RouteScopeWorkspace, Workspace: "con", Enabled: true, Routes: []notification.Route{route},
	}))
	policy := incident.Policy{ID: "p", ProviderID: "pd", Enabled: true, Severity: incident.SeverityCritical}
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "g", Scope: incident.PolicyScopeGlobal, Enabled: true, Policies: []incident.Policy{policy},
	}))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "b", Scope: incident.PolicyScopeWorkspace, Workspace: "billing", Enabled: true, InheritParent: true,
	}))
	before := snapshot(t, in.root)

	report, err := Preview(ctx, in.cfg, nil)
	require.NoError(t, err)

	assert.Equal(t, before, snapshot(t, in.root))
	i := slices.IndexFunc(report.Attention, func(g AttentionGroup) bool { return g.Kind == attentionCopiedSetting })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []string{
		"secret api/token (namespaces billing, con-2)",
		"secret db/pass (namespaces con-2)",
		"profile prod (namespaces billing, con-2)",
		"profile default REGION (namespaces billing, con-2)",
		"profile default TIER (namespaces con-2)",
		"notification routes (namespaces billing)",
		"incident policies (namespaces billing, con-2)",
	}, report.Attention[i].Items)
}

// The preview counts the settings of each workspace that move into its
// namespace: its secrets, its profile defaults, and the routes and policies
// v2 applied to it when its sets did not inherit the global ones. The move
// of a settings store notes that the workspaces' entries move on.
func TestPreviewCountsWorkspaceSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	v2.putSecret(t, "", "db/pass", "global-pass")
	v2.putSecret(t, "billing", "db/pass", "billing-pass")
	v2.putSecret(t, "billing", "api/token", "billing-token")
	billingRef, err := profile.WorkspaceInheritedRef("billing")
	require.NoError(t, err)
	billingDefaults, err := profile.NewInherited(billingRef, profile.InheritedCreateInput{}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, billingDefaults.SetVariable("TIER", "billing", "", time.Time{}))
	require.NoError(t, v2.profiles.Create(ctx, billingDefaults))
	route := notification.Route{ID: "r", ChannelID: "slack", Enabled: true}
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "c", Scope: notification.RouteScopeWorkspace, Workspace: "con", Enabled: true, Routes: []notification.Route{route},
	}))
	policy := incident.Policy{ID: "p", ProviderID: "pd", Enabled: true, Severity: incident.SeverityCritical}
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "b", Scope: incident.PolicyScopeWorkspace, Workspace: "billing", Enabled: true, Policies: []incident.Policy{policy},
	}))

	v2Views := store.NewViewStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionViews))
	for _, v := range []*view.View{
		{ID: "billing-board", Name: "Billing board", Workspace: "billing"},
		{ID: "all-runs", Name: "All runs", Type: view.TypeRun},
	} {
		v.Normalize()
		require.NoError(t, v2Views.Create(ctx, v))
	}

	report, err := Preview(ctx, in.cfg, nil)
	require.NoError(t, err)

	// Secrets, profile defaults, notification routes, incident policies,
	// saved views.
	counts := make(map[string][5]int)
	for _, p := range report.Namespaces {
		counts[p.Name] = [5]int{p.Secrets, p.ProfileDefaults, p.NotificationRoutes, p.IncidentPolicies, p.Views}
	}
	assert.Equal(t, map[string][5]int{"billing": {2, 1, 0, 1, 1}, "con-2": {0, 0, 1, 0, 0}}, counts)
	for _, dir := range []string{"secrets", "views"} {
		i := slices.IndexFunc(report.Moves, func(mv ReportMove) bool { return filepath.Base(mv.From) == dir })
		require.GreaterOrEqual(t, i, 0, dir)
		assert.NotEmpty(t, report.Moves[i].Note, dir)
	}
}

// The preview lists the DAG files whose DAGs change: a file under
// paths.alt_dags_dir inside the DAG directory, which becomes a library DAG
// that every user reads although its label named a workspace;
// a file reached through a link out of the DAG directory, which discovery
// no longer follows; a later document whose label differs from its file's
// first document, but not one without a label, which keeps the first's; a workspace's file that a file in its namespace's
// directory replaces; and a workspace's file that names a skill of the DAG
// directory that its namespace lacks.
func TestPreviewListsChangedFiles(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.DAGDiscovery.Recursive = true
	in.cfg.Paths.AltDAGsDir = filepath.Join(in.cfg.Paths.DAGsDir, "lib")
	in.writeFile(t, "dags/lib/shared.yaml", "labels:\n  - workspace: billing\nschedule: \"0 1 * * *\"\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/multi.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n"+
		"---\nname: child\nlabels:\n  - workspace: con\nsteps:\n  - run: echo\n"+
		"---\nname: helper\nsteps:\n  - run: echo\n")
	in.writeFile(t, "namespaces/billing/invoices.yaml", "steps:\n  - run: echo\n")
	in.writeFile(t, "dags/ask.yaml", "labels:\n  - workspace: billing\nsteps:\n  - id: ask\n"+
		"    action: chat.completion\n    with:\n      provider: local\n      model: m\n"+
		"      base_url: http://localhost:1\n      prompt: hi\n      skills: [tone, gone]\n")
	in.writeFile(t, "dags/skills/tone/SKILL.md", "---\nname: tone\ndescription: Voice\n---\nBe kind.\n")
	var linked string
	if runtime.GOOS != "windows" {
		in.cfg.DAGDiscovery.Symlinks = true
		in.writeFile(t, "elsewhere/outside.yaml", "steps:\n  - run: echo\n")
		linked = filepath.Join(in.root, "dags", "outside.yaml")
		require.NoError(t, os.Symlink(filepath.Join(in.root, "elsewhere", "outside.yaml"), linked))
	}

	report, err := Preview(context.Background(), in.cfg, nil)
	require.NoError(t, err)

	items := make(map[string][]string)
	for _, group := range report.Attention {
		items[group.Kind] = group.Items
	}
	dags, err := filepath.EvalSymlinks(filepath.Join(in.root, "dags"))
	require.NoError(t, err)
	assert.Equal(t, []string{
		filepath.Join(dags, "multi.yaml") + ": document child (workspace=con) reads the base config of namespace billing",
	}, items[attentionLaterDocument])
	assert.Equal(t, []string{filepath.Join(dags, "ask.yaml") + " (namespace billing) names skill tone"},
		items[attentionMissingSkill])
	assert.Equal(t, []string{
		filepath.Join(dags, "invoices.yaml") + " (namespace billing): " +
			filepath.Join(in.cfg.Paths.NamespacesDir, "billing", "invoices.yaml") + " runs in its place",
	}, items[attentionShadowed])
	library := filepath.Join(in.cfg.Paths.AltDAGsDir, "shared.yaml")
	assert.Equal(t, []string{library}, items[attentionLibraryInDAGsDir])
	assert.Equal(t, []string{library + " (workspace=billing)"}, items[attentionLibraryLabel])
	if linked != "" {
		require.Len(t, items[attentionLinkOut], 1)
		assert.Contains(t, items[attentionLinkOut][0], linked+" (leads to ")
	}
}

// The preview lists a library DAG with a workspace label in a subdirectory
// of the library while discovery is not recursive, since a call by path
// reads it.
func TestPreviewListsNestedLibraryLabel(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.DAGDiscovery.Recursive = false
	in.cfg.Paths.AltDAGsDir = filepath.Join(in.root, "lib")
	in.writeFile(t, "lib/team/inner.yaml", "labels:\n  - workspace: con\nsteps:\n  - run: echo\n")

	report, err := Preview(context.Background(), in.cfg, nil)
	require.NoError(t, err)

	i := slices.IndexFunc(report.Attention, func(g AttentionGroup) bool { return g.Kind == attentionLibraryLabel })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []string{filepath.Join(in.cfg.Paths.AltDAGsDir, "team", "inner.yaml") + " (workspace=con)"},
		report.Attention[i].Items)
}

// The preview lists the calls that v2 ran and that change: a call of a DAG,
// from a step or a handler, that lands in another namespace, a call whose
// target contains a variable,
// and a library DAG that a namespace other than the one whose base config it
// read on v2 calls, also one whose label names its workspace in other case.
// A call of a DAG of the same file or namespace, or of a library DAG from its
// own label's namespace, is not listed.
func TestPreviewListsCalls(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.addWorkspaces(t, "Fin")
	in.cfg.Paths.AltDAGsDir = filepath.Join(in.root, "lib")
	in.writeFile(t, "lib/score.yaml", "steps:\n  - run: echo\n")
	in.writeFile(t, "lib/private.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
	in.writeFile(t, "lib/ledger.yaml", "labels:\n  - workspace: Fin\nsteps:\n  - run: echo\n")
	call := func(target string) string {
		return "  - action: dag.run\n    with:\n      dag: " + target + "\n"
	}
	in.writeFile(t, "dags/report.yaml", "labels:\n  - workspace: billing\nsteps:\n"+
		call("deploy")+call("invoices")+call("score")+call("private")+call("child")+
		"  - id: fanout\n    action: dag.run\n    with:\n      dag: \"${TARGET}\"\n"+
		"---\nname: child\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/nightly.yaml", "steps:\n"+call("score")+call("private")+call("ledger")+call("invoices"))
	in.writeFile(t, "dags/sync.yaml", "labels:\n  - workspace: con\nsteps:\n  - run: echo\n"+
		"handler_on:\n  failure:\n    action: dag.run\n    with:\n      dag: cleanup\n")

	report, err := Preview(context.Background(), in.cfg, nil)
	require.NoError(t, err)

	items := make(map[string][]string)
	for _, group := range report.Attention {
		items[group.Kind] = group.Items
	}
	dags, err := filepath.EvalSymlinks(filepath.Join(in.root, "dags"))
	require.NoError(t, err)
	lib, err := filepath.EvalSymlinks(in.cfg.Paths.AltDAGsDir)
	require.NoError(t, err)
	reportFile, nightlyFile := filepath.Join(dags, "report.yaml"), filepath.Join(dags, "nightly.yaml")
	assert.Equal(t, []string{
		nightlyFile + " (namespace default) calls " + filepath.Join(dags, "invoices.yaml") + " (namespace billing)",
		reportFile + " (namespace billing) calls " + filepath.Join(dags, "deploy.yaml") + " (namespace con-2)",
		filepath.Join(dags, "sync.yaml") + " (namespace con-2) calls " + filepath.Join(dags, "cleanup.yaml") + " (namespace default)",
	}, items[attentionCrossNamespaceCall])
	assert.Equal(t, []string{reportFile + ": step fanout calls ${TARGET}"}, items[attentionVariableCall])
	assert.Equal(t, []string{
		filepath.Join(lib, "ledger.yaml") + " (called by default/nightly)",
		filepath.Join(lib, "private.yaml") + " (called by default/nightly)",
		filepath.Join(lib, "score.yaml") + " (called by billing/report)",
	}, items[attentionLibraryCaller])
}

// The preview lists a call that a DAG makes from a foreach body, and one
// that it inherits from the handlers of the base config that v2 gave it.
func TestPreviewListsNestedCalls(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Paths.BaseConfig = filepath.Join(in.root, "base.yaml")
	in.writeFile(t, "base.yaml", "handler_on:\n  failure:\n    action: dag.run\n    with:\n      dag: cleanup\n")
	in.writeFile(t, "dags/fan.yaml", "labels:\n  - workspace: billing\nsteps:\n  - id: each\n"+
		"    foreach:\n      items: [a]\n      steps:\n        - id: call\n"+
		"          action: dag.run\n          with:\n            dag: deploy\n")

	report, err := Preview(context.Background(), in.cfg, nil)
	require.NoError(t, err)

	i := slices.IndexFunc(report.Attention, func(g AttentionGroup) bool { return g.Kind == attentionCrossNamespaceCall })
	require.GreaterOrEqual(t, i, 0)
	dags, err := filepath.EvalSymlinks(filepath.Join(in.root, "dags"))
	require.NoError(t, err)
	file := func(name string) string { return filepath.Join(dags, name+".yaml") }
	assert.Equal(t, []string{
		file("deploy") + " (namespace con-2) calls " + file("cleanup") + " (namespace default)",
		file("fan") + " (namespace billing) calls " + file("deploy") + " (namespace con-2)",
		file("fan") + " (namespace billing) calls " + file("cleanup") + " (namespace default)",
		file("invoices") + " (namespace billing) calls " + file("cleanup") + " (namespace default)",
	}, report.Attention[i].Items)
}

// With the run, log, artifact, and run work directories set in config.yaml,
// the preview places a namespace's runs, logs, artifacts, and run working
// directories in them, apart from its state.
func TestPreviewDirsSetApart(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.cfg.Paths.Explicit = config.ExplicitPaths{LogDir: true, ArtifactDir: true, DAGRunsDir: true, DAGRunWorkDir: true}

	report, err := Preview(context.Background(), in.cfg, nil)
	require.NoError(t, err)

	require.NotEmpty(t, report.Namespaces)
	billing := report.Namespaces[0]
	apart := func(root string) string { return filepath.Join(root, "namespaces", "billing") }
	assert.Equal(t, filepath.Join(in.cfg.Paths.DataDir, "namespaces", "billing"), billing.StateDir)
	assert.Equal(t, apart(in.cfg.Paths.DAGRunsDir), billing.RunsDir)
	assert.Equal(t, apart(in.cfg.Paths.LogDir), billing.LogDir)
	assert.Equal(t, apart(in.cfg.Paths.ArtifactDir), billing.ArtifactDir)
	assert.Equal(t, apart(in.cfg.Paths.DAGRunWorkDir), billing.RunWorkDir)
}

// The first start makes the namespaces that the preview names, from the same
// workspaces and with the same files, and refuses a preview once it moved
// state.
func TestPreviewMatchesFirstStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/nightly.yaml", "labels:\n  - workspace: billing\nqueue: batch\nsteps:\n  - run: echo\n")
	in.writeFile(t, "dags/backup.yaml", "queue: batch\nsteps:\n  - run: echo\n")
	in.cfg.Queues.Enabled = true
	live := []string{"cleanup:run_1"}
	report, err := Preview(ctx, in.cfg, live)
	require.NoError(t, err)

	// The first start cancels the run the preview lists as live.
	runs := StopRuns(func(context.Context) ([]string, []string, error) { return nil, live, nil })
	require.NoError(t, New(in.cfg, &fakeServices{}, runs).Run(ctx))

	// The report the first start recorded is the preview's, with the runs
	// it cancelled in place of the runs that were live.
	recorded, found, err := ReadReport(in.cfg)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEmpty(t, report.Attention)
	require.Equal(t, attentionLiveRun, report.Attention[0].Kind)
	require.NotEmpty(t, recorded.Attention)
	assert.Equal(t, attentionCancelledRun, recorded.Attention[0].Kind)
	assert.Equal(t, live, recorded.Attention[0].Items)
	recorded.Attention[0] = report.Attention[0]
	assert.Equal(t, report, recorded)

	registry := namespaceregistry.New(in.cfg.Paths.DataDir)
	registered, err := registry.List(ctx)
	require.NoError(t, err)
	registered = slices.DeleteFunc(registered, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName })
	require.Len(t, registered, len(report.Namespaces))
	for i, p := range registered {
		previewed := report.Namespaces[i]
		assert.Equal(t, previewed.Name, p.Name)
		assert.Equal(t, previewed.DisplayName, p.DisplayName)
		files, err := registry.InPlace(in.cfg.Paths.NamespacesDir).InPlaceFiles(ctx, p.Name)
		require.NoError(t, err)
		assert.ElementsMatch(t, previewed.Files, files)
	}

	_, err = Preview(ctx, in.cfg, nil)
	require.ErrorContains(t, err, "already migrated")
}

// An attempt that fails before its first move leaves a report that the next
// attempt records again from the install as it is then, keeping the runs
// the failed attempt cancelled.
func TestRecordReportUntilFirstMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/typo.yaml", "labels:\n  - workspace: nowhere\nsteps:\n  - run: echo\n")
	failed := New(in.cfg, &fakeServices{}, StopRuns(func(context.Context) ([]string, []string, error) {
		return nil, []string{"cleanup:run_1"}, nil
	}))
	failed.planMoves = func(context.Context, int) ([]move, error) { return nil, errors.New("plan failed") }
	require.Error(t, failed.Run(ctx))
	first, found, err := ReadReport(in.cfg)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, slices.ContainsFunc(first.Attention, func(g AttentionGroup) bool { return g.Kind == attentionUnsettled }))

	in.writeFile(t, "dags/typo.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	recorded, _, err := ReadReport(in.cfg)
	require.NoError(t, err)
	kinds := make(map[string][]string)
	for _, group := range recorded.Attention {
		kinds[group.Kind] = group.Items
	}
	assert.NotContains(t, kinds, attentionUnsettled)
	assert.Equal(t, []string{"cleanup:run_1"}, kinds[attentionCancelledRun])
}

// A start stopped while it builds the report, which reads every run, moves
// nothing, so the next start records the report.
func TestRecordReportAfterStop(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeSplitRuns(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := newStateMigrator(t, in.cfg)
	build := stopped.report
	stopped.report = func(ctx context.Context, runs AttentionGroup) (*Report, error) {
		cancel()
		return build(ctx, runs)
	}
	require.Error(t, stopped.Run(ctx))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	_, found, err := ReadReport(in.cfg)
	require.NoError(t, err)
	assert.True(t, found)
}

// fileState is what a snapshot records of each file and directory.
type fileState struct {
	mode    fs.FileMode
	size    int64
	modTime time.Time
}

// snapshot records the name, mode, size, and modification time of each file
// and directory below root.
func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	files := make(map[string]fileState)
	require.NoError(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// A directory listing on Windows reports the times NTFS keeps in the
		// parent directory, which it updates some time after a change;
		// Lstat reads the file's own.
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		files[path] = fileState{mode: info.Mode(), size: info.Size(), modTime: info.ModTime()}
		return nil
	}))
	return files
}
