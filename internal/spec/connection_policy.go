// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// MissingModelConnections returns a connection_required error, which wraps
// connection.ErrConnectionRequired, for each place of dag and its local DAGs
// that would use a CLI's own sign-in or the provider keys of
// chat.completion, which ai.require_connections refuses (Spec 093
// "Policy"): a chat.completion step, or a model entry of one, with no model
// connection, and each attempt of a harness.run step that runs on no model
// connection, a custom harness included. An attempt that names no
// connection takes llm.connection, and gets the errors of its model,
// effort, options, and container. An agent.run step whose provider has no
// model adapter runs on the CLI's own sign-in; one whose provider has an
// adapter needs a connection with or without the policy. Each error names
// the step and the key.
func MissingModelConnections(dag *ir.DAG) []error {
	var errs []error
	var visit func(d *ir.DAG, prefix string)
	visit = func(d *ir.DAG, prefix string) {
		walkSteps(d, func(step ir.Step, _ string) {
			for _, err := range stepMissingConnections(d, step) {
				errs = append(errs, fmt.Errorf("%sstep %q: %w", prefix, step.Name, err))
			}
		})
		for _, name := range slices.Sorted(maps.Keys(d.LocalDAGs)) {
			if child := d.LocalDAGs[name]; child != nil {
				visit(child, fmt.Sprintf("dag %q: ", name))
			}
		}
	}
	visit(dag, "")
	return errs
}

// stepMissingConnections returns the connection_required errors of step, a
// step of dag.
func stepMissingConnections(dag *ir.DAG, step ir.Step) []error {
	switch {
	case step.ExecutorConfig.Type == ir.ExecutorTypeChat:
		return chatMissingConnections(step)
	case step.AgentRun != nil:
		return agentRunMissingConnections(dag, *step.AgentRun)
	case step.ExecutorConfig.Type == "harness":
		return harnessMissingConnections(dag, step)
	}
	return nil
}

// agentRunMissingConnections returns an error for run, an agent.run step of
// dag, whose provider has no model adapter, so its CLI runs on its own
// sign-in, and one for each such entry of its fallback. The load gives an
// attempt of a provider with an adapter its connection.
func agentRunMissingConnections(dag *ir.DAG, run ir.AgentRun) []error {
	var errs []error
	for i, provider := range run.Providers() {
		if agentcli.Resolve(provider, dag.Harnesses).Model() != nil {
			continue
		}
		field := "with.connection"
		if i > 0 {
			field = fmt.Sprintf("with.fallback[%d].connection", i-1)
		}
		errs = append(errs, connectionRequired(field, fmt.Sprintf("%s has no adapter that runs it on a model connection", provider)))
	}
	return errs
}

// chatMissingConnections returns an error for a chat.completion step on the
// provider keys, or one for each of its model entries on them.
func chatMissingConnections(step ir.Step) []error {
	if step.LLM == nil || len(step.LLM.Models) == 0 {
		if step.LLM != nil && step.LLM.Connection != "" {
			return nil
		}
		return []error{connectionRequired("llm.connection", "the step would use the provider keys; set connection")}
	}
	var errs []error
	for i, entry := range step.LLM.Models {
		if entry.Connection == "" {
			errs = append(errs, connectionRequired(fmt.Sprintf("llm.model[%d].connection", i),
				"the model entry would use the provider keys; set its connection"))
		}
	}
	return errs
}

// harnessMissingConnections returns an error for each attempt of step, a
// harness.run step of dag, that runs on no model connection, and the errors
// of the model, effort, options, and container of each attempt that takes
// llm.connection, as the load gives them for an own connection. An attempt
// counts as on one only when dag declares the connection for the attempt's
// CLI: the snapshot of a run holds no harness definitions, so a custom
// harness that takes the name of a CLI with an adapter is found by its
// load, which declares nothing for it.
func harnessMissingConnections(dag *ir.DAG, step ir.Step) []error {
	uses := agentcli.ModelConnections(step, dag.Harnesses, dag.LLM, true)
	var errs []error
	for i, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
		j := slices.IndexFunc(uses, func(use agentcli.ModelConnection) bool {
			return use.Attempt == i && declaresUse(dag, use)
		})
		if j >= 0 {
			if uses[j].Inherited {
				errs = append(errs, inheritedAttemptErrors(dag, step, uses[j], attempt)...)
			}
			continue
		}
		provider := harnessProviderName(attempt)
		// An attempt with its own connection that runs on none is a custom
		// harness, which passes the connection to its CLI as a flag.
		_, own := attempt[ir.HarnessConnectionKey]
		var reason string
		switch {
		case strings.Contains(provider, "${"):
			reason = "a provider that is a reference cannot use a model connection"
		case own || agentcli.Resolve(provider, dag.Harnesses).Model() == nil:
			reason = fmt.Sprintf("%s has no adapter that runs it on a model connection", provider)
		default:
			reason = fmt.Sprintf("%s would use the CLI's own sign-in; set connection", provider)
		}
		errs = append(errs, connectionRequired(harnessAttemptField(i)+ir.HarnessConnectionKey, reason))
	}
	return errs
}

