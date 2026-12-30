// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"slices"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec/types"
)

// loadVariables loads environment variables from strVariables and returns the
// resulting map of key->value without modifying the global OS environment.
//
// strVariables may be either a map[string]any or a []any containing maps and/or
// "key=value" strings; entries are collected in input order. For each pair, the
// value is optionally expanded with references to previously defined variables
// unless the buildFlagNoEval option is set on ctx. The environment is passed via
// context to ensure thread-safety during concurrent DAG loading. The function
// returns a validation error if the input is malformed or a value fails to
// evaluate.
func loadVariables(ctx buildContext, strVariables any) (map[string]string, error) {
	var pairs []pair
	switch a := strVariables.(type) {
	case map[string]any:
		if err := parseKeyValue(a, &pairs); err != nil {
			return nil, ir.NewValidationError("env", a, err)
		}

	case []any:
		for _, v := range a {
			switch vv := v.(type) {
			case map[string]any:
				if err := parseKeyValue(vv, &pairs); err != nil {
					return nil, ir.NewValidationError("env", v, err)
				}
			case string:
				key, val, found := strings.Cut(vv, "=")
				if !found {
					return nil, ir.NewValidationError("env", &pairs, fmt.Errorf("%w: %s", ErrInvalidEnvValue, v))
				}
				pairs = append(pairs, pair{key: key, val: val})
			default:
				return nil, ir.NewValidationError("env", &pairs, fmt.Errorf("%w: %s", ErrInvalidEnvValue, v))
			}
		}
	}

	_, vars, err := evaluatePairs(ctx, pairs)
	return vars, err
}

// loadVariablesFromEnvValue loads environment variables from a types.EnvValue.
// This function converts the typed EnvValue entries to the expected format
// and processes them using the same logic as loadVariables without modifying
// the global OS environment.
func loadVariablesFromEnvValue(ctx buildContext, env types.EnvValue) (map[string]string, error) {
	_, vars, err := loadEnvEntriesFromEnvValue(ctx, env)
	return vars, err
}

func loadEnvEntriesFromEnvValue(ctx buildContext, env types.EnvValue) ([]evaluatedEnvEntry, map[string]string, error) {
	if env.IsZero() {
		return nil, nil, nil
	}

	entries := env.Entries()
	pairs := make([]pair, len(entries))
	for i, entry := range entries {
		pairs[i] = pair{key: entry.Key, val: entry.Value}
	}

	return evaluatePairs(ctx, pairs)
}

type evaluatedEnvEntry struct {
	key   string
	value string
}

func (e evaluatedEnvEntry) String() string {
	return e.key + "=" + e.value
}

