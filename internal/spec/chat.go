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
// chat of its with. agent.run compiles the key into the harness.run step it
// becomes, so one build reads it for both actions, and validateChatSteps
// checks the step against its provider once the harness defaults are
// merged in.

// takeHarnessChat removes chat from cfg, the with of a harness.run step,
// and makes the step a chat step when the key is true. It returns cfg, or
// a clone of it without the key.
func takeHarnessChat(s *step, cfg map[string]any, result *ir.Step) (map[string]any, error) {
	raw, ok := cfg[ir.HarnessChatKey]
	if !ok {
		return cfg, nil
	}
	chat, ok := raw.(bool)
	if !ok {
		return nil, ir.NewValidationError(s.executorConfigFieldName()+"."+ir.HarnessChatKey, nil,
			errors.New("chat must be a boolean"))
	}
	cfg = maps.Clone(cfg)
	delete(cfg, ir.HarnessChatKey)
	if !chat {
		return cfg, nil
	}
	if err := checkChatStepKeys(s); err != nil {
		return nil, err
	}
	result.Chat = true
	return cfg, nil
}

// checkChatStepKeys refuses the step keys that a chat step of any action
// cannot have.
func checkChatStepKeys(s *step) error {
	if s.OutputSchema != nil {
		return ir.NewValidationError(outputSchemaKey, nil,
			errors.New("output_schema is not valid in a chat step; the step ends with the outputs of its last turn"))
	}
	if s.RepeatPolicy != nil {
		return ir.NewValidationError("repeat_policy", nil,
			errors.New("repeat_policy is not valid in a chat step; each turn waits for a message"))
	}
	return nil
}

// validateChatSteps checks each agent.run and harness.run chat step of the
// DAG, at any depth, against its provider: the provider holds a
// conversation, and nothing in the step can make the CLI select, fork, or
// move a session in place of the one that Dagu keeps (RFC 040
// "Providers"). The errors carry no value.
func validateChatSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		if step.ExecutorConfig.Type != "harness" {
			return
		}
		add := func(field string, err error) {
			errs = append(errs, ir.NewValidationError(path+"."+field, nil, err))
		}
		attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
		for i, attempt := range attempts {
			if _, ok := attempt[ir.HarnessChatKey]; ok {
				add(harnessAttemptField(i)+ir.HarnessChatKey, errors.New("declare chat on the step itself, not in harness defaults or a fallback entry"))
			}
		}
		if !step.Chat {
			return
		}
		var adapter *agentcli.Conversation
		var err error
		if run := step.AgentRun; run != nil {
			adapter, err = agentcli.Resolve(run.Provider, dag.Harnesses).Conversation(false)
		} else {
			adapter, err = harnessChatAdapter(dag, attempts, add)
		}
		if err != nil {
			add("with.provider", err)
		}
		if _, ok := step.ExecutorConfig.Config["session"]; ok {
			add("with.session", errors.New("session is not valid in a chat step; Dagu keeps the conversation of the step"))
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
					add(env.field, fmt.Errorf("the variable %s can make the CLI select, fork, or move a session, which a chat step decides", key))
				}
			}
		}
		if step.AgentRun != nil {
			// agent.run builds every option of the CLI itself.
			return
		}
		config := step.ExecutorConfig.Config
		for _, key := range adapter.Refused.Keys(config) {
			add("with."+key, agentcli.ConversationOptionConflict(key))
		}
		for _, key := range ir.HarnessMCPSwitchValues(config) {
			add("with."+key, fmt.Errorf("option_conflict: a value of option %q starts with \"-\", which the CLI can read as an option that selects, forks, or turns off a session, which a chat step decides", key))
		}
		// A malformed args fails the load elsewhere.
		args, _ := ir.HarnessArgs(config)
		for _, option := range adapter.Refused.Args(args) {
			add("with."+ir.HarnessArgsKey, agentcli.ConversationArgConflict(option))
		}
		if step.Container != nil || dag.Container != nil {
			add("container", errors.New("a harness.run chat step cannot run in a container; its conversation is placed on the host"))
		}
	})
	return errs
}

// harnessChatAdapter returns the conversation adapter of the provider of a
// harness.run chat step with the provider attempts attempts, and reports
// through add what keeps the step from one conversation.
func harnessChatAdapter(dag *ir.DAG, attempts []map[string]any, add func(string, error)) (*agentcli.Conversation, error) {
	if len(attempts) > 1 {
		add("with.fallback", errors.New("fallback is not valid in a chat step; a fallback provider would hold another conversation"))
	}
	provider := harnessProviderName(attempts[0])
	if strings.Contains(provider, "${") {
		return nil, errors.New("the provider of a chat step must be a literal name, since Dagu checks its conversation when it loads the DAG")
	}
	return agentcli.Resolve(provider, dag.Harnesses).Conversation(true)
}
