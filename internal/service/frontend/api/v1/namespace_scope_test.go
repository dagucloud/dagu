// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v3/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	authservice "github.com/dagucloud/dagu/v3/internal/service/auth"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/dagucloud/dagu/v3/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const namespaceTestDAG = "steps:\n  - id: hello\n    run: echo hello\n"

// createWorkspace stores the v2 workspace name in server's data directory.
func createWorkspace(t *testing.T, server test.Server, name string) {
	t.Helper()
	store, err := file.NewServerStores(server.Config).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, store.Create(t.Context(), workspace.NewWorkspace(name, "")))
}

// setupNamespaceDAGsServer starts a server with the namespaces payments and
// infra. The default namespace has cleanup, payments has etl, and infra has
// etl and report.
func setupNamespaceDAGsServer(t *testing.T) (test.Server, string) {
	t.Helper()
	return setupNamespaceDAGsServerWith(t, func(*config.Config) {})
}

// setupNamespaceDAGsServerWith is setupNamespaceDAGsServer with mutate also
// applied to the configuration, and opts to the server.
func setupNamespaceDAGsServerWith(t *testing.T, mutate func(*config.Config), opts ...test.HelperOption) (test.Server, string) {
	t.Helper()
	server := setupBuiltinAuthServerWith(t, append(namespacesOn(t, mutate, "payments", "infra"), opts...)...)
	writeNamespaceDAG(t, server, "default", "cleanup")
	writeNamespaceDAG(t, server, "payments", "etl")
	writeNamespaceDAG(t, server, "infra", "etl")
	writeNamespaceDAG(t, server, "infra", "report")
	token := getAdminToken(t, server)
	// The server opens the stores of a namespace created after it started
	// when its registry watch next looks.
	require.Eventually(t, func() bool {
		return namespaceGet(t, server, token, "/api/v1/dags?namespace=infra").Response.StatusCode() == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond)
	return server, token
}

func writeNamespaceDAG(t *testing.T, server test.Server, namespaceName, dagName string) {
	t.Helper()
	paths, err := server.Config.NamespacePaths(namespaceName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.DAGsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(paths.DAGsDir, dagName+".yaml"), []byte(namespaceTestDAG), 0o600))
}

func namespaceGet(t *testing.T, server test.Server, token, path string) *test.Response {
	t.Helper()
	return server.Client().Get(path).WithBearerToken(token).Send(t)
}

func listedDAGNames(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list api.ListDAGs200JSONResponse
	resp.Unmarshal(t, &list)
	names := make([]string, 0, len(list.Dags))
	for _, dag := range list.Dags {
		names = append(names, dag.FileName)
	}
	return names
}

func errorMessage(t *testing.T, resp *test.Response) string {
	t.Helper()
	var body api.Error
	resp.Unmarshal(t, &body)
	return body.Message
}

// errorNamespaces returns details.namespaces of an error response, or nil when
// the response has none.
func errorNamespaces(t *testing.T, resp *test.Response) []any {
	t.Helper()
	var body api.Error
	resp.Unmarshal(t, &body)
	if body.Details == nil {
		return nil
	}
	namespaces, _ := (*body.Details)["namespaces"].([]any)
	return namespaces
}

// A DAG path serves the DAGs of the namespace that namespace names, matched
// without regard to case, and of the default namespace without it (Spec 102
// "Choosing a Namespace", API).
func TestNamespaceParam_SelectsNamespaceDAGs(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)

	assert.ElementsMatch(t, []string{"cleanup"}, listedDAGNames(t, server, token, "/api/v1/dags"))
	assert.ElementsMatch(t, []string{"etl", "report"}, listedDAGNames(t, server, token, "/api/v1/dags?namespace=infra"))
	assert.ElementsMatch(t, []string{"etl"}, listedDAGNames(t, server, token, "/api/v1/dags?namespace=Payments"))
	server.Client().Get("/api/v1/dags/report?namespace=INFRA").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	resp := namespaceGet(t, server, token, "/api/v1/dags?namespace=missing")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), `namespace "missing" not found`)
}