// evaluatePairs evaluates a list of key-value pairs, expanding environment
// variables unless buildFlagNoEval is set.
//
// An entry that reads a param whose eval waits for the run, directly or through
// an entry before it, stays as written. The captured env of the build options
// may hold such an entry from an earlier load. It is then no value to take, and
// the entry resolves again, so the load of the run, which has the param, gives
// it its value however many processes hand the env on.
func evaluatePairs(ctx buildContext, pairs []pair) ([]evaluatedEnvEntry, map[string]string, error) {
	vars := make(map[string]string, len(pairs))
	entries := make([]evaluatedEnvEntry, 0, len(pairs))

	// Build base scope once outside the loop to reduce allocations.
	// New entries are chained immutably as each pair is evaluated.
	var scope *cmnvalue.EnvScope
	var evalCtx context.Context
	if !ctx.opts.Has(buildFlagNoEval) {
		// Use the shared build scope (which includes resolved params)
		// instead of a fresh OS-only scope, so env: can reference ${param_name}.
		if ctx.envScope != nil && ctx.envScope.scope != nil {
			scope = ctx.envScope.scope
		} else {
			scope = cmnvalue.NewEnvScope(nil, true)
		}
		scope = scope.WithoutInheritedRunEnv()
		evalCtx = ctx.ctx
		if evalCtx == nil {
			evalCtx = context.Background()
		}
	}
	var consts map[string]any
	var params cmnvalue.Values
	var paramsJSON string
	var paramDeclarations cmnvalue.Values
	var acceptedParams []string
	// The names that an unresolved entry reads: here, and in the captured env.
	var waiting, unresolved []string
	if ctx.envScope != nil {
		consts = ctx.envScope.consts
		params = ctx.envScope.params
		paramsJSON = ctx.envScope.paramsJSON
		paramDeclarations = ctx.envScope.paramDeclarations
		acceptedParams = ctx.envScope.acceptedParams
		waiting = slices.Clone(ctx.envScope.deferredParams)
		unresolved = slices.Clone(ctx.envScope.evalParams)
	}

	for i, p := range pairs {
		if err := validateEnvPair("env", i, p); err != nil {
			return nil, nil, err
		}
		value := p.val

		if !ctx.opts.Has(buildFlagNoEval) {
			if presolved, ok := ctx.opts.BuildEnv[p.key]; ok {
				if !readsParams(presolved, unresolved) {
					value = presolved
					scope = scope.WithEntry(p.key, value, cmnvalue.EnvSourcePresolved)
					vars[p.key] = value
					entries = append(entries, evaluatedEnvEntry{key: p.key, value: value})
					continue
				}
				unresolved = append(unresolved, p.key)
			}
			if readsParams(value, waiting) {
				waiting = append(waiting, p.key)
				vars[p.key] = value
				entries = append(entries, evaluatedEnvEntry{key: p.key, value: value})
				continue
			}

			var err error
			resolver := cmnvalue.NewResolver(
				cmnvalue.StaticScope{Consts: cmnvalue.Values(consts), Params: paramDeclarations},
				cmnvalue.RuntimeScope{Consts: cmnvalue.Values(consts), Params: params, ParamsJSON: paramsJSON, Env: scope},
				cmnvalue.WithValueReferenceNotices(buildNoticeSink(ctx.valueReferenceNotices, acceptedParams)),
			)
			value, err = resolver.String(evalCtx, value, cmnvalue.DAGEnvField(fmt.Sprintf("env[%d]", i)))
			if err != nil {
				return nil, nil, ir.NewValidationError("env", p.val,
					fmt.Errorf("%w: %s: %w", ErrInvalidEnvValue, p.val, err))
			}

			// Add evaluated value to scope for next iteration
			scope = scope.WithEntry(p.key, value, cmnvalue.EnvSourceDAGEnv)
		}

		vars[p.key] = value
		entries = append(entries, evaluatedEnvEntry{key: p.key, value: value})
	}

	return entries, vars, nil
}

// readsParams reports whether raw reads one of names, or all params at once.
func readsParams(raw string, names []string) bool {
	return len(names) > 0 && (cmnvalue.HasReferenceToName(raw, names...) || cmnvalue.HasReferenceToPath(raw, "params"))
}

func validateEnvPair(field string, idx int, p pair) error {
	if cmnvalue.ValidEnvName(p.key) {
		return nil
	}
	return ir.NewValidationError(
		field,
		p.key,
		fmt.Errorf("%w: invalid environment variable name %q at %s[%d]", ErrInvalidEnvValue, p.key, field, idx),
	)
}

// collectRawPairs parses environment variable definitions from strVariables
// into raw "KEY=VALUE" strings without any evaluation or expansion.
// This is used for container env, where evaluation is deferred to runtime
// so that DAG-level env, params, and step outputs are available in scope.
func collectRawPairs(strVariables any) ([]string, error) {
	var pairs []pair
	switch a := strVariables.(type) {
	case map[string]any:
		if err := parseKeyValue(a, &pairs); err != nil {
			return nil, ir.NewValidationError("env", a, err)
		}

	case []any:
		for _, v := range a {
			switch vv := v.(type) {
			case map[string]any:
				if err := parseKeyValue(vv, &pairs); err != nil {
					return nil, ir.NewValidationError("env", v, err)
				}
			case string:
				key, _, found := strings.Cut(vv, "=")
				if !found {
					return nil, ir.NewValidationError("env", &pairs, fmt.Errorf("%w: %s", ErrInvalidEnvValue, v))
				}
				pairs = append(pairs, pair{key: key, val: vv[len(key)+1:]})
			default:
				return nil, ir.NewValidationError("env", &pairs, fmt.Errorf("%w: %s", ErrInvalidEnvValue, v))
			}
		}
	}

	if len(pairs) == 0 {
		return nil, nil
	}

	envs := make([]string, len(pairs))
	for i, p := range pairs {
		if err := validateEnvPair("env", i, p); err != nil {
			return nil, err
		}
		envs[i] = fmt.Sprintf("%s=%s", p.key, p.val)
	}
	return envs, nil
}

// pair represents a key-value pair.
type pair struct {
	key string
	val string
}

// parseKeyValue parse a key-value pair from a map and appends it to the pairs
// slice. Each entry in the map must have a string key and a string value.
func parseKeyValue(m map[string]any, pairs *[]pair) error {
	for key, v := range m {
		*pairs = append(*pairs, pair{key: key, val: cmnvalue.FormatScalar(v)})
	}
	return nil
}
