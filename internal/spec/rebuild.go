// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RebuildFromYAML restores the fields of dag that JSON serialization excludes by
// reloading its YamlData, and returns dag. Fields that survive serialization are
// preserved as-is, and a param's eval still waits for the run. A dag without
// YamlData is returned unchanged.
//
// Callers must resolve the runtime environment before calling, so those values
// are visible to the rebuild. When paramsOverride is supplied its first element
// replaces the DAG's params for the reload.
//
// Env is drawn from the reloaded YAML and from the environment captured when the
// run was first built. A captured key overrides the YAML's declaration of it, so
// the rebuild reuses the original value rather than one the current process may
// resolve differently or fail to resolve at all. Keys the YAML does not declare
// are appended from the captured environment instead of being dropped.
func RebuildFromYAML(ctx context.Context, dag *ir.DAG, paramsOverride ...[]string) (*ir.DAG, error) {
	params := dag.Params
	if len(paramsOverride) > 0 {
		params = paramsOverride[0]
	}
	return reloadFromYAML(ctx, dag, params)
}

// EvaluateDeferredParams rebuilds dag with the run's dates and context, so
// the params that dag.DeferredParams names get their values, and returns
// dag. The params whose eval the load of dag ran keep their values, and dag
// keeps its working directory. A DAG without deferred params is returned
// unchanged.
func EvaluateDeferredParams(ctx context.Context, dag *ir.DAG, dates []ir.DateValue, runContext cmnvalue.BuiltinContext) (*ir.DAG, error) {
	if len(dag.DeferredParams) == 0 {
		return dag, nil
	}
	// The YAML alone tells neither the directory of the DAG's file nor the
	// caller's default working directory.
	explicit := dag.WorkingDirExplicit
	evaluated, err := reloadFromYAML(ctx, dag, StartParams(dag),
		WithRunValues(dates, runContext), WithDefaultWorkingDir(dag.WorkingDir))
	if err != nil {
		return nil, err
	}
	evaluated.WorkingDirExplicit = explicit
	return evaluated, nil
}

// reloadFromYAML reloads dag from its YamlData with params, a text or a list as
// WithParams takes, reusing the captured env.
func reloadFromYAML(ctx context.Context, dag *ir.DAG, params any, extra ...LoadOption) (*ir.DAG, error) {
	if len(dag.YamlData) == 0 {
		return dag, nil
	}

	loadedEnv := append([]string{}, dag.Env...)
	buildEnvMap := buildenv.ToMap(dag.Env)
	if buildEnvMap == nil {
		buildEnvMap = make(map[string]string)
	}
	maps.Copy(buildEnvMap, dag.PresolvedBuildEnv)

	presolvedBuildEnv, err := buildenv.Load()
	if err != nil {
		return nil, fmt.Errorf("failed to load presolved build env: %w", err)
	}
	transportEnv := buildenv.FromMap(presolvedBuildEnv.Env)
	maps.Copy(buildEnvMap, presolvedBuildEnv.Env)

	// The steps of dag keep the skills that the run received, so the
	// rebuild reads no skill folder. The run keeps the queue it was admitted
	// to, so the rebuild does not resolve the queue field again.
	loadOpts := []LoadOption{
		WithParams(params),
		SkipSchemaValidation(),
		SkipSkillRead(),
		DeferQueue(),
	}
	runtimeResolved := dag.RuntimeResolved || presolvedBuildEnv.RuntimeResolved
	if len(buildEnvMap) > 0 || runtimeResolved {
		loadOpts = append(loadOpts, WithBuildEnvSnapshot(buildenv.Snapshot{
			Env:             buildEnvMap,
			RuntimeResolved: runtimeResolved,
		}))
	}
	if len(dag.BaseConfigData) > 0 {
		loadOpts = append(loadOpts, WithBaseConfigContent(dag.BaseConfigData))
	}
	if dag.Name != "" {
		loadOpts = append(loadOpts, WithName(dag.Name))
	}
	loadOpts = append(loadOpts, extra...)

	fresh, err := LoadYAML(ctx, dag.YamlData, loadOpts...)
	if err != nil {
		return nil, err
	}

	if len(dag.DeferredParams) > 0 {
		// The captured env takes the values of the entries that waited for a
		// param, for the next rebuild.
		for key, value := range buildenv.ToMap(fresh.Env) {
			if _, captured := dag.PresolvedBuildEnv[key]; captured {
				dag.PresolvedBuildEnv[key] = value
			}
		}
	}
	// fresh captures all of these entries but the ones with a secret, which an
	// older version stored.
	maps.DeleteFunc(dag.PresolvedBuildEnv, func(key, _ string) bool {
		_, captured := fresh.PresolvedBuildEnv[key]
		return !captured
	})
	dag.RestoreUnpersistedFrom(fresh)
	dag.DeferredParams = fresh.DeferredParams
	// Env is the one restored field that is merged rather than replaced, so it is
	// resolved after the wholesale copy.
	dag.Env = buildenv.AppendMissing(fresh.Env, loadedEnv, buildenv.FromMap(dag.PresolvedBuildEnv), transportEnv)

	ir.InitializeDefaults(dag)

	return dag, nil
}