// A request for a DAG the namespace lacks gets 404, and the error names the
// namespaces the caller can see that have a DAG of that name.
func TestNamespaceParam_MissingDAGNamesNamespaces(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)

	resp := namespaceGet(t, server, adminToken, "/api/v1/dags/etl")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Equal(t, "DAG etl not found in namespace default; namespaces with a DAG of that name: infra, payments",
		errorMessage(t, resp))
	assert.Equal(t, []any{"infra", "payments"}, errorNamespaces(t, resp))

	// A namespace the caller cannot see is not named.
	paymentsViewer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	resp = namespaceGet(t, server, paymentsViewer.Key, "/api/v1/dags/report?namespace=payments")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Equal(t, "DAG report not found in namespace payments", errorMessage(t, resp))
	assert.Nil(t, errorNamespaces(t, resp))
}

// A caller with no role in a namespace gets 404 for its DAGs, the default
// namespace's included, as for a missing namespace, and needs a role that may
// run DAGs to start one.
func TestNamespaceParam_HidesNamespacesWithoutRole(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	viewer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))

	assert.ElementsMatch(t, []string{"etl"}, listedDAGNames(t, server, viewer.Key, "/api/v1/dags?namespace=payments"))
	for _, path := range []string{
		"/api/v1/dags?namespace=infra",
		"/api/v1/dags/etl?namespace=infra",
		"/api/v1/dags",
		"/api/v1/dag-runs?namespace=infra",
	} {
		resp := namespaceGet(t, server, viewer.Key, path)
		assert.Equal(t, http.StatusNotFound, resp.Response.StatusCode(), path)
	}
	server.Client().Post("/api/v1/dags/etl/start?namespace=payments", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(viewer.Key).ExpectStatus(http.StatusForbidden).Send(t)
}

