// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// modelChoicesPath is the path of the model choices of a step of dag for
// consumer, in project when it is not empty.
func modelChoicesPath(project, dag, consumer string) string {
	query := url.Values{"dag": {dag}, "consumer": {consumer}}
	if project != "" {
		query.Set("project", project)
	}
	return "/api/v1/model-choices?" + query.Encode()
}

// The model choices of a step list the model connections of the DAG's
// owner. One whose protocols the consumer lacks is disabled with the
// reason, and each other one lists the models of its stored catalog, with
// the effort levels that both the consumer and the model accept. They name
// the connection and model of the DAG's llm block. A connection of another
// provider is no choice.
func TestListModelChoices(t *testing.T) {
	t.Parallel()
	server := modelConnectionServer(t)
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	// Fresh catalogs, so that no read of a provider is due.
	refreshed := time.Now().UTC().Truncate(time.Second)
	for name, models := range map[string][]connection.Model{
		"anthropic-main":   {{ID: "claude-sonnet-4-6", DisplayName: "Claude Sonnet 4.6", Efforts: []string{"low", "high", "max"}}},
		"openai-responses": {{ID: "gpt-5"}},
	} {
		conn, err := store.Get(server.Context, connection.Key{Workspace: secret.GlobalWorkspace, Name: name})
		require.NoError(t, err)
		catalog := &connection.ModelCatalog{Models: models, RefreshedAt: refreshed}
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

	pi := choices("pi")
	assert.Equal(t, "anthropic-main", valueOf(pi.LlmConnection))
	assert.Equal(t, "claude-sonnet-4-6", valueOf(pi.LlmModel))
	assert.Equal(t, []api.EffortLevel{api.EffortLevelLow, api.EffortLevelMedium, api.EffortLevelHigh, api.EffortLevelXhigh}, pi.Efforts)
	require.Equal(t, []string{"anthropic-main", "openai-responses"}, names(pi))
	anthropic := pi.Connections[0]
	assert.Nil(t, anthropic.DisabledReason)
	assert.Equal(t, api.ModelProtocolNameAnthropicMessages, valueOf(anthropic.Protocol))
	assert.Equal(t, "anthropic", anthropic.Preset)
	assert.Equal(t, []api.ModelChoiceModel{{
		Id: "claude-sonnet-4-6", DisplayName: new("Claude Sonnet 4.6"),
		Efforts: []api.EffortLevel{api.EffortLevelLow, api.EffortLevelHigh},
	}}, anthropic.Models)
	assert.True(t, refreshed.Equal(valueOf(anthropic.RefreshedAt)))
	// A model whose catalog lists no levels takes every level of the CLI.
	assert.Equal(t, []api.ModelChoiceModel{{Id: "gpt-5", Efforts: pi.Efforts}}, pi.Connections[1].Models)

	codex := choices("codex")
	require.Equal(t, []string{"anthropic-main", "openai-responses"}, names(codex))
	assert.Equal(t, `codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`,
		valueOf(codex.Connections[0].DisabledReason))
	assert.Nil(t, codex.Connections[0].Protocol)
	assert.Empty(t, codex.Connections[0].Models)
	assert.Equal(t, api.ModelProtocolNameOpenaiResponses, valueOf(codex.Connections[1].Protocol))

	// A chat step takes thinking in place of an effort.
	chat := choices("chat.completion")
	assert.Empty(t, chat.Efforts)
	require.Len(t, chat.Connections[0].Models, 1)
	assert.Empty(t, chat.Connections[0].Models[0].Efforts)
	assert.NotNil(t, chat.Connections[1].DisabledReason)

	server.Client().Get(modelChoicesPath("", "absent", "pi")).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Get(modelChoicesPath("", "choices", "gemini")).ExpectStatus(http.StatusBadRequest).Send(t)
}

// While projects are on, the model choices come from the project the
// request names, whose DAG the caller must be able to edit: a developer
// reads them, a viewer is refused, and a DAG of another project is not
// found.
func TestModelChoicesInProjects(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	// The deepseek preset has no models URL, so the create reads no models.
	server.Client().Post("/api/v1/connections?project=weather", api.CreateConnectionRequest{
		Name: "deepseek", Provider: new(api.CreateConnectionRequestProviderModel), Preset: new("deepseek"),
		Key: new("sk-test"), Services: []api.ConnectionServiceRequest{},
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	paths, err := server.Config.ProjectPaths("weather")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(paths.DAGsDir, 0o750))
	spec := "steps:\n  - run: echo ok\n"
	server.Client().Post("/api/v1/dags?project=weather", api.CreateNewDAGJSONRequestBody{Name: "forecast", Spec: &spec}).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	userToken := func(name string, role api.UserRole) string {
		t.Helper()
		createUser(t, server, token, newProjectUserRequest(name, api.ProjectGrant{Project: "weather", Role: role}))
		return loginAndGetToken(t, server, name, "testpass123")
	}
	developer, viewer := userToken("dev", api.UserRoleDeveloper), userToken("view", api.UserRoleViewer)

	var body api.ModelChoiceListResponse
	server.Client().Get(modelChoicesPath("weather", "forecast", "claude")).
		WithBearerToken(developer).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	require.Len(t, body.Connections, 1)
	assert.Equal(t, "deepseek", body.Connections[0].Name)
	assert.Equal(t, api.ModelProtocolNameAnthropicMessages, valueOf(body.Connections[0].Protocol))
	assert.Empty(t, body.Connections[0].Models)
	assert.Nil(t, body.LlmConnection)

	server.Client().Get(modelChoicesPath("weather", "forecast", "claude")).
		WithBearerToken(viewer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get(modelChoicesPath("", "forecast", "claude")).
		WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
}
