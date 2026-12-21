// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RFC 040 makes an agent.run or harness.run step a chat step with the key
// chat of its with, and gives its agent the tool ask_user with the key
// ask_user. agent.run compiles the keys into the harness.run step it
// becomes, so one build reads them for both actions, and validateChatSteps
// checks the step against its provider once the harness defaults are
// merged in.

// errChatAskUser refuses chat beside ask_user: with ask_user the agent
// decides when the person speaks.
var errChatAskUser = errors.New("chat and ask_user cannot be set together; with ask_user the agent asks the person only when it needs to")

// takeHarnessChat removes chat and ask_user from cfg, the with of a
// harness.run step, and makes the step a chat step or an ask_user step
// when one of them is true. It returns cfg, or a clone of it without the
// keys.
func takeHarnessChat(s *step, cfg map[string]any, result *ir.Step) (map[string]any, error) {
	field := s.executorConfigFieldName() + "."
	var set [2]bool
	for i, key := range []string{ir.HarnessChatKey, ir.HarnessAskUserKey} {
		raw, ok := cfg[key]
		if !ok {
			continue
		}
		value, ok := raw.(bool)
		if !ok {
			return nil, ir.NewValidationError(field+key, nil, fmt.Errorf("%s must be a boolean", key))
		}
		cfg = maps.Clone(cfg)
		delete(cfg, key)
		set[i] = value
	}
	return cfg, setConversationKeys(s, field, set[0], set[1], result)
}

// setConversationKeys makes the step a chat step when chat is true, or an
// ask_user step when askUser is true. field prefixes the keys in errors.
func setConversationKeys(s *step, field string, chat, askUser bool, result *ir.Step) error {
	if chat && askUser {
		return ir.NewValidationError(field+ir.HarnessAskUserKey, nil, errChatAskUser)
	}
	if !chat && !askUser {
		return nil
	}
	result.Chat, result.AskUser = chat, askUser
	return checkChatStepKeys(s, conversationKind(*result))
}

// conversationKind names a step that talks with a person, for its errors.
func conversationKind(step ir.Step) string {
	if step.AskUser {
		return "an ask_user step"
	}
	return "a chat step"
}

// checkChatStepKeys refuses the step keys that a step of kind, a chat step
// or an ask_user step of any action, cannot have. validateChatSteps refuses
// output_schema, which a custom action can add after the build.
func checkChatStepKeys(s *step, kind string) error {
	if s.RepeatPolicy != nil {
		return ir.NewValidationError("repeat_policy", nil,
			fmt.Errorf("repeat_policy is not valid in %s; a turn waits for the person", kind))
	}
	return nil
}

// validateChatSteps checks each chat step and ask_user step of the DAG, at
// any depth, as built: it has no output_schema, and in agent.run and
// harness.run its provider holds a conversation, and nothing in the step
// can make the CLI select, fork, or move a session in place of the one that
// Dagu keeps (RFC 040 "Providers"). The errors carry no value.
func validateChatSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		add := func(field string, err error) {
			errs = append(errs, ir.NewValidationError(path+"."+field, nil, err))
		}
		if step.HoldsConversation() && step.HasOutputSchema() {
			add(outputSchemaKey, fmt.Errorf("output_schema is not valid in %s; the step ends with the outputs of its last turn", conversationKind(step)))
		}
		if step.ExecutorConfig.Type != "harness" {
			return
		}
		attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
		for i, attempt := range attempts {
			for _, key := range []string{ir.HarnessChatKey, ir.HarnessAskUserKey} {
				if _, ok := attempt[key]; ok {
					add(harnessAttemptField(i)+key, fmt.Errorf("declare %s on the step itself, not in harness defaults or a fallback entry", key))
				}
			}
		}
		if !step.HoldsConversation() {
			return
		}
		kind := conversationKind(step)
		var adapter *agentcli.Conversation
		var err error
		if run := step.AgentRun; run != nil {
			adapter, err = agentcli.Resolve(run.Provider, dag.Harnesses).Conversation(false)
		} else {
			adapter, err = harnessChatAdapter(dag, attempts, kind, add)
		}
		if err != nil {
			add("with.provider", err)
		}
		if _, ok := step.ExecutorConfig.Config["session"]; ok {
			add("with.session", fmt.Errorf("session is not valid in %s; Dagu keeps the conversation of the step", kind))
		}
		if adapter == nil {
			return
		}
		for _, env := range []struct {
			field   string
			entries []string
		}{{"env", step.Env}, {"dag.env", dag.Env}} {
			for _, entry := range env.entries {
				if key, _, _ := strings.Cut(entry, "="); adapter.RefusesEnv(key) {
					add(env.field, fmt.Errorf("the variable %s can make the CLI select, fork, or move a session, which %s decides", key, kind))
				}
			}
		}
		if step.AgentRun != nil {
			// agent.run builds every option of the CLI itself.
			return
		}
		invocation := agentcli.Resolve(harnessProviderName(attempts[0]), dag.Harnesses).Invocation()
		for _, conflict := range adapter.OptionConflicts(step.ExecutorConfig.Config, invocation) {
			add("with."+conflict.Key, conflict.Err)
		}
		if step.Container != nil || dag.Container != nil {
			add("container", fmt.Errorf("%s of harness.run cannot run in a container; its conversation is placed on the host", kind))
		}
	})
	return errs
}

// harnessChatAdapter returns the conversation adapter of the provider of a
// harness.run step of kind with the provider attempts attempts, and reports
// through add what keeps the step from one conversation.
func harnessChatAdapter(dag *ir.DAG, attempts []map[string]any, kind string, add func(string, error)) (*agentcli.Conversation, error) {
	if len(attempts) > 1 {
		add("with.fallback", fmt.Errorf("fallback is not valid in %s; a fallback provider would hold another conversation", kind))
	}
	provider := harnessProviderName(attempts[0])
	if strings.Contains(provider, "${") {
		return nil, fmt.Errorf("the provider of %s must be a literal name, since Dagu checks its conversation when it loads the DAG", kind)
	}
	return agentcli.Resolve(provider, dag.Harnesses).Conversation(true)
}