// A run started or queued in a namespace belongs there and is read only
// through that namespace.
func TestNamespaceParam_RunsInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)

	resp := server.Client().Post("/api/v1/dags/etl/start?namespace=payments", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var started api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	runPath := "/api/v1/dag-runs/etl/" + started.DagRunId

	require.Eventually(t, func() bool {
		resp := namespaceGet(t, server, token, runPath+"?namespace=payments")
		if resp.Response.StatusCode() != http.StatusOK {
			return false
		}
		var details api.GetDAGRunDetails200JSONResponse
		resp.Unmarshal(t, &details)
		return details.DagRunDetails.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(15*time.Second), 200*time.Millisecond)
	for _, other := range []string{runPath, runPath + "?namespace=infra"} {
		assert.Equal(t, http.StatusNotFound, namespaceGet(t, server, token, other).Response.StatusCode(), other)
	}

	// A run of selected steps, which the API seeds itself, logs in the
	// namespace's log directory too.
	paths, err := server.Config.NamespacePaths("payments")
	require.NoError(t, err)
	steps := []string{"hello"}
	resp = server.Client().Post("/api/v1/dags/etl/start?namespace=payments", api.ExecuteDAGJSONRequestBody{Steps: &steps}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	resp.Unmarshal(t, &started)
	seeded := waitNamespaceRun(t, server, token, "payments", "etl", started.DagRunId, func(details api.DAGRunDetails) bool {
		return details.Status == api.Status(ir.Succeeded)
	})
	assert.True(t, strings.HasPrefix(seeded.Log, paths.LogDir+string(filepath.Separator)),
		"log %s is outside %s", seeded.Log, paths.LogDir)

	resp = server.Client().Post("/api/v1/dags/etl/enqueue?namespace=payments", api.EnqueueDAGDAGRunJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var queued api.EnqueueDAGDAGRun200JSONResponse
	resp.Unmarshal(t, &queued)
	waitNamespaceRun(t, server, token, "payments", "etl", queued.DagRunId, queuedRun)
	queuedPath := "/api/v1/dag-runs/etl/" + queued.DagRunId
	assert.Equal(t, http.StatusNotFound, namespaceGet(t, server, token, queuedPath).Response.StatusCode())
}

// writeNamespaceSpec writes a DAG file of the given spec to the namespace's DAG
// directory.
func writeNamespaceSpec(t *testing.T, server test.Server, namespaceName, dagName, spec string) {
	t.Helper()
	paths, err := server.Config.NamespacePaths(namespaceName)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(paths.DAGsDir, dagName+".yaml"), []byte(spec), 0o600))
}

// startNamespaceRun starts the DAG in the namespace and waits until the run
// satisfies done.
func startNamespaceRun(t *testing.T, server test.Server, token, namespaceName, dagName string, done func(api.DAGRunDetails) bool) api.DAGRunDetails {
	t.Helper()
	resp := server.Client().Post("/api/v1/dags/"+dagName+"/start?namespace="+namespaceName, api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var started api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	return waitNamespaceRun(t, server, token, namespaceName, dagName, started.DagRunId, done)
}

func waitNamespaceRun(t *testing.T, server test.Server, token, namespaceName, dagName, runID string, done func(api.DAGRunDetails) bool) api.DAGRunDetails {
	t.Helper()
	var details api.GetDAGRunDetails200JSONResponse
	require.Eventually(t, func() bool {
		resp := namespaceGet(t, server, token, "/api/v1/dag-runs/"+dagName+"/"+runID+"?namespace="+namespaceName)
		if resp.Response.StatusCode() != http.StatusOK {
			return false
		}
		resp.Unmarshal(t, &details)
		return done(details.DagRunDetails)
	}, dagRunEventuallyTimeout(15*time.Second), 200*time.Millisecond)
	return details.DagRunDetails
}

func waitingRun(details api.DAGRunDetails) bool {
	return details.Status == api.Status(ir.Waiting)
}

func queuedRun(details api.DAGRunDetails) bool {
	return details.Status == api.Status(ir.Queued)
}

// Deleting or renaming a namespace's DAG moves or removes the namespace's own
// webhook of the DAG, and leaves alone the webhook and the pin of the
// default namespace's DAG of the same name. The default namespace's webhook
// under the new name does not refuse the rename.
func TestNamespaceParam_DAGChangesStayInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	writeNamespaceDAG(t, server, "default", "etl")
	for _, name := range []string{"etl", "cleanup"} {
		server.Client().Post("/api/v1/dags/"+name+"/webhook", nil).WithBearerToken(token).
			ExpectStatus(http.StatusCreated).Send(t)
	}
	server.Client().Put("/api/v1/dags/etl/pin", nil).WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)
	_, err := authservice.New(nil, authservice.Config{}, authservice.WithWebhookStore(namespaceWebhooks(t, server, "payments"))).
		CreateWebhook(server.Context, "etl", "admin")
	require.NoError(t, err)

	assert.Empty(t, pinnedDAGNames(t, server, token, "/api/v1/dags?namespace=payments"))

	server.Client().Post("/api/v1/dags/etl/rename?namespace=payments", api.RenameDAGJSONRequestBody{NewFileName: "cleanup"}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	_, err = namespaceWebhooks(t, server, "payments").GetByDAGName(server.Context, "etl")
	require.ErrorIs(t, err, auth.ErrWebhookNotFound)
	_, err = namespaceWebhooks(t, server, "payments").GetByDAGName(server.Context, "cleanup")
	require.NoError(t, err, "the namespace's webhook moves with its DAG")

	server.Client().Delete("/api/v1/dags/cleanup?namespace=payments").WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)
	_, err = namespaceWebhooks(t, server, "payments").GetByDAGName(server.Context, "cleanup")
	require.ErrorIs(t, err, auth.ErrWebhookNotFound, "the namespace's webhook goes with its DAG")

	for _, name := range []string{"etl", "cleanup"} {
		server.Client().Get("/api/v1/dags/" + name + "/webhook").WithBearerToken(token).
			ExpectStatus(http.StatusOK).Send(t)
	}
	assert.Equal(t, []string{"etl"}, pinnedDAGNames(t, server, token, "/api/v1/dags"))
}

