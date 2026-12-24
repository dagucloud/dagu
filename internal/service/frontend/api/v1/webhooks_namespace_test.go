// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiimpl "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const namespaceHookSpec = "steps:\n  - name: s\n    command: echo hi\n"

// namespaceWebhookServer is a server with namespaces on, whose
// webhook requests reach every registered namespace.
type namespaceWebhookServer struct {
	test.Server
	stores *persisfile.ServerStores
	late   *lateWebhookNamespaces
}

// lateWebhookNamespaces passes calls to the namespaces set once the server's
// configuration is known.
type lateWebhookNamespaces struct {
	inner atomic.Pointer[apiimpl.WebhookNamespaces]
}

func (l *lateWebhookNamespaces) Get(ctx context.Context, name string) (*apiimpl.WebhookNamespace, error) {
	return (*l.inner.Load()).Get(ctx, name)
}

func (l *lateWebhookNamespaces) Migrated(ctx context.Context, dagName string) (*apiimpl.WebhookNamespace, error) {
	return (*l.inner.Load()).Migrated(ctx, dagName)
}

func (l *lateWebhookNamespaces) Library(ctx context.Context, path string) (bool, error) {
	return (*l.inner.Load()).Library(ctx, path)
}

// setupNamespaceWebhookServer starts a server with the given namespaces
// registered, and waits until their stores are open. The namespaces are
// registered before the store cache starts, so its first read of the
// registry opens them; a namespace registered later would wait for the
// cache's next poll, seconds away.
func setupNamespaceWebhookServer(t *testing.T, namespaces ...namespace.CreateInput) *namespaceWebhookServer {
	t.Helper()
	late := &lateWebhookNamespaces{}
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.NamespacesEnabled = true
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		}),
		test.WithServerOptions(
			frontend.WithLicenseManager(defaultTestLicenseManager()),
			frontend.WithAPIOption(apiimpl.WithWebhookNamespaces(late)),
		),
	)
	cfg := server.Config
	stores := persisfile.NewServerStores(cfg)
	defaults, err := persisfile.NewNamespaceStores(server.Context, cfg, stores, namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	registered := make([]namespace.Namespace, 0, len(namespaces))
	for _, in := range namespaces {
		p, err := registry.Create(context.Background(), in)
		require.NoError(t, err)
		registered = append(registered, p)
	}
	cache := persisfile.NewNamespaceStoreCache(registry, defaults,
		func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return persisfile.NewNamespaceStores(ctx, cfg, stores, p, persisfile.NamespaceStoreOptions{})
		},
		stores.NamespaceReleases,
	)
	go cache.Run(server.Context)
	for _, p := range registered {
		require.Eventually(t, func() bool {
			_, ok := cache.Get(p.ID)
			return ok
		}, 10*time.Second, 20*time.Millisecond)
	}
	webhookNamespaces := frontendfile.NewWebhookNamespaces(cfg, stores, registry, cache)
	late.inner.Store(&webhookNamespaces)

	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)
	return &namespaceWebhookServer{Server: server, stores: stores, late: late}
}

// writeDAG writes a DAG file of the namespace called name.
func (s *namespaceWebhookServer) writeDAG(t *testing.T, namespaceName, dagName string) {
	t.Helper()
	dir := s.Config.Paths.DAGsDir
	if namespaceName != namespace.DefaultName {
		dir = filepath.Join(s.Config.Paths.NamespacesDir, namespaceName)
	}
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, dagName+".yaml"), []byte(namespaceHookSpec), 0o600))
}

// createWebhook gives the DAG of the namespace called name a webhook and
// returns its token.
func (s *namespaceWebhookServer) createWebhook(t *testing.T, namespaceName, dagName string) string {
	t.Helper()
	settings, err := persisfile.NewNamespaceSettings(s.Config, s.stores, namespaceName)
	require.NoError(t, err)
	webhooks, err := settings.WebhookStore(nil)
	require.NoError(t, err)
	result, err := authservice.New(nil, authservice.Config{}, authservice.WithWebhookStore(webhooks)).
		CreateWebhook(context.Background(), dagName, "admin")
	require.NoError(t, err)
	return result.FullToken
}

