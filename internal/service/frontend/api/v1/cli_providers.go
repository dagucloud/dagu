// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// ListCliProviders lists the built-in CLIs with what a step of each one
// takes, from their definitions alone.
func (a *API) ListCliProviders(_ context.Context, _ api.ListCliProvidersRequestObject) (api.ListCliProvidersResponseObject, error) {
	clis := agentcli.All()
	providers := make([]api.CliProvider, 0, len(clis))
	for _, cli := range clis {
		providers = append(providers, cliProvider(cli))
	}
	return api.ListCliProviders200JSONResponse{Providers: providers}, nil
}

// cliProvider returns cli as GET /cli-providers lists it.
func cliProvider(cli *agentcli.CLI) api.CliProvider {
	takes, _ := spec.AgentRunKeys(agentcli.Resolve(cli.Name, nil))
	provider := api.CliProvider{
		Name:         cli.Name,
		Binary:       cli.Harness.Binary,
		AgentRun:     api.CliAgentRunText,
		Protocols:    []api.CliProtocol{},
		AgentRunKeys: nonNil(takes),
		BuiltinTools: []api.CliBuiltinTool{},
	}
	if cli.Model != nil {
		for _, protocol := range cli.Model.Protocols {
			provider.Protocols = append(provider.Protocols, api.CliProtocol{
				Protocol: api.ModelProtocolName(protocol),
				Efforts:  effortLevels(cli.Model.EffortsOn(protocol)),
			})
		}
	}
	if driver := cli.Agent; driver != nil {
		provider.AgentRun = api.CliAgentRunDriven
		provider.AgentRunSignIn = driver.SignIn != nil
		for _, name := range spec.BuiltinToolNames() {
			if !driver.Tools.Gives(name) {
				continue
			}
			together := []api.BuiltinToolName{}
			for _, other := range driver.Tools.Together(name) {
				together = append(together, api.BuiltinToolName(other))
			}
			provider.BuiltinTools = append(provider.BuiltinTools, api.CliBuiltinTool{Name: api.BuiltinToolName(name), Together: together})
		}
	}
	return provider
}
