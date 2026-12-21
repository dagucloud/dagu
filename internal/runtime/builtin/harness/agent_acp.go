// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
)

// reasonTurnFailed is the reason of an attempt whose ACP agent failed its
// turn.
const reasonTurnFailed = "turn_failed"

// runACPAgent makes one attempt of an ACP entry of harnesses with prompt
// (Spec 091, "Text and ACP agents"). The agent runs on its own sign-in, with
// no tool of Dagu, and Dagu denies each permission that it asks for, except
// one for a tool of the MCP gateway of mcp_servers. Its text is the result.
func (a *agentHarness) runACPAgent(ctx context.Context, prompt string) error {
	cfg := a.configs[0]
	stepLog := a.stderrWriter()
	modelusage.FromContext(ctx).MarkNotReported(cfg.name)
	stdout, err := a.runACP(ctx, cfg, prompt)
	if err != nil {
		reason := reasonTurnFailed
		if ctx.Err() != nil || a.isStopRequested() {
			reason = reasonInterrupted
		}
		if errors.Is(err, errACPGateway) {
			reason = reasonGatewayUnavailable
		}
		return a.endAttempt(stepLog, executor.NewAgentError(ir.AgentKindError, 1, reason, err))
	}
	defer func() { _ = cleanupStdoutSpool(stdout) }()
	transcript, err := agentcli.TextAgent{}.Parse(stdout, 0)
	if err != nil {
		return a.endAttempt(stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, err))
	}
	if failure := a.succeed(ctx, transcript, masking.NewValueMasker(runSecrets(ctx)), nil); failure != nil {
		return a.endAttempt(stepLog, failure)
	}
	return nil
}
