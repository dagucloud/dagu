// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// RFC 040 makes an agent.run or harness.run step a chat step with the key
// chat of its with, gives its agent the tool ask_user with the key
// ask_user, and lets it continue a conversation of its root DAG-run with
// the key conversation. agent.run compiles the keys into the harness.run
// step it becomes, so one build reads them for both actions, and
// validateChatSteps checks the step against its provider once the harness
// defaults are merged in.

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

// conversationKind names a step whose conversation Dagu keeps, for its
// errors.
func conversationKind(step ir.Step) string {
	switch {
	case step.AskUser:
		return "an ask_user step"
	case step.Chat:
		return "a chat step"
	}
	return "a conversation step"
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

// validateChatSteps checks each step of the DAG whose conversation Dagu
// keeps, at any depth, as built: a step that talks with a person has no
// output_schema, and in agent.run and harness.run its provider holds a
// conversation, and nothing in the step can make the CLI select, fork, or
// move a session in place of the one that Dagu keeps (RFC 040
// "Providers"). The errors carry no value.
func validateChatSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		add := func(field string, err error) {
			errs = append(errs, ir.NewValidationError(path+"."+field, nil, err))
		}
		if step.TalksWithPerson() && step.HasOutputSchema() {
			add(outputSchemaKey, fmt.Errorf("output_schema is not valid in %s; the step ends with the outputs of its last turn", conversationKind(step)))
		}
		if step.ExecutorConfig.Type != "harness" {
			return
		}
		attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
		for i, attempt := range attempts {
			for _, key := range []string{ir.HarnessChatKey, ir.HarnessAskUserKey, ir.HarnessConversationKey} {
				if _, ok := attempt[key]; ok {
					add(harnessAttemptField(i)+key, fmt.Errorf("declare %s on the step itself, not in harness defaults or a fallback entry", key))
				}
			}
		}
		if !step.HoldsConversation() {
			return
		}
		kind := conversationKind(step)
		if len(attempts) > 1 {
			add("with.fallback", fmt.Errorf("fallback is not valid in %s; a fallback provider would hold another conversation", kind))
		}
		if acp := conversationACPProvider(dag, step, attempts[0]); acp != "" {
			if step.AskUser {
				add("with.ask_user", fmt.Errorf("ask_user is not valid in %s of the ACP agent %q; an ACP agent cannot hold a tool of Dagu", kind, acp))
			}
			if step.HasOutputSchema() {
				add(outputSchemaKey, fmt.Errorf("output_schema is not valid in %s of the ACP agent %q; its correction would start another session", kind, acp))
			}
			if _, ok := step.ExecutorConfig.Config["session"]; ok {
				add("with.session", fmt.Errorf("session is not valid in %s; Dagu keeps the session of the conversation", kind))
			}
			if step.Container != nil || dag.Container != nil {
				add("container", fmt.Errorf("%s of an ACP agent cannot run in a container", kind))
			}
			return
		}
		var adapter *agentcli.Conversation
		var err error
		if run := step.AgentRun; run != nil {
			adapter, err = agentcli.Resolve(run.Provider, dag.Harnesses).Conversation(false)
		} else {
			adapter, err = harnessChatAdapter(dag, attempts[0], kind)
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

// conversationACPProvider returns the name of the provider of step, whose
// first attempt is primary, when it is an ACP entry of harnesses, and ""
// otherwise. An ACP agent keeps its own session, so it has no conversation
// adapter; the harness executor keeps a reference to the session.
func conversationACPProvider(dag *ir.DAG, step ir.Step, primary map[string]any) string {
	name := harnessProviderName(primary)
	if run := step.AgentRun; run != nil {
		name = run.Provider
	}
	if def := dag.Harnesses[name]; def != nil && def.Protocol == ir.HarnessProtocolACP {
		return name
	}
	return ""
}

// harnessChatAdapter returns the conversation adapter of the provider of a
// harness.run step of kind whose first attempt is primary.
func harnessChatAdapter(dag *ir.DAG, primary map[string]any, kind string) (*agentcli.Conversation, error) {
	provider := harnessProviderName(primary)
	if strings.Contains(provider, "${") {
		return nil, fmt.Errorf("the provider of %s must be a literal name, since Dagu checks its conversation when it loads the DAG", kind)
	}
	return agentcli.Resolve(provider, dag.Harnesses).Conversation(true)
}

// conversationStepIn returns step, or the first step of its foreach bodies
// at any depth, whose conversation Dagu keeps, and whether there is one.
// Every check of where such a step may stand reads it.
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

// conversationSteps names the kind of step, a step whose conversation Dagu
// keeps, in the plural, for the errors of where it may stand.
func conversationSteps(step ir.Step) string {
	if step.TalksWithPerson() {
		return "chat and ask_user steps"
	}
	return "conversation steps"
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
