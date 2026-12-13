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
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// ListModelChoices lists the model connections that a step of a DAG can
// name for a consumer, with the models of each one's stored catalog, and
// the connection and model of the DAG's llm block. It reads the records of
// the connections of the DAG's owner and the catalog of each model
// connection that the step can use, and calls no provider.
func (a *API) ListModelChoices(ctx context.Context, request api.ListModelChoicesRequestObject) (api.ListModelChoicesResponseObject, error) {
	if a.connectionStore == nil || a.connectEngine == nil || a.modelCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	consumer := string(request.Params.Consumer)
	if !connection.IsModelConsumer(consumer) {
		return nil, badConnectionRequest(fmt.Sprintf("consumer %q is neither %s nor a CLI with an adapter", consumer, connection.ConsumerChatCompletion))
	}
	dag, err := a.editableDAG(ctx, request.Params.Dag)
	if err != nil {
		return nil, err
	}
	owner, ok := a.dagConnectionOwner(dag)
	if !ok {
		return nil, badConnectionRequest(fmt.Sprintf("DAG %q: its workspace labels name no single valid workspace", request.Params.Dag))
	}
	conns, err := a.connectionStore.List(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("failed to list connections: %w", err)
	}
	efforts := consumerEfforts(consumer)
	resp := api.ListModelChoices200JSONResponse{Efforts: efforts, Connections: []api.ModelChoice{}}
	if llm := dag.LLM; llm != nil && llm.Connection != "" {
		resp.LlmConnection = &llm.Connection
		if len(llm.Models) == 0 {
			resp.LlmModel = ptrOf(llm.Model)
		}
	}
	for _, conn := range conns {
		if conn.Provider.HoldsModelKey() && conn.Model != nil {
			resp.Connections = append(resp.Connections, a.modelChoice(ctx, conn, consumer, efforts))
		}
	}
	return resp, nil
}

// editableDAG returns the DAG called name, with the project's base config,
// when the caller may edit it.
func (a *API) editableDAG(ctx context.Context, name string) (*ir.DAG, error) {
	dag, err := a.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, a.dagNotFoundInProject(ctx, name, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", name),
		})
	}
	ws := dagWorkspaceName(dag)
	if err := a.requireWorkspaceVisible(ctx, ws); err != nil {
		return nil, err
	}
	if err := a.requireWorkspaceWrite(ctx, ws); err != nil {
		return nil, err
	}
	return dag, nil
}

// modelChoice returns conn, a model connection, as a choice of a step of
// consumer, whose effort levels are efforts. Only a connection that the step
// can use reads its catalog.
func (a *API) modelChoice(ctx context.Context, conn *connection.Connection, consumer string, efforts []api.EffortLevel) api.ModelChoice {
	choice := api.ModelChoice{
		Name:          conn.Name,
		Preset:        conn.Model.Preset,
		AllowedModels: nonNil(conn.Model.AllowedModels),
		Models:        []api.ModelChoiceModel{},
	}
	protocol, err := conn.ProtocolFor(consumer)
	if err != nil {
		choice.DisabledReason = new(err.Error())
		return choice
	}
	choice.Protocol = new(api.ModelProtocolName(protocol))
	catalog, err := a.modelCatalog.Catalog(ctx, conn)
	if errors.Is(err, modelcatalog.ErrNoModelsURL) {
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
			Id: m.ID, DisplayName: ptrOf(m.DisplayName), Efforts: modelEfforts(efforts, m.Efforts),
		})
	}
	return choice
}

// consumerEfforts returns the effort levels that consumer accepts. A chat
// step takes thinking in place of an effort, so it has none.
func consumerEfforts(consumer string) []api.EffortLevel {
	if consumer == connection.ConsumerChatCompletion {
		return []api.EffortLevel{}
	}
	levels := spec.CLIEffortLevels(consumer)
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
