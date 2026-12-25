// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// modelChoicesPath is the path of the model choices of a step of dag for
// consumer, in namespace when it is not empty.
func modelChoicesPath(namespace, dag, consumer string) string {
	query := url.Values{"dag": {dag}, "consumer": {consumer}}
	if namespace != "" {
		query.Set("namespace", namespace)
	}
	return "/api/v1/model-choices?" + query.Encode()
}

// countingFetcher is a model catalog fetcher that counts its reads.
type countingFetcher struct{ reads atomic.Int32 }

func (f *countingFetcher) ReadModels(context.Context, *connection.Connection) ([]connection.Model, bool, error) {
	f.reads.Add(1)
	return []connection.Model{{ID: "fetched"}}, false, nil
}

// withCountingCatalog gives the server a model catalog reader whose reads
// fetcher counts.
func withCountingCatalog(t *testing.T, fetcher *countingFetcher) []test.HelperOption {
	t.Helper()
	var reader *modelcatalog.Reader
	return []test.HelperOption{
		test.WithBeforeServe(func(helper test.Helper) {
			stores := persisfile.NewServerStores(helper.Config)
			store, err := stores.ConnectionStore()
			require.NoError(t, err)
			reader, err = modelcatalog.New(modelcatalog.Config{
				Store: store, Locks: stores.ConnectionLocks(), CatalogLocks: stores.ConnectionCatalogLocks(), Fetcher: fetcher,
				RefreshAge: 24 * time.Hour, ReadTimeout: 25 * time.Second,
			})
			require.NoError(t, err)
		}),
		test.WithServerOptions(frontend.WithAPIOption(func(a *apiv1.API) { apiv1.WithModelCatalog(reader)(a) })),
	}
}