// trigger posts to a webhook URL and returns the response.
func (s *namespaceWebhookServer) trigger(t *testing.T, path, token string, status int) api.WebhookResponse {
	t.Helper()
	resp := s.Client().Post("/api/v1/webhooks/"+path, api.WebhookRequest{}).
		WithBearerToken(token).ExpectStatus(status).Send(t)
	var result api.WebhookResponse
	if status == http.StatusOK {
		resp.Unmarshal(t, &result)
	}
	return result
}

// requireRunIn requires that the run was queued in the named namespace and
// in no other of names.
func (s *namespaceWebhookServer) requireRunIn(t *testing.T, owner string, run api.WebhookResponse, names ...string) {
	t.Helper()
	ref := ir.NewDAGRunRef(run.DagName, run.DagRunId)
	for _, name := range names {
		stores, err := persisfile.NewNamespaceStores(context.Background(), s.Config, s.stores,
			namespace.Namespace{Name: name}, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		_, err = stores.DAGRunRepository.FindAttempt(context.Background(), ref)
		if name == owner {
			assert.NoError(t, err, "run in namespace %s", name)
		} else {
			assert.Error(t, err, "run in namespace %s", name)
		}
	}
}

// A per-namespace URL authenticates with that namespace's webhook, matching the
// namespace's name in any case, and queues the run in that namespace. A namespace
// that is not registered is not found.
func TestNamespaceWebhookAuthenticatesWithNamespaceWebhook(t *testing.T) {
	t.Parallel()
	server := setupNamespaceWebhookServer(t, namespace.CreateInput{Name: "weather"})
	server.writeDAG(t, "weather", "hook")
	token := server.createWebhook(t, "weather", "hook")

	for _, path := range []string{"weather/hook", "Weather/hook"} {
		run := server.trigger(t, path, token, http.StatusOK)
		server.requireRunIn(t, "weather", run, "weather", namespace.DefaultName)
	}
	stores, err := persisfile.NewNamespaceStores(context.Background(), server.Config, server.stores,
		namespace.Namespace{Name: "weather"}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	queued, err := stores.QueueStore.Len(context.Background(), "hook")
	require.NoError(t, err)
	assert.Equal(t, 2, queued)

	server.trigger(t, "weather/hook", "dagu_wh_wrong", http.StatusUnauthorized)
	// The URL without a namespace reaches the default namespace, which has no
	// webhook for the DAG.
	server.trigger(t, "hook", token, http.StatusUnauthorized)
	server.trigger(t, "nowhere/hook", token, http.StatusNotFound)
}

func TestWebhookFilterReplacement(t *testing.T) {
	server := setupNamespaceWebhookServer(t)
	admin := getWebhookAdminToken(t, server.Server)
	server.writeDAG(t, namespace.DefaultName, "hook")
	const base = "/api/v1/dags/hook/webhook"
	read := func() api.WebhookDetails {
		var details api.WebhookDetails
		server.Client().Get(base).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
		return details
	}
	write := func(id, filter string, status int) {
		server.Client().Put(base+"/filter", map[string]string{"expectedWebhookId": id, "jqFilter": filter}).
			WithBearerToken(admin).ExpectStatus(status).Send(t)
	}
	server.createWebhook(t, namespace.DefaultName, "hook")
	old := read()
	server.Client().Delete(base).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.createWebhook(t, namespace.DefaultName, "hook")
	replacement := read()
	write(replacement.Id.String(), ".replacement", http.StatusOK)
	for _, filter := range []string{".stale", ""} {
		write(old.Id.String(), filter, http.StatusConflict)
		require.Equal(t, ".replacement", read().JqFilter)
	}
	write(replacement.Id.String(), "", http.StatusOK)
	require.Empty(t, read().JqFilter)
}

func TestWebhookFilterDisabledProfile(t *testing.T) {
	server := setupNamespaceWebhookServer(t)
	admin := getWebhookAdminToken(t, server.Server)
	server.writeDAG(t, namespace.DefaultName, "hook")
	token := server.createWebhook(t, namespace.DefaultName, "hook")
	duplicate := api.WebhookRequest{DagRunId: new("existing")}
	server.Client().Post("/api/v1/webhooks/hook", duplicate).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Post("/api/v1/profiles", api.CreateRuntimeProfileJSONRequestBody{Name: "prod"}).
		WithBearerToken(admin).ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Put("/api/v1/dags/hook/settings", api.UpdateDAGSettingsJSONRequestBody{Profile: new(api.RuntimeProfileName("prod"))}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Patch("/api/v1/profiles/prod", api.UpdateRuntimeProfileJSONRequestBody{Status: new(api.RuntimeProfileStatusDisabled)}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Put("/api/v1/dags/hook/webhook/filter", map[string]string{"jqFilter": ".ok"}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	for _, path := range []string{"/api/v1/webhooks/hook", "/api/v1/webhooks/default/hook"} {
		server.Client().Post(path, map[string]bool{"ok": false}).WithBearerToken(token).
			WithHeader("X-Dagu-Profile", "forbidden").ExpectStatus(http.StatusForbidden).Send(t)
		server.Client().Post(path, map[string]bool{"ok": false}).WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
		server.Client().Post(path, map[string]bool{"ok": true}).WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
	}
	server.Client().Put("/api/v1/dags/hook/webhook/filter", map[string]string{"jqFilter": ""}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	for _, path := range []string{"/api/v1/webhooks/hook", "/api/v1/webhooks/default/hook"} {
		server.Client().Post(path, duplicate).WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
		server.Client().Post(path, duplicate).WithBearerToken(token).
			WithHeader("X-Dagu-Profile", "forbidden").ExpectStatus(http.StatusForbidden).Send(t)
	}
}

func TestWebhookFilterRetry(t *testing.T) {
	server := setupNamespaceWebhookServer(t)
	admin := getWebhookAdminToken(t, server.Server)
	server.writeDAG(t, namespace.DefaultName, "hook")
	token := server.createWebhook(t, namespace.DefaultName, "hook")
	server.writeDAG(t, namespace.DefaultName, "other")
	other := server.createWebhook(t, namespace.DefaultName, "other")
	server.Client().Post("/api/v1/webhooks/other", api.WebhookRequest{DagRunId: new("shared")}).
		WithBearerToken(other).ExpectStatus(http.StatusOK).Send(t)
	save := func(filter string) {
		t.Helper()
		server.Client().Put("/api/v1/dags/hook/webhook/filter", map[string]string{"jqFilter": filter}).
			WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	}
	for path, id := range map[string]string{
		"/api/v1/webhooks/hook":         "direct",
		"/api/v1/webhooks/default/hook": "namespaced",
	} {
		post := func(id string, status int) {
			t.Helper()
			server.Client().Post(path, api.WebhookRequest{DagRunId: &id}).
				WithBearerToken(token).ExpectStatus(status).Send(t)
		}
		// The unfiltered route checks IDs across DAGs in this namespace.
		post("shared", http.StatusConflict)
		save("true")
		post(id, http.StatusOK)
		post(id, http.StatusConflict)
		save("false")
		server.Client().Post(path, api.WebhookRequest{DagRunId: &id}).
			WithBearerToken("dagu_wh_wrong").ExpectStatus(http.StatusUnauthorized).Send(t)
		post(id, http.StatusNoContent)
		post("new", http.StatusNoContent)
		post("../bad", http.StatusNoContent)
		save("")
	}
	stores, err := persisfile.NewNamespaceStores(t.Context(), server.Config, server.stores,
		namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	queued, err := stores.QueueStore.Len(t.Context(), "hook")
	require.NoError(t, err)
	assert.Equal(t, 2, queued)
	runs, err := stores.DAGRunRepository.ListStatuses(t.Context(), persis.DAGRunListOptions{ExactName: "hook"})
	require.NoError(t, err)
	assert.Len(t, runs, 2)
}

type failingWebhookHistory struct {
	persis.DAGRunStore
	reads atomic.Int32
}

func (s *failingWebhookHistory) QueryStatuses(context.Context, persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	s.reads.Add(1)
	return persis.DAGRunStatusPage{}, errors.New("history unavailable")
}

func TestWebhookFilterUnavailableHistory(t *testing.T) {
	server := setupNamespaceWebhookServer(t, namespace.CreateInput{Name: "weather"})
	server.writeDAG(t, "weather", "hook")
	token := server.createWebhook(t, "weather", "hook")
	target, err := server.late.Get(t.Context(), "weather")
	require.NoError(t, err)
	_, err = target.Webhooks.UpdateByDAGName(t.Context(), "hook", func(wh *auth.Webhook) error {
		wh.JQFilter = `.dagRunId == "accepted"`
		return nil
	})
	require.NoError(t, err)
	history := &failingWebhookHistory{}
	target.DAGRunRepository = persis.NewDAGRunRepository(history, nil, persis.DAGRunRepositoryOptions{})
	server.trigger(t, "weather/hook", token, http.StatusNoContent)
	server.Client().Post("/api/v1/webhooks/weather/hook", api.WebhookRequest{DagRunId: new("skipped")}).
		WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
	assert.Zero(t, history.reads.Load())
	server.Client().Post("/api/v1/webhooks/weather/hook", api.WebhookRequest{DagRunId: new("accepted")}).
		WithBearerToken(token).ExpectStatus(http.StatusInternalServerError).Send(t)
	assert.EqualValues(t, 1, history.reads.Load())
}

func TestWebhookCommentFilter(t *testing.T) {
	server := setupNamespaceWebhookServer(t)
	admin := getWebhookAdminToken(t, server.Server)
	server.writeDAG(t, namespace.DefaultName, "hook")
	token := server.createWebhook(t, namespace.DefaultName, "hook")
	const base = "/api/v1/dags/hook/webhook"
	const command = `.comment | test("^/deploy(\\s|$)"; "i")`
	server.Client().Put(base+"/filter", map[string]string{"jqFilter": command}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	for _, bad := range []string{
		`.comment | test("[")`, `.comment | test("x"; "g")`, `.comment | contains(.input)`,
		`.comment | test("(?:abcdefghij){1000}")`,
	} {
		server.Client().Put(base+"/filter", map[string]string{"jqFilter": bad}).
			WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	}
	var details api.WebhookDetails
	server.Client().Get(base).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.Equal(t, command, details.JqFilter)
	for _, path := range []string{"/api/v1/webhooks/hook", "/api/v1/webhooks/default/hook"} {
		server.Client().Post(path, map[string]string{"comment": "/deployment"}).
			WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
		server.Client().Post(path, map[string]string{"comment": "/DEPLOY staging"}).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	}
}

func TestWebhookFilter(t *testing.T) {
	server := setupNamespaceWebhookServer(t, namespace.CreateInput{Name: "weather"})
	admin := getWebhookAdminToken(t, server.Server)
	server.writeDAG(t, namespace.DefaultName, "hook")
	server.writeDAG(t, "weather", "hook")
	token := server.createWebhook(t, namespace.DefaultName, "hook")
	other := server.createWebhook(t, "weather", "hook")
	const base = "/api/v1/dags/hook/webhook"
	const filter = `.object_kind == "push" and .ref == "refs/heads/main"`
	save := func(expr string) {
		server.Client().Put(base+"/filter", map[string]string{"jqFilter": expr}).
			WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	}
	save(filter)
	for _, request := range []map[string]any{{}, {"jqFilter": nil}, {"jqFilter": "env"}, {"jqFilter": "true, true"}} {
		server.Client().Put(base+"/filter", request).WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	}
	server.Client().Post(base+"/toggle", api.WebhookToggleRequest{Enabled: true}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	var details api.WebhookDetails
	server.Client().Get(base).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.Equal(t, filter, details.JqFilter)
	// A webhook for the same DAG in another namespace remains unfiltered.
	server.trigger(t, "weather/hook", other, http.StatusOK)
	stores, err := persisfile.NewNamespaceStores(t.Context(), server.Config, server.stores,
		namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	// A valid payload can be forwarded unchanged when filtering is off.
	raw := json.RawMessage(`{"object_kind":"push","ref":"refs/heads/main","payload":{"ok":true},"other":"` + "\xff" + `"}`)
	for _, path := range []string{"hook", "default/hook"} {
		server.trigger(t, path, "dagu_wh_wrong", http.StatusUnauthorized)
		bad := server.Client().Post("/api/v1/webhooks/"+path, raw).
			WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
		assert.NotContains(t, string(bad.Response.Body()), "dagRunId")
		oversized := json.RawMessage(`{"nested":[` + strings.Repeat("9", 513) + `]}`)
		server.Client().Post("/api/v1/webhooks/"+path, oversized).
			WithBearerToken(token).ExpectStatus(http.StatusUnprocessableEntity).Send(t)
		for _, event := range []map[string]any{
			{"object_kind": "push", "ref": "refs/heads/feature"},
			{"object_kind": "tag_push", "ref": "refs/tags/main"},
			{"object_kind": "merge_request", "ref": "refs/heads/main"},
			{"object_kind": "push"}, {"ref": "refs/heads/main"}, {},
			{"payload": map[string]string{"object_kind": "push", "ref": "refs/heads/main"}},
		} {
			resp := server.Client().Post("/api/v1/webhooks/"+path, event).
				WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
			assert.Empty(t, resp.Response.Body())
		}
		save(".data.ok")
		resp := server.Client().Post("/api/v1/webhooks/"+path, map[string]string{"data": "private-value"}).
			WithBearerToken(token).ExpectStatus(http.StatusUnprocessableEntity).Send(t)
		assert.NotContains(t, string(resp.Response.Body()), "private-value")
		save(filter)
	}
	runs, err := stores.DAGRunRepository.ListStatuses(t.Context(), persis.DAGRunListOptions{ExactName: "hook"})
	require.NoError(t, err)
	assert.Empty(t, runs)
	queued, err := stores.QueueStore.Len(t.Context(), "hook")
	require.NoError(t, err)
	assert.Zero(t, queued)

	for _, path := range []string{"hook", "default/hook"} {
		event := map[string]any{"object_kind": "push", "ref": "refs/heads/main"}
		if path == "default/hook" {
			event["payload"] = map[string]string{"ref": "other"}
		}
		var run api.WebhookResponse
		server.Client().Post("/api/v1/webhooks/"+path, event).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &run)
		server.requireRunIn(t, namespace.DefaultName, run, namespace.DefaultName)
	}
	queued, err = stores.QueueStore.Len(t.Context(), "hook")
	require.NoError(t, err)
	assert.Equal(t, 2, queued)
	save(" \n")
	server.trigger(t, "hook", token, http.StatusOK)
	for _, path := range []string{"hook", "default/hook"} {
		server.Client().Post("/api/v1/webhooks/"+path, raw).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	}
}

// The default namespace's webhooks answer both its per-namespace URL and the
// URL without a namespace.
func TestNamespaceWebhookDefaultNamespace(t *testing.T) {
	t.Parallel()
	server := setupNamespaceWebhookServer(t)
	server.writeDAG(t, namespace.DefaultName, "plain")
	token := server.createWebhook(t, namespace.DefaultName, "plain")

	run := server.trigger(t, "default/plain", token, http.StatusOK)
	server.requireRunIn(t, namespace.DefaultName, run, namespace.DefaultName)
	server.trigger(t, "plain", token, http.StatusOK)
}

// unopenedNamespaces has every namespace registered and none open.
type unopenedNamespaces struct{}

func (unopenedNamespaces) Get(_ context.Context, name string) (*apiimpl.WebhookNamespace, error) {
	return nil, errors.New("the stores of namespace " + name + " are not open")
}

func (unopenedNamespaces) Migrated(context.Context, string) (*apiimpl.WebhookNamespace, error) {
	return nil, errors.New("the stores of namespace weather are not open")
}

func (unopenedNamespaces) Library(context.Context, string) (bool, error) {
	return false, nil
}

// A registered namespace whose stores are not open yet answers 503, which
// webhook senders retry, rather than 404, which they do not. So does the
// URL without a namespace of a DAG that migration placed in such a namespace.
func TestNamespaceWebhookNotOpenUnavailable(t *testing.T) {
	t.Parallel()
	server := setupNamespaceWebhookServer(t)
	var namespaces apiimpl.WebhookNamespaces = unopenedNamespaces{}
	server.late.inner.Store(&namespaces)

	server.trigger(t, "weather/hook", "dagu_wh_token", http.StatusServiceUnavailable)
	server.trigger(t, "hook", "dagu_wh_token", http.StatusServiceUnavailable)
}

// While namespaces are off, a per-namespace URL is not found.
func TestNamespaceWebhookOffNotFound(t *testing.T) {
	t.Parallel()
	server := setupWebhookTestServer(t)
	token := getWebhookAdminToken(t, server)
	createTestDAG(t, server, token, "plain")
	resp := server.Client().Post("/api/v1/dags/plain/webhook", nil).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var created api.WebhookCreateResponse
	resp.Unmarshal(t, &created)

	server.Client().Post("/api/v1/webhooks/default/plain", api.WebhookRequest{}).
		WithBearerToken(created.Token).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post("/api/v1/webhooks/plain", api.WebhookRequest{}).
		WithBearerToken(created.Token).ExpectStatus(http.StatusOK).Send(t)
}
