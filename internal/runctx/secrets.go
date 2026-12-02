// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// withheldSecretPrefix starts the label of each secret value that a step does
// not get, in the masked set of its scope. A variable name holds no ":", so a
// label never collides with a variable.
const withheldSecretPrefix = "withheld-secret:" //nolint:gosec // A mask label prefix, not a credential.

// StepContext returns the context of the run for one step. Its scope keeps
// only the secrets that the step gets (Spec 103): an untrusted step gets no
// secret, and a step of a DAG with step scope gets the secrets of its list. A
// step with no name stands for the DAG itself and keeps the scope. AllSecrets
// of the scope still returns every secret of the run, so that each masker
// masks them all.
func (e Context) StepContext(step ir.Step) Context {
	if step.Name == "" || e.EnvScope == nil {
		return e
	}
	return e.withSecretScope(e.DAG.SecretScopeOf(step))
}

// SharedContext returns the context of the run for a DAG-level value that
// reaches every step, such as the DAG container. In a DAG with step scope its
// scope holds no secret (Spec 103); AllSecrets still returns every secret of
// the run.
func (e Context) SharedContext() Context {
	if e.EnvScope == nil || !e.DAG.HasSecretStepScope() {
		return e
	}
	return e.withSecretScope(ir.StepSecretScope{Scoped: true})
}

func (e Context) withSecretScope(policy ir.StepSecretScope) Context {
	if !policy.Scoped {
		return e
	}
	all := e.EnvScope.AllSecrets()
	scope := e.EnvScope.Without(func(entry cmnvalue.EnvEntry) bool {
		return entry.Source == cmnvalue.EnvSourceSecret && !policy.Allows(entry.Key)
	})
	kept := scope.AllSecrets()
	withheld := make(map[string]string)
	for name, value := range all {
		if kept[name] != value {
			withheld[withheldSecretPrefix+name] = value
		}
	}
	e.EnvScope = scope.WithMaskedSecrets(withheld)
	return e
}

// WithWithheldSecrets returns scope with each secret that a step scope
// withheld from it. It is for a DAG-level value that only Dagu reads and never
// hands to the step, such as the SMTP login of a mail step (Spec 103). A name
// that scope holds keeps its value.
func WithWithheldSecrets(scope *cmnvalue.EnvScope) *cmnvalue.EnvScope {
	restored := make(map[string]string)
	for label, value := range scope.AllSecrets() {
		name, ok := strings.CutPrefix(label, withheldSecretPrefix)
		if !ok {
			continue
		}
		if _, held := scope.Get(name); !held {
			restored[name] = value
		}
	}
	return scope.WithEntries(restored, cmnvalue.EnvSourceSecret)
}
