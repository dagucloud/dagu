// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"maps"
	"slices"
	"strings"
	"sync"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// SecretsForMasking returns the NAME=value pairs of every secret of the run,
// also of the secrets that the current step does not get.
func (e Context) SecretsForMasking() []string {
	pairs := e.RunSecrets.Pairs()
	if e.EnvScope != nil {
		secrets := e.EnvScope.AllSecrets()
		for _, key := range slices.Sorted(maps.Keys(secrets)) {
			pairs = append(pairs, key+"="+secrets[key])
		}
	}
	return pairs
}

// StepContext returns the context of the run for one step. Its scope keeps
// only the secrets that the step gets (Spec 103): an untrusted step gets no
// secret, and a step of a DAG with step scope gets the secrets of its list. A
// step with no name stands for the DAG itself and keeps the scope.
func (e Context) StepContext(step ir.Step) Context {
	if step.Name == "" || e.EnvScope == nil {
		return e
	}
	policy := e.DAG.SecretScopeOf(step)
	if !policy.Scoped {
		return e
	}
	e.EnvScope = e.EnvScope.Without(func(entry cmnvalue.EnvEntry) bool {
		return entry.Source == cmnvalue.EnvSourceSecret && !policy.Allows(entry.Key)
	})
	return e
}

// RunSecrets holds the values of the secrets of one run. Each log and each
// record of the run masks every value that it holds, also the values that a
// step does not get. A RunSecrets is safe for concurrent use; the copies of a
// Context share one.
type RunSecrets struct {
	mu    sync.RWMutex
	pairs []string
	seen  map[string]struct{}
}

// NewRunSecrets returns a holder with the NAME=value pairs.
func NewRunSecrets(pairs []string) *RunSecrets {
	s := &RunSecrets{seen: make(map[string]struct{})}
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
	}
}

// AddMap adds the entries of values to mask.
func (s *RunSecrets) AddMap(values map[string]string) {
	if s == nil || len(values) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(values))
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+values[key])
	}
	s.AddPairs(pairs...)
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
