// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
)

type agentModelPlanner struct {
	candidates []agentModelCandidate
	current    int
	failures   []error
}

type agentModelCandidate struct {
	cfg      *ir.LLMConfig
	planner  *agentloop.Planner
	setupErr error
}

func newAgentModelPlanner(
	ctx context.Context,
	cfg *ir.LLMConfig,
	models []ir.ModelEntry,
	catalog *agentloop.Catalog,
	system string,
	mask agentloop.MaskFunc,
	log io.Writer,
) *agentModelPlanner {
	candidates := make([]agentModelCandidate, len(models))
	for i, model := range models {
		effectiveCfg := EffectiveLLMConfig(cfg, model)
		provider, err := NewLLMProvider(withModelKey(ctx, effectiveCfg), effectiveCfg)
		candidates[i] = agentModelCandidate{cfg: effectiveCfg, setupErr: err}
		if err == nil {
			candidates[i].planner = agentloop.NewPlanner(
				provider, effectiveCfg, catalog, system, mask,
				llmpkg.RetryOptions{Log: log, Fallback: i < len(models)-1})
		}
	}
	return &agentModelPlanner{candidates: candidates}
}

// withModelKey returns ctx whose env also holds each secret that the API key
// of cfg reads, when the step scope withheld it from the agent. Only the code
// that calls the model reads the key, so no action process gets it unless the
// action lists it (Spec 103).
func withModelKey(ctx context.Context, cfg *ir.LLMConfig) context.Context {
	providerType, err := llmpkg.ParseProviderType(cfg.Provider)
	env := GetEnv(ctx)
	if err != nil || env.Scope == nil {
		return ctx
	}
	withheld := runctx.WithWithheldSecrets(env.Scope)
	keys := make(map[string]string)
	for _, name := range cmnvalue.EnvReferenceNames(NormalizeEnvVarExpr(apiKeyName(cfg, providerType))) {
		if _, held := env.Scope.Get(name); held {
			continue
		}
		if value, ok := withheld.Get(name); ok {
			keys[name] = value
		}
	}
	if len(keys) == 0 {
		return ctx
	}
	env.Scope = env.Scope.WithEntries(keys, cmnvalue.EnvSourceSecret)
	return WithEnv(ctx, env)
}

func (p *agentModelPlanner) Next(
	ctx context.Context,
	state *agentloop.State,
	observationKeepRecent int,
	observationMaxBytes int,
) ([]agentloop.Decision, error) {
	recoveryAttempted := false

	for {
		candidate := &p.candidates[p.current]
		if len(p.candidates) > 1 {
			logger.Info(ctx, "Attempting agent decision",
				slog.String("provider", candidate.cfg.Provider),
				slog.String("model", candidate.cfg.Model),
				slog.Int("modelIndex", p.current))
		}

		decision, err := candidate.Next(ctx, state)
		if err == nil {
			return decision, nil
		}

		if errors.Is(err, llmpkg.ErrContextTooLong) &&
			observationKeepRecent > 0 && !recoveryAttempted {
			compacted := state.CompactAllObservations(observationMaxBytes)
			if compacted > 0 {
				state.EnableObservationAging()
				recoveryAttempted = true
				logger.Warn(ctx, "Agent context overflowed; retrying with aged observations",
					slog.String("provider", candidate.cfg.Provider),
					slog.String("model", candidate.cfg.Model),
					slog.Int("compactedObservations", compacted))
				decision, err = candidate.Next(ctx, state)
				if err == nil {
					return decision, nil
				}
				err = fmt.Errorf("agent decision failed after aging observations: %w", err)
			}
		}

		if len(p.candidates) == 1 || ctx.Err() != nil {
			return nil, err
		}

		logger.Warn(ctx, "Agent model failed",
			slog.String("provider", candidate.cfg.Provider),
			slog.String("model", candidate.cfg.Model),
			tag.Error(err))
		p.failures = append(p.failures, fmt.Errorf(
			"%s/%s: %w", candidate.cfg.Provider, candidate.cfg.Model, err))

		if p.current == len(p.candidates)-1 {
			return nil, fmt.Errorf("all %d agent models exhausted: %w",
				len(p.candidates), errors.Join(p.failures...))
		}

		p.current++
		next := &p.candidates[p.current]
		logger.Info(ctx, "Falling back to next agent model",
			slog.String("provider", next.cfg.Provider),
			slog.String("model", next.cfg.Model),
			slog.Int("modelIndex", p.current))
	}
}

func (c *agentModelCandidate) Next(
	ctx context.Context,
	state *agentloop.State,
) ([]agentloop.Decision, error) {
	if c.setupErr != nil {
		return nil, c.setupErr
	}
	return c.planner.Next(ctx, state)
}