// namespaceWebhooks opens the webhooks of the namespace called name. The store
// reads its index when it opens, so each check opens it again.
func namespaceWebhooks(t *testing.T, server test.Server, name string) auth.WebhookStore {
	t.Helper()
	stores := file.NewServerStores(server.Config)
	settings, err := file.NewNamespaceSettings(server.Config, stores, name)
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	webhooks, err := settings.WebhookStore(enc)
	require.NoError(t, err)
	return webhooks
}

func pinnedDAGNames(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list api.ListDAGs200JSONResponse
	resp.Unmarshal(t, &list)
	var pinned []string
	for _, dag := range list.Dags {
		if dag.Pinned {
			pinned = append(pinned, dag.FileName)
		}
	}
	return pinned
}

// An audit entry for a change to a namespace's DAG names the namespace (Spec
// 102 "Audit").
func TestNamespaceParam_AuditNamesNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	})
	server.Client().Delete("/api/v1/dags/report?namespace=infra").WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)

	audits, err := file.NewServerStores(server.Config).AuditStore(0)
	require.NoError(t, err)
	var entry *audit.Entry
	require.Eventually(t, func() bool {
		result, err := audits.Query(server.Context, audit.QueryFilter{Action: "dag_delete"})
		if err != nil || len(result.Entries) == 0 {
			return false
		}
		entry = result.Entries[0]
		return true
	}, 10*time.Second, 50*time.Millisecond)
	infra, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(server.Context, "infra")
	require.NoError(t, err)
	assert.Equal(t, infra.ID, entry.NamespaceID)
	assert.Equal(t, "infra", entry.Namespace)

	var listed api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?action=dag_delete").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &listed)
	require.Len(t, listed.Entries, 1)
	assert.Equal(t, &infra.ID, listed.Entries[0].NamespaceId)
	assert.Equal(t, new("infra"), listed.Entries[0].Namespace)
}

// A run in a namespace takes its runtime profile from the namespace: a profile
// of the default namespace alone is not found, and a protected profile of the
// namespace needs an admin although the default namespace has an unprotected
// profile of the same name.
func TestNamespaceParam_ProfilesFromNamespace(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	createProfile(t, server, "default", profile.CreateInput{Name: "only-in-default"})
	createProfile(t, server, "default", profile.CreateInput{Name: "prod"})
	createProfile(t, server, "payments", profile.CreateInput{Name: "prod", Protected: true})
	operator := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-operator",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator}))

	start := func(token, profileName string) *test.Response {
		return server.Client().Post("/api/v1/dags/etl/start?namespace=payments", api.ExecuteDAGJSONRequestBody{
			Profile: &profileName,
		}).WithBearerToken(token).Send(t)
	}
	assert.Equal(t, http.StatusNotFound, start(adminToken, "only-in-default").Response.StatusCode())
	assert.Equal(t, http.StatusForbidden, start(operator.Key, "prod").Response.StatusCode())
}

func createProfile(t *testing.T, server test.Server, namespaceName string, in profile.CreateInput) {
	t.Helper()
	settings, err := file.NewNamespaceSettings(server.Config, file.NewServerStores(server.Config), namespaceName)
	require.NoError(t, err)
	created, err := profile.New(in, time.Now())
	require.NoError(t, err)
	require.NoError(t, settings.ProfileStore(server.Context).Create(server.Context, created))
}

