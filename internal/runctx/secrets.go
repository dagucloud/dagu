// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// withheldSecretPrefix starts the label of each secret value that a step does
// not get, in the masked set of its scope. A variable name holds no ":", so a
// label never collides with a variable.
const withheldSecretPrefix = "withheld-secret:" //nolint:gosec // A mask label prefix, not a credential.

// StepContext returns the context of the run for one step. Its scope keeps
// only the secrets that the step gets (Spec 103): an agent step gets no
// secret, and a step of a DAG with step scope gets the secrets of its list. A
// step with no name stands for the DAG itself and keeps the scope. AllSecrets
// of the scope still returns every secret of the run, so that each masker
// masks them all. Once an agent.run step of the run has started, the scope of
// another step also holds the git setting of Spec 103, "Protections for later
// steps".
func (e Context) StepContext(step ir.Step) Context {
	if step.Name == "" || e.EnvScope == nil {
		return e
	}
	e = e.withSecretScope(e.DAG.SecretScopeOf(step))
	if step.AgentRun == nil && e.AgentStepRan() {
		e.EnvScope = withGitSafety(e.EnvScope)
	}
	return e
}

// replacedSecretPrefix starts the label of a secret value that the git
// setting extended, in the masked set of the scope.
const replacedSecretPrefix = "replaced-secret:" //nolint:gosec // A mask label prefix, not a credential.

// withGitSafety returns scope with the git setting of Spec 103, "Protections
// for later steps". A variable that the setting extends, such as
// GIT_CONFIG_PARAMETERS, keeps its source, so a secret stays a secret, and
// its value before the setting stays masked.
func withGitSafety(scope *cmnvalue.EnvScope) *cmnvalue.EnvScope {
	var entries []cmnvalue.EnvEntry
	replaced := make(map[string]string)
	for key, value := range sandbox.GitSafetyEntries(scope.Get) {
		entry, ok := scope.GetEntry(key)
		switch {
		case !ok:
			entry = cmnvalue.EnvEntry{Key: key, Source: cmnvalue.EnvSourceDAGEnv}
		case entry.Source == cmnvalue.EnvSourceSecret:
			replaced[replacedSecretPrefix+key] = entry.Value
		}
		entry.Value = value
		entries = append(entries, entry)
	}
	return scope.WithEnvEntries(entries).WithMaskedSecrets(replaced)
}

// SharedContext returns the context of the run for a DAG-level value that
// reaches every step, such as the DAG container. In a DAG with step scope or
// with an agent.run step its scope holds no secret (Spec 103); AllSecrets
// still returns every secret of the run.
func (e Context) SharedContext() Context {
	if e.EnvScope == nil || !e.DAG.SharedValuesReadNoSecret() {
		return e
	}
	return e.withSecretScope(ir.StepSecretScope{Scoped: true})
}

