// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/build"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

func prepareBuildPlan(ctx context.Context, plan *Plan) error {
	dag := GetDAGContext(ctx).DAG
	if dag == nil || dag.Type != ir.TypeBuild {
		return nil
	}
	baseEnv, err := NewEnvWithError(ctx, ir.Step{})
	if err != nil {
		return err
	}
	base := buildDeclaredPathBase(dag, baseEnv.WorkingDir)
	pathKeys := build.NewPathKeyResolver()
	producers := make(map[string]string)
	declaredPaths := make(map[string]string)

	for _, node := range plan.Nodes() {
		step := node.Step()
		// Step copies share their declaration slices with the node and with
		// status snapshots read concurrently, so resolve paths into new slices
		// and publish them through SetStep.
		step.Inputs = slices.Clone(step.Inputs)
		step.Outputs = slices.Clone(step.Outputs)
		env, err := NewPlanEnvForNodeWithError(ctx, node, plan)
		if err != nil {
			return err
		}
		resolver := resolverFromEnv(ctx, env)
		for idx := range step.Inputs {
			resolved, err := resolver.String(ctx, step.Inputs[idx].Path, cmnvalue.WorkflowField(fmt.Sprintf("steps.%s.inputs.%s.path", step.Name, step.Inputs[idx].Name)))
			if err != nil {
				return err
			}
			if cmnvalue.HasValueReference(resolved) {
				return fmt.Errorf("step %s input %s path must resolve before execution", step.Name, step.Inputs[idx].Name)
			}
			step.Inputs[idx].Path, err = build.ResolvePath(resolved, base, false)
			if err != nil {
				return fmt.Errorf("step %s input %s: %w", step.Name, step.Inputs[idx].Name, err)
			}
			declaredPaths[pathKeys.ComparisonKey(step.Inputs[idx].Path)] = fmt.Sprintf("build input %s declared by %s", step.Inputs[idx].Name, step.Name)
		}
		for idx := range step.Outputs {
			if step.Outputs[idx].Path == "" {
				continue
			}
			resolved, err := resolver.String(ctx, step.Outputs[idx].Path, cmnvalue.WorkflowField(fmt.Sprintf("steps.%s.outputs.%s.path", step.Name, step.Outputs[idx].Name)))
			if err != nil {
				return err
			}
			if cmnvalue.HasValueReference(resolved) {
				return fmt.Errorf("step %s output %s path must resolve before execution", step.Name, step.Outputs[idx].Name)
			}
			step.Outputs[idx].Path, err = build.ResolvePath(resolved, base, true)
			if err != nil {
				return fmt.Errorf("step %s output %s: %w", step.Name, step.Outputs[idx].Name, err)
			}
			key := pathKeys.ComparisonKey(step.Outputs[idx].Path)
			if previous, exists := producers[key]; exists {
				return fmt.Errorf("build output path %s has multiple producers: %s and %s", step.Outputs[idx].Path, previous, step.Name)
			}
			producers[key] = step.Name
			declaredPaths[key] = fmt.Sprintf("build output produced by %s", step.Name)
		}
		for _, input := range step.Inputs {
			for _, output := range step.Outputs {
				if output.Path != "" && pathKeys.ComparisonKey(input.Path) == pathKeys.ComparisonKey(output.Path) {
					return fmt.Errorf("step %s declares the same path as input and output: %s", step.Name, input.Path)
				}
			}
		}
		node.SetStep(step)
	}

	for _, node := range plan.Nodes() {
		step := node.Step()
		env, err := NewPlanEnvForNodeWithError(ctx, node, plan)
		if err != nil {
			return err
		}
		if err := validateBuildRedirectAliases(ctx, step, env, base, declaredPaths, pathKeys, true); err != nil {
			return err
		}

		for _, input := range node.Step().Inputs {
			if producer, ok := producers[pathKeys.ComparisonKey(input.Path)]; ok {
				if err := plan.AddInferredDependency(producer, node.Name()); err != nil {
					return fmt.Errorf("infer dependency %s -> %s: %w", producer, node.Name(), err)
				}
			}
		}
	}
	return nil
}

func buildDeclaredPathBase(dag *ir.DAG, runtimeWorkingDir string) string {
	if dag.WorkingDirExplicit {
		return runtimeWorkingDir
	}
	return dag.WorkingDir
}

type buildRedirect struct {
	field    string
	path     string
	artifact bool
}