// A human task or an approval in a namespace other than the default one
// resumes its run through the namespace's own queue.
func TestNamespaceParam_QueuedResume(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: "gated", MaxActiveRuns: 1}}
	})
	writeNamespaceSpec(t, server, "payments", "review", `steps:
  - id: review
    action: human.task
    with:
      prompt: "Choose"
      form:
        type: object
        properties:
          count:
            type: integer
  - id: after
    depends: review
    run: echo done
`)
	writeNamespaceSpec(t, server, "payments", "gated", `steps:
  - name: gate
    run: echo gate
    approval:
      prompt: Approve
  - name: after
    depends: gate
    run: echo done
`)

	review := startNamespaceRun(t, server, token, "payments", "review", waitingRun)
	server.Client().Post("/api/v1/dag-runs/review/"+review.DagRunId+"/human-tasks/review/complete?namespace=payments",
		map[string]any{"count": 3}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	task := waitNamespaceRun(t, server, token, "payments", "review", review.DagRunId, queuedRun).Nodes[0]
	assert.NotNil(t, task.HumanTaskCompletedBy, "the completion is not saved")

	gated := startNamespaceRun(t, server, token, "payments", "gated", waitingRun)
	server.Client().Post("/api/v1/dag-runs/gated/"+gated.DagRunId+"/steps/gate/approve?namespace=payments",
		api.ApproveStepRequest{}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	after := waitNamespaceRun(t, server, token, "payments", "gated", gated.DagRunId, queuedRun)
	assert.NotNil(t, after.Nodes[0].ApprovedAt, "the approval is not saved")
}

// The run change feed lists the DAGs of the namespace that namespace names, to
// a caller with access to it. A key with no access to the default namespace
// once listed the default namespace's DAG names and change times.
func TestNamespaceParam_RunChangesNeedNamespaceAccess(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	server.Client().Post("/api/v1/dags/cleanup/start", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	feed := func(token, path string) api.DAGRunChanges {
		var changes api.DAGRunChanges
		server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &changes)
		return changes
	}
	changed := func(token, path string) []string {
		var names []string
		for _, change := range feed(token, path).Changes {
			names = append(names, change.FileName)
		}
		return names
	}
	require.Eventually(t, func() bool {
		return slices.Contains(changed(token, "/api/v1/dag-run-changes"), "cleanup")
	}, 15*time.Second, 100*time.Millisecond)

	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	resp := namespaceGet(t, server, viewer.Key, "/api/v1/dag-run-changes")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), `namespace "default" not found`)

	// A namespace's run events are read while a stream watches it, from the
	// time the reader starts, when the feed's since moves before its readAt.
	openStream(t, server, token, streamQuery("payments", "dagrunchanges:all"))
	require.Eventually(t, func() bool {
		changes := feed(viewer.Key, "/api/v1/dag-run-changes?namespace=Payments")
		return changes.Since.Before(changes.ReadAt)
	}, 15*time.Second, 100*time.Millisecond)
	server.Client().Post("/api/v1/dags/etl/start?namespace=payments", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	require.Eventually(t, func() bool {
		return slices.Contains(changed(viewer.Key, "/api/v1/dag-run-changes?namespace=Payments"), "etl")
	}, 15*time.Second, 100*time.Millisecond)
	assert.NotContains(t, changed(viewer.Key, "/api/v1/dag-run-changes?namespace=Payments"), "cleanup")
}

// A path that takes no namespace refuses one, rather than answer for
// another namespace.
func TestNamespaceParam_RefusedWhereNotTaken(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)

	resp := namespaceGet(t, server, token, "/api/v1/users?namespace=payments")
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "does not take the namespace parameter")

	// The refusal comes before the namespace is looked up, so a public path
	// refuses it without credentials.
	resp = server.Client().Get("/api/v1/health?namespace=payments").Send(t)
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "does not take the namespace parameter")
}

