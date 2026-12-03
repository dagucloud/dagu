// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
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

// fetchedSecretPrefix starts the label of each deferred registry secret that a
// step of the run fetched, in the masked set of the scope of another step.
const fetchedSecretPrefix = "fetched-secret:" //nolint:gosec // A mask label prefix, not a credential.

// StepContextWithDeferred returns StepContext(step) with the deferred registry
// secrets of the list of the step (Spec 103, "Resolution"). With fetch, the
// step makes a request for each one that it did not fetch before. Without
// fetch, only a value that the step fetched before joins the scope. The values
// that other steps fetched join the masked set. On an error, the returned
// context has the scope of the step without the value.
func (e Context) StepContextWithDeferred(ctx context.Context, step ir.Step, fetch bool) (Context, error) {
	stepCtx := e.StepContext(step)
	if step.Name == "" || stepCtx.EnvScope == nil || !e.RunSecrets.hasDeferred() {
		return stepCtx, nil
	}
	stepCtx.EnvScope = stepCtx.EnvScope.WithMaskedSecrets(e.RunSecrets.fetchedMasks())
	fetched := make(map[string]string)
	for _, name := range e.DAG.SecretScopeOf(step).Names {
		if !e.RunSecrets.IsDeferred(name) {
			continue
		}
		if value, ok := e.RunSecrets.Fetched(step.Name, name); ok {
			fetched[name] = value
			continue
		}
		if !fetch {
			continue
		}
		value, err := e.RunSecrets.Fetch(ctx, step.Name, name)
		if err != nil {
			return stepCtx, err
		}
		fetched[name] = value
	}
	stepCtx.EnvScope = stepCtx.EnvScope.WithEntries(fetched, cmnvalue.EnvSourceSecret)
	return stepCtx, nil
}

// StepSecretResolver fetches the value of a registry secret for one step
// (Spec 103). The coordinator gives the value only to a step that lists it.
type StepSecretResolver interface {
	ResolveStepReference(ctx context.Context, step string, ref secretref.Ref) (string, error)
}

// RunSecrets holds the registry secrets of a run that a step fetches when it
// starts, and the NAME=value pairs that the status of the run masks, which
// grow with each fetched value. A RunSecrets is safe for concurrent use; the
// copies of a Context share one.
type RunSecrets struct {
	mu       sync.RWMutex
	pairs    []string
	seen     map[string]struct{}
	version  int
	deferred map[string]secretref.Ref
	resolver StepSecretResolver
	fetched  map[stepSecretKey]string
}

type stepSecretKey struct {
	step string
	name string
}

// NewRunSecrets returns a holder with the NAME=value pairs. resolver fetches
// the deferred registry secrets; it can be nil when deferred is empty.
func NewRunSecrets(pairs []string, deferred []secretref.Ref, resolver StepSecretResolver) *RunSecrets {
	s := &RunSecrets{
		seen:     make(map[string]struct{}),
		deferred: make(map[string]secretref.Ref, len(deferred)),
		resolver: resolver,
		fetched:  make(map[stepSecretKey]string),
	}
	for _, ref := range deferred {
		s.deferred[ref.Name] = ref
	}
	s.AddPairs(pairs...)
	return s
}

// AddPairs adds NAME=value pairs to mask.
func (s *RunSecrets) AddPairs(pairs ...string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pair := range pairs {
		if _, value, ok := strings.Cut(pair, "="); !ok || value == "" {
			continue
		}
		if _, dup := s.seen[pair]; dup {
			continue
		}
		s.seen[pair] = struct{}{}
		s.pairs = append(s.pairs, pair)
		s.version++
	}
}

// Pairs returns the NAME=value pairs to mask.
func (s *RunSecrets) Pairs() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.pairs)
}

// Version changes each time that a pair is added.
func (s *RunSecrets) Version() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.version
}

// IsDeferred reports whether the value of the secret comes when a step that
// lists it starts.
func (s *RunSecrets) IsDeferred(name string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.deferred[name]
	return ok
}

func (s *RunSecrets) hasDeferred() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.deferred) > 0
}

// Fetched returns the value that the step fetched before, with no request.
func (s *RunSecrets) Fetched(step, name string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	value, ok := s.fetched[stepSecretKey{step: step, name: name}]
	return value, ok
}

// fetchedMasks returns each value that a step of the run fetched, keyed by a
// mask label.
func (s *RunSecrets) fetchedMasks() map[string]string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	masks := make(map[string]string, len(s.fetched))
	for key, value := range s.fetched {
		masks[fetchedSecretPrefix+key.step+":"+key.name] = value
	}
	return masks
}

// ErrStepSecretUnavailable is the cause of a failed fetch of a deferred
// registry secret.
var ErrStepSecretUnavailable = errors.New("the secret is not available to the step")

// Fetch returns the value of a deferred registry secret for the step. A retry
// or a repetition of the step uses the value of the first fetch. The value
// joins the pairs to mask before Fetch returns it. The error names the step and
// the secret and has no value.
func (s *RunSecrets) Fetch(ctx context.Context, step, name string) (string, error) {
	if value, ok := s.Fetched(step, name); ok {
		return value, nil
	}
	if s == nil {
		return "", fmt.Errorf("step %q: secret %q: %w", step, name, ErrStepSecretUnavailable)
	}
	s.mu.RLock()
	ref, deferred := s.deferred[name]
	resolver := s.resolver
	s.mu.RUnlock()
	if !deferred || resolver == nil {
		return "", fmt.Errorf("step %q: secret %q: %w", step, name, ErrStepSecretUnavailable)
	}
	value, err := resolver.ResolveStepReference(ctx, step, ref)
	if err != nil {
		return "", fmt.Errorf("step %q: secret %q: %w", step, name, err)
	}
	s.AddPairs(name + "=" + value)
	s.mu.Lock()
	s.fetched[stepSecretKey{step: step, name: name}] = value
	s.mu.Unlock()
	return value, nil
}