func validateBuildRuntimeRedirectAliases(ctx context.Context, plan *Plan, node *Node) error {
	dag := GetDAGContext(ctx).DAG
	if dag == nil || dag.Type != ir.TypeBuild {
		return nil
	}
	step := node.Step()
	field := cmnvalue.StepArtifactOutputField("")
	if !field.HasValueReference(step.Stdout) &&
		!field.HasValueReference(step.Stderr) &&
		!field.HasValueReference(step.StdoutArtifact) &&
		!field.HasValueReference(step.StderrArtifact) {
		return nil
	}

	pathKeys := build.NewPathKeyResolver()
	declaredPaths := make(map[string]string)
	for _, planNode := range plan.Nodes() {
		step := planNode.Step()
		for _, input := range step.Inputs {
			declaredPaths[pathKeys.ComparisonKey(input.Path)] = fmt.Sprintf("build input %s declared by %s", input.Name, step.Name)
		}
		for _, output := range step.Outputs {
			if output.Path != "" {
				declaredPaths[pathKeys.ComparisonKey(output.Path)] = fmt.Sprintf("build output produced by %s", step.Name)
			}
		}
	}
	env := GetEnv(ctx)
	return validateBuildRedirectAliases(
		ctx,
		step,
		env,
		buildDeclaredPathBase(dag, env.WorkingDir),
		declaredPaths,
		pathKeys,
		false,
	)
}

func validateBuildRedirectAliases(
	ctx context.Context,
	step ir.Step,
	env Env,
	base string,
	declaredPaths map[string]string,
	pathKeys *build.PathKeyResolver,
	deferUnresolved bool,
) error {
	redirects := []buildRedirect{
		{field: "stdout", path: step.Stdout},
		{field: "stderr", path: step.Stderr},
	}
	if step.StdoutArtifact != "" {
		redirects = append(redirects, buildRedirect{field: "stdout.artifact", path: step.StdoutArtifact, artifact: true})
	}
	if step.StderrArtifact != "" {
		redirects = append(redirects, buildRedirect{field: "stderr.artifact", path: step.StderrArtifact, artifact: true})
	}

	// A deferred alias may legitimately carry a reference that only resolves
	// once the producing step has run, so it must not warn here.
	resolver := resolverFromEnv(ctx, env)
	if deferUnresolved {
		resolver = resolverWithoutNotices(env)
	}
	for _, redirect := range redirects {
		if redirect.path == "" {
			continue
		}
		field := cmnvalue.StepArtifactOutputField(redirect.field)
		resolved, err := resolver.String(ctx, redirect.path, field)
		if err != nil {
			return err
		}
		if field.HasValueReference(resolved) {
			if deferUnresolved {
				continue
			}
			return fmt.Errorf("step %s %s path must resolve before execution", step.Name, redirect.field)
		}
		if redirect.artifact {
			rel, err := cleanArtifactOutputPath(resolved)
			if err != nil {
				return fmt.Errorf("step %s %s: %w", step.Name, redirect.field, err)
			}
			artifactDir := ""
			if env.Scope != nil {
				artifactDir, _ = env.Scope.Get(runenv.EnvKeyDAGRunArtifactsDir)
			}
			if strings.TrimSpace(artifactDir) == "" {
				return fmt.Errorf("step %s %s: %s is not set; enable artifacts for this DAG", step.Name, redirect.field, runenv.EnvKeyDAGRunArtifactsDir)
			}
			artifactDir, err = filepath.Abs(artifactDir)
			if err != nil {
				return fmt.Errorf("step %s %s: resolve artifact directory: %w", step.Name, redirect.field, err)
			}
			resolved = filepath.Join(filepath.Clean(artifactDir), filepath.FromSlash(rel))
		} else if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(base, resolved)
		}
		cleaned := filepath.Clean(resolved)
		if declaration, ok := declaredPaths[pathKeys.ComparisonKey(cleaned)]; ok {
			return fmt.Errorf("step %s %s path aliases %s: %s", step.Name, redirect.field, declaration, resolved)
		}
		// Declared paths are regular files, so nothing can exist beneath one.
		// Creating the redirect's parents would replace the file with a directory.
		for parent := filepath.Dir(cleaned); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			if declaration, ok := declaredPaths[pathKeys.ComparisonKey(parent)]; ok {
				return fmt.Errorf("step %s %s path is inside %s: %s", step.Name, redirect.field, declaration, resolved)
			}
		}
	}
	return nil
}