// The model choices of a step list the model connections of the DAG's
// owner. One whose protocols the consumer lacks is disabled with the
// reason, and each other one lists the models of its saved catalog, with
// the effort levels that both the consumer and the model accept. They name
// the connection and model of the DAG's llm block, and the aliases of the
// consumer's CLI. A connection of another provider is no choice. A stale or
// missing catalog starts no read.
func TestListModelChoices(t *testing.T) {
	t.Parallel()
	fetcher := &countingFetcher{}
	server := modelConnectionServer(t, withCountingCatalog(t, fetcher)...)
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	// mistral has a models URL and no catalog.
	_, err = store.Create(server.Context, &connection.Connection{
		Workspace: namespace.DefaultName, Name: "mistral", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "mistral", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIChat: {Origin: "https://api.mistral.ai", Auth: connection.AuthBearer},
		}},
	})
	require.NoError(t, err)
	// The catalog of openai-responses is two days old.
	refreshed := time.Now().UTC().Truncate(time.Second)
	for name, catalog := range map[string]*connection.ModelCatalog{
		"anthropic-main": {RefreshedAt: refreshed, Models: []connection.Model{
			{ID: "claude-sonnet-4-6", DisplayName: "Claude Sonnet 4.6", Efforts: []string{"low", "high", "max"}},
		}},
		"openai-responses": {RefreshedAt: refreshed.Add(-48 * time.Hour), Models: []connection.Model{{ID: "gpt-5"}}},
	} {
		conn, err := store.Get(server.Context, connection.Key{Workspace: namespace.DefaultName, Name: name})
		require.NoError(t, err)
		require.NoError(t, store.SaveModelCatalog(server.Context, conn, catalog, func() error { return nil }))
	}
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "choices", []byte(
		"llm: {connection: anthropic-main, model: claude-sonnet-4-6}\nsteps:\n  - run: echo ok\n"))
	choices := func(consumer string) api.ModelChoiceListResponse {
		t.Helper()
		var body api.ModelChoiceListResponse
		server.Client().Get(modelChoicesPath("", "choices", consumer)).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
		return body
	}
	names := func(body api.ModelChoiceListResponse) []string {
		var names []string
		for _, choice := range body.Connections {
			names = append(names, choice.Name)
		}
		return names
	}

	// droid accepts no max, so the max of a model's catalog is no choice.
	droid := choices("droid")
	assert.Equal(t, "anthropic-main", valueOf(droid.LlmConnection))
	assert.Equal(t, "claude-sonnet-4-6", valueOf(droid.LlmModel))
	assert.Equal(t, []api.EffortLevel{api.EffortLevelLow, api.EffortLevelMedium, api.EffortLevelHigh, api.EffortLevelXhigh}, droid.Efforts)
	require.Equal(t, []string{"anthropic-main", "mistral", "openai-responses"}, names(droid))
	anthropic := droid.Connections[0]
	assert.Nil(t, anthropic.DisabledReason)
	assert.Equal(t, api.ModelProtocolNameAnthropicMessages, valueOf(anthropic.Protocol))
	assert.Equal(t, "anthropic", anthropic.Preset)
	assert.Equal(t, []api.ModelChoiceModel{{
		Id: "claude-sonnet-4-6", DisplayName: new("Claude Sonnet 4.6"),
		Efforts: []api.EffortLevel{api.EffortLevelLow, api.EffortLevelHigh},
	}}, anthropic.Models)
	assert.True(t, refreshed.Equal(valueOf(anthropic.RefreshedAt)))
	assert.Empty(t, droid.Connections[1].Models, "a connection without a catalog has no models")
	// A model whose catalog lists no levels takes every level of the CLI.
	assert.Equal(t, []api.ModelChoiceModel{{Id: "gpt-5", Efforts: droid.Efforts}}, droid.Connections[2].Models)
	assert.Empty(t, droid.Aliases, "droid documents no aliases")
	assert.Equal(t, []string{"fable", "haiku", "opus", "sonnet"}, choices("claude").Aliases)

	codex := choices("codex")
	require.Equal(t, []string{"anthropic-main", "mistral", "openai-responses"}, names(codex))
	assert.Equal(t, `codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`,
		valueOf(codex.Connections[0].DisabledReason))
	assert.Nil(t, codex.Connections[0].Protocol)
	assert.Empty(t, codex.Connections[0].Models)
	assert.Equal(t, api.ModelProtocolNameOpenaiResponses, valueOf(codex.Connections[2].Protocol))

	// A chat step takes thinking in place of an effort.
	chat := choices("chat.completion")
	assert.Empty(t, chat.Efforts)
	assert.Empty(t, chat.Aliases)
	require.Len(t, chat.Connections[0].Models, 1)
	assert.Empty(t, chat.Connections[0].Models[0].Efforts)
	assert.NotNil(t, chat.Connections[2].DisabledReason)

	server.Client().Get(modelChoicesPath("", "absent", "pi")).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Get(modelChoicesPath("", "choices", "cursor")).ExpectStatus(http.StatusBadRequest).Send(t)
	// The DAG is named as the editor names it: a file name, not a path.
	for _, dag := range []string{"", "team/choices", "../choices"} {
		server.Client().Get(modelChoicesPath("", dag, "pi")).ExpectStatus(http.StatusBadRequest).Send(t)
	}
	assert.Never(t, func() bool { return fetcher.reads.Load() > 0 }, time.Second, 50*time.Millisecond,
		"the choices start no read of a stale or missing catalog")
}

