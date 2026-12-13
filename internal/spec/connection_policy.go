// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// MissingModelConnections returns a connection_required error, which wraps
// connection.ErrConnectionRequired, for each place of dag and its local DAGs
// that would use a CLI's own sign-in or the provider keys of
// chat.completion, which ai.require_connections refuses (Spec 093
// "Policy"): a chat.completion step, or a model entry of one, with no model
// connection, and each attempt of a harness.run step that runs on no model
// connection, a custom harness included. Each error names the step and the
// key. An agent.run step needs a connection with or without the policy, and
// fails before its CLI starts without one.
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
	case step.ExecutorConfig.Type == "harness" && step.AgentRun == nil:
		return harnessMissingConnections(dag, step)
	}
	return nil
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
// harness.run step of dag, that runs on no model connection. An attempt
// counts as on one only when dag declares the connection for the attempt's
// CLI: the snapshot of a run holds no harness definitions, so a custom
// harness that takes the name of a CLI with an adapter is found by its
// load, which declares nothing for it.
func harnessMissingConnections(dag *ir.DAG, step ir.Step) []error {
	uses := ir.HarnessModelConnections(step, dag.Harnesses, dag.LLM)
	var errs []error
	for i, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
		if slices.ContainsFunc(uses, func(use ir.HarnessModelConnection) bool {
			return use.Attempt == i && declaresConnection(dag, use.Name, use.Provider)
		}) {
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
		case own || !ir.HasHarnessAdapter(provider, dag.Harnesses):
			reason = fmt.Sprintf("%s has no adapter that runs it on a model connection", provider)
		default:
			reason = fmt.Sprintf("%s would use the CLI's own sign-in; set connection", provider)
		}
		errs = append(errs, connectionRequired(harnessAttemptField(i)+ir.HarnessConnectionKey, reason))
	}
	return errs
}

// declaresConnection reports whether dag declares the connection name for
// consumer.
func declaresConnection(dag *ir.DAG, name, consumer string) bool {
	return slices.ContainsFunc(dag.Connections, func(ref ir.ConnectionRef) bool {
		return ref.Name == name && slices.Contains(ref.Consumers, consumer)
	})
}

// connectionRequired returns the connection_required error of the key field.
func connectionRequired(field, reason string) error {
	return ir.NewValidationError(field, nil,
		fmt.Errorf("%w: ai.require_connections is on, and %s", connection.ErrConnectionRequired, reason))
}
