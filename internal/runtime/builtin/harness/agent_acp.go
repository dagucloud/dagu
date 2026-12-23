// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"maps"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
)

// reasonTurnFailed is the reason of an attempt whose ACP agent failed its
// turn.
const reasonTurnFailed = "turn_failed"

// runACPAgent makes one attempt of cfg, an ACP entry of harnesses, with text
// (Spec 091, "Text and ACP agents"). The agent runs on its own sign-in, with
// no tool of Dagu, and Dagu denies each permission that it asks for, except
// one for a tool of the MCP gateway of mcp_servers. Its text is the result,
// typed by a reply format when the step has output_schema.
func (a *agentHarness) runACPAgent(ctx context.Context, cfg providerConfig, text attemptText) error {
	stepLog := a.stderrWriter()
	modelusage.FromContext(ctx).MarkNotReported(cfg.name)
	transcript, err := a.acpText(ctx, withACPArgs(cfg, text.args), agentcli.FoldScript(text.prompt, text.stdin))
	if err != nil {
		failure, ok := executor.AsAgentError(err)
		if !ok {
			reason, cause := reasonTurnFailed, err
			if ctx.Err() != nil || a.isStopRequested() {
				reason = reasonInterrupted
			}
			if errors.Is(err, errACPGateway) {
				// An agent that never reached its gateway did not do the
				// task as configured, so the next entry runs (Spec 091,
				// "Fallback"). The cause keeps the text of err without the
				// noFallbackError that harness.run gives it.
				reason, cause = reasonGatewayUnavailable, errors.New(err.Error())
			}
			failure = executor.NewAgentError(ir.AgentKindError, 1, reason, cause)
		}
		ended := a.endAttempt(stepLog, failure)
		if _, final := errors.AsType[noFallbackError](err); final && failure.Reason != reasonGatewayUnavailable {
			return noFallbackError{ended}
		}
		return ended
	}
	masker := masking.NewValueMasker(runSecrets(ctx))
	if typed := a.typedReply(cfg, text.args); typed != nil {
		// The correction starts a new session, which reaches no MCP server.
		correction := withACPArgs(cfg, text.args)
		delete(correction.flags, acpSessionKey)
		correct := func(ctx context.Context, prompt string) (string, error) {
			a.correction = prompt
			defer func() { a.correction = "" }()
			corrected, err := a.acpText(ctx, correction, prompt)
			return masker.MaskString(corrected.Text), err
		}
		if transcript, err = a.typedResult(ctx, cfg.name, typed, transcript, masker, correct); err != nil {
			return noFallbackError{a.endAttempt(stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonInterrupted, err))}
		}
	}
	if failure := a.succeed(ctx, transcript, masker, nil); failure != nil {
		return noFallbackError{a.endAttempt(stepLog, failure)}
	}
	return nil
}

// acpText runs one turn of the ACP agent of cfg with prompt and returns the
// text that the agent wrote.
func (a *agentHarness) acpText(ctx context.Context, cfg providerConfig, prompt string) (agentcli.Transcript, error) {
	stdout, err := a.runACP(ctx, cfg, prompt)
	if err != nil {
		return agentcli.Transcript{}, err
	}
	defer func() { _ = cleanupStdoutSpool(stdout) }()
	transcript, err := agentcli.TextAgent{}.Parse(stdout, 0)
	if err != nil {
		// The agent ended its turn.
		return transcript, noFallbackError{executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, err)}
	}
	return transcript, nil
}

// withACPArgs returns cfg with args, the args of the attempt, which the
// adapter of a local ACP agent gets after its prefix arguments: the attempt
// passes it no other option.
func withACPArgs(cfg providerConfig, args []string) providerConfig {
	cfg.flags = maps.Clone(cfg.flags)
	if cfg.flags == nil {
		cfg.flags = map[string]any{}
	}
	if len(args) > 0 {
		cfg.flags[ir.HarnessArgsKey] = args
	}
	return cfg
}