// Each namespace keeps the events of its own runs, and the event log reads
// those of the namespace the request names.
func TestNamespaceParam_EventsFromNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	for _, name := range []string{"default", "payments"} {
		paths, err := server.Config.NamespacePaths(name)
		require.NoError(t, err)
		events, err := fileeventstore.New(paths.EventStoreDir)
		require.NoError(t, err)
		require.NoError(t, eventstore.New(events).Emit(t.Context(), &eventstore.Event{
			ID:            name + "-event",
			OccurredAt:    time.Now(),
			Kind:          eventstore.KindDAGRun,
			Type:          eventstore.TypeDAGRunFailed,
			SourceService: eventstore.SourceServiceServer,
			DAGName:       name + "-dag",
			DAGRunID:      name + "-run",
			AttemptID:     "attempt",
		}))
		// The scheduler, which this server does not run, makes events readable.
		collector, err := fileeventstore.NewCollector(paths.EventStoreDir, 0)
		require.NoError(t, err)
		require.NoError(t, collector.DrainOnce(t.Context()))
	}
	eventDAGs := func(path string) []string {
		resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		var list api.ListEventLogs200JSONResponse
		resp.Unmarshal(t, &list)
		names := make([]string, 0, len(list.Entries))
		for _, entry := range list.Entries {
			names = append(names, valueOf(entry.DagName))
		}
		return names
	}

	assert.Equal(t, []string{"payments-dag"}, eventDAGs("/api/v1/event-logs?namespace=payments"))
	assert.Equal(t, []string{"default-dag"}, eventDAGs("/api/v1/event-logs"))
}

// A namespace's service DAG list reads the namespace's own restart backoff.
// The default namespace's backoff of a DAG of the same name counts three
// failures, which would push the next restart out to 21 seconds; the
// namespace keeps none, so the next restart comes after the first wait.
func TestNamespaceParam_ServiceDAGsReadNamespaceBackoff(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	spec := "restart_policy: always\nrestart_wait_sec: 5\nhist_retention_runs: 1\nsteps:\n  - run: echo hi\n"
	writeNamespaceSpec(t, server, "default", "svc", spec)
	writeNamespaceSpec(t, server, "payments", "svc", spec)

	payments, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(server.Context, "payments")
	require.NoError(t, err)
	serverStores := file.NewServerStores(server.Config)
	stores, err := file.NewNamespaceStores(server.Context, server.Config, serverStores, payments, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	end := time.Now().Add(-time.Minute).Truncate(time.Second).UTC()
	inNamespace := server.Helper
	inNamespace.DAGRunRepository = stores.DAGRunRepository
	seedRunAt(t, inNamespace, "svc", "crash-3", ir.Failed, ir.TriggerTypeRestart, end)
	require.NoError(t, serverStores.RestartBackoffStore.Save(server.Context, map[string]schedulerstate.RestartBackoff{
		"svc": {RunID: "crash-3", Failures: 3},
	}))
	// The list gives a restart time only while a scheduler runs.
	schedulers := file.NewServiceRegistry(server.Config)
	require.NoError(t, schedulers.Register(server.Context, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{
		ID: "scheduler", Status: serviceregistry.ServiceStatusActive, StartedAt: time.Now(),
	}))
	t.Cleanup(func() { schedulers.Unregister(server.Context) })

	resp := server.Client().Get("/api/v1/service-dags?namespace=payments").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)
	var list api.ListServiceDAGs200JSONResponse
	resp.Unmarshal(t, &list)
	require.Len(t, list.Dags, 1)
	require.NotNil(t, list.Dags[0].NextRestartAt)
	assert.Equal(t, end.Add(6*time.Second), list.Dags[0].NextRestartAt.UTC())
}

// A registered namespace whose stores cannot be opened answers 503, not 404,
// since it exists and a later request may succeed.
func TestNamespaceParam_UnopenedNamespaceUnavailable(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	paths, err := server.Config.NamespacePaths("broken")
	require.NoError(t, err)
	// A file where the namespace's state directory belongs keeps its stores
	// from opening.
	require.NoError(t, os.MkdirAll(filepath.Dir(paths.StateDir), 0o750))
	require.NoError(t, os.WriteFile(paths.StateDir, nil, 0o600))
	_, err = namespaceregistry.New(server.Config.Paths.DataDir).Create(server.Context, namespace.CreateInput{Name: "broken"})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		resp := namespaceGet(t, server, token, "/api/v1/dags?namespace=broken")
		return resp.Response.StatusCode() == http.StatusServiceUnavailable
	}, 15*time.Second, 100*time.Millisecond)
}
