// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// PrepareDAG validates, installs, and exposes the tools declared by a DAG.
func PrepareDAG(ctx context.Context, dag *ir.DAG, installer Installer, opts InstallOptions, basePath string) ([]string, error) {
	if dag == nil || dag.Tools == nil {
		return nil, nil
	}
	if installer == nil {
		return nil, fmt.Errorf("tools installer is required")
	}
	if err := ValidateDAGSupported(dag); err != nil {
		return nil, err
	}
	// Mixed toolsets need a separate explicit-only environment. Keep the
	// complete toolset for skill-bearing steps, but never expose its inferred
	// Node commands to other steps. Aqua reuses its package cache.
	var explicit []ir.ToolPackage
	for _, pkg := range dag.Tools.Packages {
		if !pkg.InferredForHarnessSkills {
			explicit = append(explicit, pkg)
		}
	}
	mixed := len(explicit) > 0 && len(explicit) < len(dag.Tools.Packages)
	logger.Info(ctx, "Preparing DAG tools", slog.Int("packages", len(dag.Tools.Packages)))
	manifest, err := installer.Install(ctx, dag.Tools, opts)
	if err != nil {
		return nil, fmt.Errorf("prepare DAG tools: %w", err)
	}
	commands := 0
	if manifest != nil {
		commands = len(manifest.Commands)
	}
	logger.Info(ctx, "DAG tools ready", slog.Int("commands", commands))
	if !mixed {
		return EnvVars(manifest, basePath), nil
	}
	explicitConfig := *dag.Tools
	explicitConfig.Packages = explicit
	explicitManifest, err := installer.Install(ctx, &explicitConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("prepare explicit DAG tools: %w", err)
	}
	envs := EnvVars(explicitManifest, basePath)
	for _, entry := range EnvVars(manifest, basePath) {
		envs = append(envs, HarnessSkillEnvPrefix+entry)
	}
	return envs, nil
}

// ValidateDAGSupported returns an error when DAG tools are declared for an
// execution mode that cannot receive the host-local tool environment.
func ValidateDAGSupported(dag *ir.DAG) error {
	if dag == nil || dag.Tools == nil {
		return nil
	}
	if dag.Container != nil {
		return fmt.Errorf("tools are not supported with DAG-level container yet")
	}
	// Skill provisioning consumes this inferred dependency only on host-local
	// harness steps (validated by spec and runtime). Unrelated container/remote
	// steps need not use it. Explicit DAG-wide tools retain the old restriction.
	if dag.Tools.HasOnlyInferredHarnessSkills() {
		return nil
	}
	for _, step := range dag.Steps {
		if step.Container != nil {
			return fmt.Errorf("tools are not supported with step container %q yet", step.Name)
		}
		switch step.ExecutorConfig.Type {
		case "docker", "ssh", "k8s", "kubernetes":
			return fmt.Errorf("tools are not supported with executor %q on step %q yet", step.ExecutorConfig.Type, step.Name)
		}
	}
	return nil
}
