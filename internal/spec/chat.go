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
// chat of its with, and lets it continue a conversation of its root DAG-run
// with the key conversation. agent.run compiles the keys into the
// harness.run step it becomes, so one build reads them for both actions,
// and validateChatSteps checks the step against its provider once the
// harness defaults are merged in.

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

// takeHarnessConversation removes conversation from cfg, the with of a
// harness.run step, and makes the step continue the conversation that it
// names. It returns cfg, or a clone of it without the key.
func takeHarnessConversation(s *step, cfg map[string]any, result *ir.Step) (map[string]any, error) {
	raw, ok := cfg[ir.HarnessConversationKey]
	if !ok {
		return cfg, nil
	}
	name, _ := raw.(string)
	if err := ir.ValidateConversationName(name); err != nil {
		return nil, ir.NewValidationError(s.executorConfigFieldName()+"."+ir.HarnessConversationKey, nil, err)
	}
	cfg = maps.Clone(cfg)
	delete(cfg, ir.HarnessConversationKey)
	result.Conversation = name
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

// validateChatSteps checks each agent.run and harness.run step of the DAG,
// at any depth, that is a chat step or names a conversation against its
// provider: the provider holds a conversation, and nothing in the step can
// make the CLI select, fork, or move a session in place of the one that
// Dagu keeps (RFC 040 "Providers"). The errors carry no value.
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
			for _, key := range []string{ir.HarnessChatKey, ir.HarnessConversationKey} {
				if _, ok := attempt[key]; ok {
					add(harnessAttemptField(i)+key, fmt.Errorf("declare %s on the step itself, not in harness defaults or a fallback entry", key))
				}
			}
		}
		if !step.HoldsConversation() {
			return
		}
		kind := conversationStepKind(step)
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
			add("with.session", fmt.Errorf("session is not valid in a %s; Dagu keeps the conversation of the step", kind))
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
					add(env.field, fmt.Errorf("the variable %s can make the CLI select, fork, or move a session, which a %s decides", key, kind))
				}
			}
		}
		if step.AgentRun != nil {
			// agent.run builds every option of the CLI itself.
			return
		}
		for _, conflict := range adapter.OptionConflicts(step.ExecutorConfig.Config) {
			add("with."+conflict.Key, conflict.Err)
		}
		if step.Container != nil || dag.Container != nil {
			add("container", fmt.Errorf("a harness.run %s cannot run in a container; its conversation is placed on the host", kind))
		}
	})
	return errs
}

// harnessChatAdapter returns the conversation adapter of the provider of a
// harness.run step of kind, a chat or conversation step, with the provider
// attempts attempts, and reports through add what keeps the step from one
// conversation.
func harnessChatAdapter(dag *ir.DAG, attempts []map[string]any, kind string, add func(string, error)) (*agentcli.Conversation, error) {
	if len(attempts) > 1 {
		add("with.fallback", fmt.Errorf("fallback is not valid in a %s; a fallback provider would hold another conversation", kind))
	}
	provider := harnessProviderName(attempts[0])
	if strings.Contains(provider, "${") {
		return nil, fmt.Errorf("the provider of a %s must be a literal name, since Dagu checks its conversation when it loads the DAG", kind)
	}
	return agentcli.Resolve(provider, dag.Harnesses).Conversation(true)
}

// conversationStepIn returns step, or the first step of its foreach bodies
// at any depth, that holds a conversation, and whether there is one. Every
// check of where a chat or conversation step may stand reads it.
func conversationStepIn(step ir.Step) (ir.Step, bool) {
	if step.HoldsConversation() {
		return step, true
	}
	if step.Foreach != nil {
		for _, body := range step.Foreach.Steps {
			if found, ok := conversationStepIn(body); ok {
				return found, true
			}
		}
	}
	return ir.Step{}, false
}

// conversationStepKind names the kind of step, a step that holds a
// conversation, in errors: a chat step, or a conversation step.
func conversationStepKind(step ir.Step) string {
	if step.Chat {
		return "chat step"
	}
	return "conversation step"
}

// validateConversationSteps refuses two steps of the DAG that name one
// conversation with different providers, or that could run at once, since
// a conversation runs one turn at a time: each step of a conversation must
// depend, at any depth, on the one before it. agent.run and harness.run
// steps of one provider may share a conversation. The steps of a
// conversation in the DAG are a chain when no two have the same depth, the
// number of its steps on the longest path of dependencies that ends at the
// step; one walk of the steps and their edges per conversation computes
// the depths.
func validateConversationSteps(dag *ir.DAG, errs *ir.ErrorList) {
	var names []string
	first := map[string]ir.Step{}
	for _, step := range dag.Steps {
		if step.Conversation == "" {
			continue
		}
		earlier, seen := first[step.Conversation]
		if !seen {
			first[step.Conversation] = step
			names = append(names, step.Conversation)
			continue
		}
		if a, b := conversationProvider(earlier), conversationProvider(step); a != b && !strings.Contains(a+b, "${") {
			*errs = append(*errs, ir.NewValidationError("steps."+step.Name+".with.provider", nil, fmt.Errorf(
				"steps %q and %q name the conversation %q with the providers %q and %q; the steps of a conversation use one provider",
				earlier.Name, step.Name, step.Conversation, a, b)))
		}
	}
	if len(names) == 0 {
		return
	}
	index := make(map[string]int, len(dag.Steps))
	for i, step := range dag.Steps {
		index[step.Name] = i
	}
	for _, name := range names {
		depths := conversationDepths(dag, index, name)
		atDepth := map[int]string{}
		for i, step := range dag.Steps {
			if step.Conversation != name {
				continue
			}
			if other, ok := atDepth[depths[i]]; ok {
				*errs = append(*errs, ir.NewValidationError("steps."+step.Name+".depends", nil, fmt.Errorf(
					"steps %q and %q name the conversation %q and could run at once; order them with depends", other, step.Name, name)))
				continue
			}
			atDepth[depths[i]] = step.Name
		}
	}
}

// conversationDepths returns, for each step of the DAG, the number of steps
// of the conversation name on the longest path of dependencies that ends at
// the step, the step included. index maps the name of each step to its
// index. A cycle, which ValidateSteps reports, counts no step.
func conversationDepths(dag *ir.DAG, index map[string]int, name string) []int {
	const unknown, visiting = -1, -2
	depths := make([]int, len(dag.Steps))
	for i := range depths {
		depths[i] = unknown
	}
	var depth func(i int) int
	depth = func(i int) int {
		switch depths[i] {
		case visiting:
			return 0
		case unknown:
		default:
			return depths[i]
		}
		depths[i] = visiting
		deepest := 0
		for _, dep := range dag.Steps[i].AllDepends() {
			if j, ok := index[dep]; ok {
				deepest = max(deepest, depth(j))
			}
		}
		if dag.Steps[i].Conversation == name {
			deepest++
		}
		depths[i] = deepest
		return deepest
	}
	for i := range dag.Steps {
		depth(i)
	}
	return depths
}

// conversationProvider returns the name of the provider of step, an
// agent.run or harness.run step.
func conversationProvider(step ir.Step) string {
	if run := step.AgentRun; run != nil {
		return run.Provider
	}
	return harnessProviderName(step.ExecutorConfig.Config)
}
