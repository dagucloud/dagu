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
// preserved as-is. A dag without YamlData is returned unchanged.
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
// dag. A DAG without deferred params is returned unchanged.
func EvaluateDeferredParams(ctx context.Context, dag *ir.DAG, dates []ir.DateValue, runContext cmnvalue.BuiltinContext) (*ir.DAG, error) {
	if len(dag.DeferredParams) == 0 {
		return dag, nil
	}
	// Quoted, an empty value stays the value of its own param.
	params := QuoteRuntimeParams(dag.Params, dag.ParamDefs)
	return reloadFromYAML(ctx, dag, params, WithRunValues(dates, runContext))
}

// reloadFromYAML reloads dag from its YamlData with params, reusing the
// captured env. When some params had no value as dag was built, the env
// entries the DAG declares are resolved again, since they may read them.
func reloadFromYAML(ctx context.Context, dag *ir.DAG, params []string, extra ...LoadOption) (*ir.DAG, error) {
	if len(dag.YamlData) == 0 {
		return dag, nil
	}
	var resolveAgain map[string]struct{}
	if len(dag.DeferredParams) > 0 {
		resolveAgain = declaredEnvKeys(dag.YamlData)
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
	for key := range resolveAgain {
		delete(buildEnvMap, key)
	}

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

	dag.RestoreUnpersistedFrom(fresh)
	dag.DeferredParams = fresh.DeferredParams
	// Env is the one restored field that is merged rather than replaced, so it is
	// resolved after the wholesale copy.
	dag.Env = buildenv.AppendMissing(fresh.Env, loadedEnv, buildenv.FromMap(dag.PresolvedBuildEnv), transportEnv)

	ir.InitializeDefaults(dag)

	return dag, nil
}

// declaredEnvKeys returns the keys of the env entries the DAG's own YAML
// declares, as opposed to those of its base config.
func declaredEnvKeys(yamlData []byte) map[string]struct{} {
	docs, err := decodeDocuments(yamlData)
	if err != nil || len(docs) == 0 {
		return nil
	}
	def, err := decode(docs[0].data)
	if err != nil || def == nil {
		return nil
	}
	entries := def.Env.Entries()
	keys := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		keys[entry.Key] = struct{}{}
	}
	return keys
}

// DefinedLabels returns the labels that the definition of dag, with its base
// config, gives it. dag.Labels also holds those that were added as a run
// started.
func DefinedLabels(ctx context.Context, dag *ir.DAG) (ir.Labels, error) {
	loadOpts := []LoadOption{OnlyMetadata(), WithoutEval(), SkipSchemaValidation(), SkipSkillRead(), DeferQueue()}
	if dag.Name != "" {
		loadOpts = append(loadOpts, WithName(dag.Name))
	}
	if len(dag.BaseConfigData) > 0 {
		loadOpts = append(loadOpts, WithBaseConfigContent(dag.BaseConfigData))
	}
	defined, err := LoadYAML(ctx, dag.YamlData, loadOpts...)
	if err != nil {
		return nil, err
	}
	return defined.Labels, nil
}