// While namespaces are on, the model choices come from the namespace the
// request names, whose DAG the caller must be able to edit: a developer
// reads them, a viewer is refused, and so is a developer for a library DAG,
// which only an admin edits. A DAG of another namespace is not found, and
// the error names the namespace that has it.
func TestModelChoicesInNamespaces(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.ConnectionsEnabled = true
		cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
		require.NoError(t, os.MkdirAll(cfg.Paths.AltDAGsDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.AltDAGsDir, "shared.yaml"), []byte(libraryTestDAG), 0o600))
	})
	// The deepseek preset has no models URL, so the create reads no models.
	server.Client().Post("/api/v1/connections?namespace=infra", api.CreateConnectionRequest{
		Name: "deepseek", Provider: new(api.CreateConnectionRequestProviderModel), Preset: new("deepseek"),
		Key: new("sk-test"), Services: []api.ConnectionServiceRequest{},
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	userToken := func(name string, role api.UserRole) string {
		t.Helper()
		createUser(t, server, token, newNamespaceUserRequest(name, api.NamespaceGrant{Namespace: "infra", Role: role}))
		return loginAndGetToken(t, server, name, "testpass123")
	}
	developer, viewer := userToken("dev", api.UserRoleDeveloper), userToken("view", api.UserRoleViewer)

	var body api.ModelChoiceListResponse
	server.Client().Get(modelChoicesPath("infra", "report", "claude")).
		WithBearerToken(developer).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	require.Len(t, body.Connections, 1)
	assert.Equal(t, "deepseek", body.Connections[0].Name)
	assert.Equal(t, api.ModelProtocolNameAnthropicMessages, valueOf(body.Connections[0].Protocol))
	assert.Empty(t, body.Connections[0].Models)
	assert.Nil(t, body.LlmConnection)

	server.Client().Get(modelChoicesPath("infra", "report", "claude")).
		WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get(modelChoicesPath("infra", "shared", "claude")).
		WithBearerToken(developer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get(modelChoicesPath("infra", "shared", "claude")).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	resp := server.Client().Get(modelChoicesPath("", "report", "claude")).
		WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
	assert.Equal(t, "DAG report not found in namespace default; namespaces with a DAG of that name: infra", errorMessage(t, resp))
}

// A DAG in a workspace that the caller cannot see is answered as a missing
// DAG is, so the answer does not tell that it exists.
func TestModelChoicesHiddenDAG(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true })
	token := getAdminToken(t, server)
	for _, name := range []string{"private", "other"} {
		server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: name}).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "secret", []byte("labels: [workspace=private]\nsteps:\n  - run: echo ok\n"))
	keyRequest := newCreateAPIKeyRequest("other-workspace", api.UserRoleViewer)
	keyRequest.WorkspaceAccess = &api.WorkspaceAccess{Grants: []api.WorkspaceGrant{{Workspace: "other", Role: api.UserRoleDeveloper}}}
	var key api.CreateAPIKeyResponse
	server.Client().Post("/api/v1/api-keys", keyRequest).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &key)

	hidden := server.Client().Get(modelChoicesPath("", "secret", "pi")).WithBearerToken(key.Key).
		ExpectStatus(http.StatusNotFound).Send(t)
	missing := server.Client().Get(modelChoicesPath("", "absent", "pi")).WithBearerToken(key.Key).
		ExpectStatus(http.StatusNotFound).Send(t)
	assert.Equal(t, strings.Replace(errorMessage(t, missing), "absent", "secret", 1), errorMessage(t, hidden))
	server.Client().Get(modelChoicesPath("", "secret", "pi")).WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)
}

// A connection that a step can use offers the effort levels that the CLI
// accepts on its protocol: kilo takes no level above high on
// gemini-generate-content. The choices still give every level of the CLI,
// which a step whose connection is not read takes (Spec 093 "CLIs").
func TestModelChoicesProtocolEfforts(t *testing.T) {
	t.Parallel()
	server := modelConnectionServer(t)
	addGeminiConnection(t, server)
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, "choices", []byte("steps:\n  - run: echo ok\n"))

	var body api.ModelChoiceListResponse
	server.Client().Get(modelChoicesPath("", "choices", "kilo")).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	efforts := map[string][]api.EffortLevel{}
	for _, choice := range body.Connections {
		efforts[choice.Name] = choice.Efforts
	}
	assert.Contains(t, body.Efforts, api.EffortLevelMax)
	assert.Contains(t, efforts["anthropic-main"], api.EffortLevelMax)
	assert.Contains(t, efforts["gemini-main"], api.EffortLevelHigh)
	assert.NotContains(t, efforts["gemini-main"], api.EffortLevelXhigh)
}
