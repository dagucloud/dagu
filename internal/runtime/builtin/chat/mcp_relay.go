// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"fmt"
	"io"

	"github.com/dagucloud/dagu/v2/internal/aigatewayold"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
)

// startMCPRelay is the start check and the relay of the named MCP servers of the
// step (Spec 095, "The MCP relay"). Each name is checked first. The relay then
// serves the MCP client of the step for the whole step. The caller closes it when
// the step ends. The step never holds a credential of a MCP server entry.
func startMCPRelay(ctx context.Context, step ir.Step, log io.Writer) (*aigatewayold.Relay, error) {
	names := step.AIMCPServers()
	client := aigatewayold.ClientFrom(ctx)
	ref := agentstep.GatewayStep(ctx, step.Name)
	fail := func(name string, failure *aigatewayold.Failure) error {
		return fmt.Errorf("step %q: MCP server %q: %s", step.Name, name, failure)
	}
	for _, name := range names {
		if client == nil {
			return nil, fail(name, aigatewayold.Fail(aigatewayold.ReasonRelayUnavailable, "this process has no AI gateway"))
		}
		if _, err := client.Check(ctx, ref, aigatewayold.MCPTarget(name), ""); err != nil {
			return nil, fail(name, aigatewayold.FailureOf(err))
		}
	}
	relay, err := aigatewayold.StartRelay(ctx, aigatewayold.RelayOptions{
		Client:     client,
		Step:       ref,
		MCPServers: names,
		Log:        log,
	})
	if err != nil {
		return nil, fail(names[0], aigatewayold.Fail(aigatewayold.ReasonRelayUnavailable, "%s", err.Error()))
	}
	return relay, nil
}