func (e Context) withSecretScope(policy ir.StepSecretScope) Context {
	if !policy.Scoped {
		return e
	}
	all := e.EnvScope.AllSecrets()
	// A deferred secret has no entry until a step fetches it, so a variable
	// of its name from another source is dropped in its place.
	scope := e.EnvScope.Without(func(entry cmnvalue.EnvEntry) bool {
		isSecret := entry.Source == cmnvalue.EnvSourceSecret || e.RunSecrets.defers(entry.Key)
		return isSecret && !policy.Allows(entry.Key)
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

// fetchedSecretPrefix starts the label of each registry secret value that a
// step of the run fetched, in the masked set of the scope of every later step.
const fetchedSecretPrefix = "fetched-secret:" //nolint:gosec // A mask label prefix, not a credential.

// FetchStepSecrets returns StepContext(step) with the value of each registry
// secret of the list of the step that comes when the step starts (Spec 103,
// "Resolution"). The step asks for each value; a context that already holds
// the values of the step, such as the one of a retry or a repeat, asks for
// none. The values that steps fetched before join the masked set. On an error
// the returned context has the scope of the step without the value, and the
// error names the step and the secret and has no value.
func (e Context) FetchStepSecrets(ctx context.Context, step ir.Step) (Context, error) {
	stepCtx := e.StepContext(step)
	if step.Name == "" || stepCtx.EnvScope == nil || e.RunSecrets == nil {
		return stepCtx, nil
	}
	stepCtx.EnvScope = stepCtx.EnvScope.WithMaskedSecrets(e.RunSecrets.masks())
	if e.fetchedStep == step.Name {
		return stepCtx, nil
	}
	values := make(map[string]string)
	for _, name := range e.DAG.SecretScopeOf(step).Names {
		ref, deferred := e.RunSecrets.deferred[name]
		if !deferred {
			continue
		}
		value, err := e.RunSecrets.fetch(ctx, step.Name, ref)
		if err != nil {
			return stepCtx, err
		}
		values[name] = value
	}
	stepCtx.EnvScope = stepCtx.EnvScope.WithEntries(values, cmnvalue.EnvSourceSecret)
	stepCtx.fetchedStep = step.Name
	return stepCtx, nil
}

// StepSecretResolver fetches the value of a registry secret for one step
// (Spec 103). The coordinator gives the value only to a step that lists it.
type StepSecretResolver interface {
	ResolveStepReference(ctx context.Context, step string, ref secretref.Ref) (string, error)
}

// RunSecrets holds the registry secrets of a run whose value a step fetches
// when it starts, and each value fetched so far, which the run keeps only to
// mask it. A RunSecrets is safe for concurrent use; the copies of a Context
// share one.
type RunSecrets struct {
	deferred map[string]secretref.Ref
	resolver StepSecretResolver

	mu       sync.Mutex
	fetched  []string
	seen     map[string]struct{}
	watchers map[*func(...string)]struct{}
}

// NewRunSecrets returns the holder of the deferred registry secrets, which
// resolver fetches. It returns nil when deferred is empty; resolver must not
// be nil otherwise.
func NewRunSecrets(deferred []secretref.Ref, resolver StepSecretResolver) *RunSecrets {
	if len(deferred) == 0 {
		return nil
	}
	s := &RunSecrets{
		deferred: make(map[string]secretref.Ref, len(deferred)),
		resolver: resolver,
		seen:     make(map[string]struct{}),
		watchers: make(map[*func(...string)]struct{}),
	}
	for _, ref := range deferred {
		s.deferred[ref.Name] = ref
	}
	return s
}

// Pairs returns each fetched value as a NAME=value pair to mask, in the order
// of the fetches. The list only grows.
func (s *RunSecrets) Pairs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.fetched)
}

// Watch calls add with each value fetched so far, then with each value that a
// later fetch brings, until stop is called. It lets a step that already runs
// mask a value that another step fetches. add must not call s.
func (s *RunSecrets) Watch(add func(values ...string)) (stop func()) {
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	values := make([]string, 0, len(s.fetched))
	for _, pair := range s.fetched {
		_, value, _ := strings.Cut(pair, "=")
		values = append(values, value)
	}
	add(values...)
	key := &add
	s.watchers[key] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.watchers, key)
	}
}

// defers reports whether the secret with the name waits for its step.
func (s *RunSecrets) defers(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.deferred[name]
	return ok
}

// masks returns each fetched value keyed by a mask label.
func (s *RunSecrets) masks() map[string]string {
	pairs := s.Pairs()
	masks := make(map[string]string, len(pairs))
	for i, pair := range pairs {
		_, value, _ := strings.Cut(pair, "=")
		masks[fmt.Sprintf("%s%d", fetchedSecretPrefix, i)] = value
	}
	return masks
}

// fetch asks for the value of ref for the step. The value joins the pairs to
// mask before fetch returns it.
func (s *RunSecrets) fetch(ctx context.Context, step string, ref secretref.Ref) (string, error) {
	value, err := s.resolver.ResolveStepReference(ctx, step, ref)
	if err != nil {
		return "", fmt.Errorf("step %q: secret %q: %w", step, ref.Name, err)
	}
	if value != "" {
		pair := ref.Name + "=" + value
		s.mu.Lock()
		if _, dup := s.seen[pair]; !dup {
			s.seen[pair] = struct{}{}
			s.fetched = append(s.fetched, pair)
			for add := range s.watchers {
				(*add)(value)
			}
		}
		s.mu.Unlock()
	}
	return value, nil
}
