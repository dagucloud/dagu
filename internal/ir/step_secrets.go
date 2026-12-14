// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "slices"

// Spec 103, "Step secrets". The rules in this file are the single source for
// the runtime, which filters the variables of a step.

// HasAgentRunStep reports whether a step, a handler or a step in the body of a
// foreach step of the DAG is an agent.run step.
func (d *DAG) HasAgentRunStep() bool {
	if d == nil {
		return false
	}
	found := false
	d.walkSteps(func(step *Step) {
		if step.AgentRun != nil {
			found = true
		}
	})
	return found
}

// HasSecretStepScope reports whether the DAG has step scope: a step of the DAG
// has the key secrets. In a DAG with step scope, a step gets only the secrets
// that its list names.
func (d *DAG) HasSecretStepScope() bool {
	if d == nil {
		return false
	}
	if d.SecretStepScope {
		return true
	}
	found := false
	d.walkSteps(func(step *Step) {
		if len(step.Secrets) > 0 {
			found = true
		}
	})
	return found
}

// SharedValuesReadNoSecret reports whether the DAG-level values that reach
// every step, such as the DAG env, the params and working_dir, read no
// secret: the DAG has step scope, or an agent.run step, which gets no secret.
func (d *DAG) SharedValuesReadNoSecret() bool {
	return d.HasSecretStepScope() || d.HasAgentRunStep()
}

// HasSandboxedStep reports whether a step, a handler or a step in the body
// of a foreach step of the DAG is an agent.run step with sandbox: true.
func (d *DAG) HasSandboxedStep() bool {
	if d == nil {
		return false
	}
	found := false
	d.walkSteps(func(step *Step) {
		if step.AgentRun != nil && step.AgentRun.Sandbox {
			found = true
		}
	})
	return found
}

// NeedsSandbox reports whether a run of the DAG needs a worker with a
// sandbox: the DAG or one of its local DAGs, which a child run may start in
// the same process, has an agent.run step with sandbox: true.
func (d *DAG) NeedsSandbox() bool {
	if d == nil {
		return false
	}
	if d.HasSandboxedStep() {
		return true
	}
	for _, child := range d.LocalDAGs {
		if child.HasSandboxedStep() {
			return true
		}
	}
	return false
}

// StepSecretScope tells which secrets of the run a step gets.
type StepSecretScope struct {
	// Scoped is false when the step gets each secret of the run, as in Spec 069.
	Scoped bool
	// Names lists the secrets that the step gets when Scoped is true. It is
	// empty for an agent.run step and for a step with no list.
	Names []string
}

// Allows reports whether the step gets the secret name.
func (s StepSecretScope) Allows(name string) bool {
	return !s.Scoped || slices.Contains(s.Names, name)
}

// SecretScopeOf returns the secrets that the step gets. An agent.run step gets
// no secret. In a DAG with step scope, a foreach step gets no secret, since it
// hands its env, items and key to body steps that get none, and any other step
// gets the secrets of its list. A step of another DAG gets each secret.
func (d *DAG) SecretScopeOf(step Step) StepSecretScope {
	if step.AgentRun != nil {
		return StepSecretScope{Scoped: true}
	}
	if d.HasSecretStepScope() {
		if step.Foreach != nil {
			return StepSecretScope{Scoped: true}
		}
		return StepSecretScope{Scoped: true, Names: slices.Clone(step.Secrets)}
	}
	return StepSecretScope{}
}

// StepFetchesSecret reports whether, on a worker, the value of the secret with
// the name comes when a step that lists it starts (Spec 103, "Resolution"):
// the DAG has step scope, the secret is a registry secret, and no DAG-level
// field that only Dagu reads refers to it. Every other secret resolves when
// the run starts.
func (d *DAG) StepFetchesSecret(name string) bool {
	if !d.HasSecretStepScope() || slices.Contains(d.RunStartSecrets, name) {
		return false
	}
	for _, secret := range d.Secrets {
		if secret.Name == name {
			return secret.Ref != ""
		}
	}
	return false
}

// SecretStep returns the step or the handler of the DAG that has the name. A
// step in the body of a foreach step is not returned: it cannot list a secret.
func (d *DAG) SecretStep(name string) (Step, bool) {
	if d == nil || name == "" {
		return Step{}, false
	}
	for _, step := range d.Steps {
		if step.Name == name {
			return step, true
		}
	}
	for _, handler := range d.handlerSteps() {
		if handler != nil && handler.Name == name {
			return *handler, true
		}
	}
	return Step{}, false
}

func (d *DAG) handlerSteps() []*Step {
	return []*Step{
		d.HandlerOn.Init,
		d.HandlerOn.Failure,
		d.HandlerOn.Success,
		d.HandlerOn.Abort,
		d.HandlerOn.Exit,
		d.HandlerOn.Wait,
	}
}

// walkSteps calls visit for each step, each handler and each step in the
// body of a foreach step.
func (d *DAG) walkSteps(visit func(*Step)) {
	var walk func(*Step)
	walk = func(step *Step) {
		if step == nil {
			return
		}
		visit(step)
		if step.Foreach != nil {
			for i := range step.Foreach.Steps {
				walk(&step.Foreach.Steps[i])
			}
		}
	}
	for i := range d.Steps {
		walk(&d.Steps[i])
	}
	for _, handler := range d.handlerSteps() {
		walk(handler)
	}
}
