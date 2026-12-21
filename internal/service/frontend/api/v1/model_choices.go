// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// ListModelChoices lists the model connections that a step of a DAG can
// name for a consumer, with the models of each one's stored catalog, the
// aliases of the consumer's CLI, and the connection and model of the DAG's
// llm block. The caller may edit the DAG and read the connections of its
// owner. It finds the DAG through the saved DAG listing, reads the records
// of the owner's connections and the saved catalog of each one that the
// step can use, and starts no catalog read.
func (a *API) ListModelChoices(ctx context.Context, request api.ListModelChoicesRequestObject) (api.ListModelChoicesResponseObject, error) {
	if a.connectionStore == nil || a.connectEngine == nil {
		return nil, errConnectionsUnavailable
	}
	consumer := spec.RefConsumer(request.Params.Consumer)
	if !consumer.IsModel() {
		return nil, badConnectionRequest(fmt.Sprintf("consumer %q is neither %s nor a CLI with an adapter", consumer.Name, connection.ChatCompletion.Name))
	}
	name := request.Params.Dag
	if name == "" {
		return nil, badConnectionRequest("dag is empty")
	}
	if err := ir.ValidateDAGName(name); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	notFound := &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    fmt.Sprintf("DAG %s not found", name),
	}
	dag, err := a.dagRepository.GetSavedDetails(ctx, name, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		// The namespaces that have the DAG are named only to a caller that
		// the external policy does not decide for.
		if _, external := extauthz.SubjectFromContext(ctx); external {
			return nil, notFound
		}
		return nil, a.dagNotFoundInNamespaceBy(ctx, name, notFound, hasSavedDAG)
	}
	// A DAG the caller cannot see is answered as a missing one.
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		if _, _, status := a.resolveError(err); status == http.StatusNotFound {
			return nil, notFound
		}
		return nil, err
	}
	if err := a.requireDAGEdit(ctx, name, dag); err != nil {
		return nil, err
	}
	owner, ok := a.dagConnectionOwner(dag)
	if !ok {
		return nil, badConnectionRequest(fmt.Sprintf("DAG %q: its workspace labels name no single valid workspace", name))
	}
	// The caller reads the owner's connections as GET /connections does. A
	// namespace's connections take no workspace.
	var workspace *string
	if a.connectionNamespace() == "" {
		workspace = new(connectionWorkspaceToAPI(owner))
	}
	if _, err := a.connectionWorkspace(ctx, workspace, auth.Role.IsSet); err != nil {
		return nil, err
	}
	conns, err := a.connectionStore.List(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("failed to list connections: %w", err)
	}
	resp := api.ListModelChoices200JSONResponse{
		Efforts:     consumerEfforts(consumer.Name, ""),
		Aliases:     nonNil(modelAliases(consumer.Name)),
		Connections: []api.ModelChoice{},
	}
	if llm := dag.LLM; llm != nil && llm.Connection != "" {
		resp.LlmConnection = &llm.Connection
		if len(llm.Models) == 0 {
			resp.LlmModel = ptrOf(llm.Model)
		}
	}
	for _, conn := range conns {
		if conn.Provider.HoldsModelKey() && conn.Model != nil {
			resp.Connections = append(resp.Connections, a.modelChoice(ctx, conn, consumer))
		}
	}
	return resp, nil
}

// hasSavedDAG reports whether dags find the DAG called name in their saved
// listing.
func hasSavedDAG(ctx context.Context, dags *persis.DAGRepository, name string) bool {
	return dags.HasSaved(ctx, name)
}

// modelChoice returns conn, a model connection, as a choice of a step of
// consumer. Only a connection that the step can use reads its saved catalog.
func (a *API) modelChoice(ctx context.Context, conn *connection.Connection, consumer connection.Consumer) api.ModelChoice {
	choice := api.ModelChoice{
		Name:          conn.Name,
		Preset:        conn.Model.Preset,
		AllowedModels: nonNil(conn.Model.AllowedModels),
		Efforts:       []api.EffortLevel{},
		Models:        []api.ModelChoiceModel{},
	}
	protocol, err := conn.ProtocolFor(consumer)
	if err != nil {
		choice.DisabledReason = new(err.Error())
		return choice
	}
	choice.Protocol = new(api.ModelProtocolName(protocol))
	choice.Efforts = consumerEfforts(consumer.Name, protocol)
	if _, ok := conn.Model.ModelsProtocol(); !ok {
		return choice
	}
	catalog, err := a.connectionStore.ModelCatalog(ctx, conn)
	if errors.Is(err, connection.ErrCatalogNotFound) {
		return choice
	}
	if err != nil {
		// A catalog only serves suggestions, so the connection is listed
		// without models.
		logger.Warn(ctx, "Failed to read the model catalog of a connection", tag.Name(conn.Name), tag.Error(err))
		return choice
	}
	choice.Truncated, choice.RefreshedAt = catalog.Truncated, ptrOf(catalog.RefreshedAt)
	for _, m := range catalog.Models {
		choice.Models = append(choice.Models, api.ModelChoiceModel{
			Id: m.ID, DisplayName: ptrOf(m.DisplayName), Efforts: modelEfforts(choice.Efforts, m.Efforts),
		})
	}
	return choice
}

// modelAliases returns the model aliases that the adapter of the CLI
// consumer lists (Spec 093 "CLIs"). chat.completion has none.
func modelAliases(consumer string) []string {
	if cli, ok := agentcli.Lookup(consumer); ok && cli.Model != nil {
		return slices.Clone(cli.Model.Aliases)
	}
	return nil
}

// consumerEfforts returns the effort levels that consumer accepts on a
// connection of protocol, or on any of its protocols when protocol is "",
// as the load checks a step whose connection it does not read. A chat step
// takes thinking in place of an effort, so it has none.
func consumerEfforts(consumer string, protocol connection.Protocol) []api.EffortLevel {
	if consumer == connection.ChatCompletion.Name {
		return []api.EffortLevel{}
	}
	if cli, ok := agentcli.Lookup(consumer); ok && cli.Model != nil {
		return effortLevels(cli.Model.EffortsOn(protocol))
	}
	return effortLevels(agentcli.EffortLevels())
}

// effortLevels returns levels as effort levels of the API.
func effortLevels(levels []string) []api.EffortLevel {
	efforts := make([]api.EffortLevel, len(levels))
	for i, level := range levels {
		efforts[i] = api.EffortLevel(level)
	}
	return efforts
}

// modelEfforts returns the levels of efforts that a model's catalog entry
// lists in levels, or all of efforts when it lists none (Spec 093 "CLIs").
func modelEfforts(efforts []api.EffortLevel, levels []string) []api.EffortLevel {
	if len(levels) == 0 {
		return efforts
	}
	offered := []api.EffortLevel{}
	for _, level := range efforts {
		if slices.Contains(levels, string(level)) {
			offered = append(offered, level)
		}
	}
	return offered
}