// inheritedAttemptErrors returns the errors of attempt, an attempt of step
// that takes use, llm.connection of dag: a missing model, an effort that its
// CLI does not accept, an option that conflicts with the connection, and a
// container (Spec 093 "Keys", "Errors").
func inheritedAttemptErrors(dag *ir.DAG, step ir.Step, use agentcli.ModelConnection, attempt map[string]any) []error {
	prefix := harnessAttemptField(use.Attempt)
	var errs []error
	if err := use.AttemptError(attempt); err != nil {
		field := prefix + "effort"
		if use.Model == "" {
			field = prefix + "model"
		}
		errs = append(errs, ir.NewValidationError(field, nil, err))
	}
	for _, key := range use.ConflictingOptions(attempt) {
		errs = append(errs, ir.NewValidationError(prefix+key, nil, use.OptionConflict(key)))
	}
	// A malformed args fails the load elsewhere.
	args, _ := ir.HarnessArgs(attempt)
	for _, option := range use.ConflictingArgs(args) {
		errs = append(errs, ir.NewValidationError(prefix+ir.HarnessArgsKey, nil, use.ArgConflict(option)))
	}
	if step.Container != nil || dag.Container != nil {
		errs = append(errs, ir.NewValidationError("container", nil, use.ContainerConflict()))
	}
	return errs
}

// declaresUse reports whether dag declares the connection of use for its
// CLI, among its connections or, for an attempt that takes llm.connection,
// among its inherited connections.
func declaresUse(dag *ir.DAG, use agentcli.ModelConnection) bool {
	refs := dag.Connections
	if use.Inherited {
		refs = dag.InheritedConnections
	}
	return slices.ContainsFunc(refs, func(ref ir.ConnectionRef) bool {
		return ref.Name == use.Name && slices.Contains(ref.Consumers, use.Provider)
	})
}

// InheritedConnectionErrors returns a connection_required error for each
// attempt of dag, not of its local DAGs, that takes llm.connection under
// ai.require_connections while usable fails for the connection and the
// attempt's CLI, since the attempt would use the CLI's own sign-in (Spec 093
// "Keys"). usable reports why the CLI cannot use the connection: it is
// missing, not a model connection, or serves none of the CLI's protocols.
// Each error names the step, the key, and the cause.
func InheritedConnectionErrors(dag *ir.DAG, usable func(name, cli string) error) []error {
	var errs []error
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.AgentRun != nil {
			return
		}
		for _, use := range agentcli.ModelConnections(step, dag.Harnesses, dag.LLM, true) {
			if !use.Inherited || !declaresUse(dag, use) {
				continue
			}
			if err := usable(use.Name, use.Provider); err != nil {
				errs = append(errs, fmt.Errorf("step %q: %w", step.Name, InheritedConnectionRequired(use, err)))
			}
		}
	})
	return errs
}

// ProtocolEffortErrors returns an effort_unsupported error for each attempt
// of dag, not of its local DAGs, on a model connection whose CLI does not
// accept its effort level on the protocol of the connection (Spec 093
// "CLIs"). inherit adds the attempts that take llm.connection, as under
// ai.require_connections. protocol returns the protocol of the CLI of use
// on its connection, or an error that another check reports. Each error
// names the step and the key.
func ProtocolEffortErrors(dag *ir.DAG, inherit bool, protocol func(use agentcli.ModelConnection) (connection.Protocol, error)) []error {
	var errs []error
	walkSteps(dag, func(step ir.Step, _ string) {
		attempts := ir.HarnessAttempts(step.ExecutorConfig.Config)
		for _, use := range agentcli.ModelConnections(step, dag.Harnesses, dag.LLM, inherit) {
			effort, _ := attempts[use.Attempt]["effort"].(string)
			cli, ok := agentcli.Lookup(use.Provider)
			if effort == "" || !ok || cli.Model.ProtocolEfforts == nil || !declaresUse(dag, use) {
				continue
			}
			p, err := protocol(use)
			if err != nil {
				continue
			}
			// The load checked the effort on every protocol of the CLI.
			if _, narrowed := cli.Model.ProtocolEfforts[p]; !narrowed {
				continue
			}
			if err := cli.EffortError(effort, p); err != nil {
				errs = append(errs, fmt.Errorf("step %q: %w", step.Name, ir.NewValidationError(harnessAttemptField(use.Attempt)+"effort", nil, err)))
			}
		}
	})
	return errs
}

// InheritedConnectionRequired returns the connection_required error of use,
// an attempt that takes llm.connection, whose CLI cannot use it for cause.
func InheritedConnectionRequired(use agentcli.ModelConnection, cause error) error {
	return connectionRequired(harnessAttemptField(use.Attempt)+ir.HarnessConnectionKey,
		fmt.Sprintf("%s cannot take llm.connection %q (%v), so it would use the CLI's own sign-in; set connection", use.Provider, use.Name, cause))
}

// connectionRequired returns the connection_required error of the key field.
func connectionRequired(field, reason string) error {
	return ir.NewValidationError(field, nil,
		fmt.Errorf("%w: ai.require_connections is on, and %s", connection.ErrConnectionRequired, reason))
}
