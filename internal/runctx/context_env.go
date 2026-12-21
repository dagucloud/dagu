// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"context"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// buildManagedDAGRunEnvs returns the environment variables Dagu generates for a
// dag-run. Keys whose value is unavailable are omitted rather than set empty.
func buildManagedDAGRunEnvs(
	ctx context.Context,
	dag *ir.DAG,
	dagRunID string,
	logFile string,
	options *contextOptions,
) map[string]string {
	envs := map[string]string{
		runenv.EnvKeyDAGRunLogFile: logFile,
		runenv.EnvKeyDAGRunID:      dagRunID,
		runenv.EnvKeyDAGName:       dag.Name,
	}
	if wikiDir := dagWikiDir(ctx, dag, options.wikiDir); wikiDir != "" {
		envs[runenv.EnvKeyDAGWikiDir] = wikiDir
		envs[runenv.EnvKeyDAGDocsDir] = wikiDir
	}
	if options.workDir != "" {
		envs[runenv.EnvKeyDAGRunWorkDir] = options.workDir
	}
	if options.artifactDir != "" {
		envs[runenv.EnvKeyDAGRunArtifactsDir] = options.artifactDir
	}
	if options.Namespace != "" {
		envs[runenv.EnvKeyNamespace] = options.Namespace
		envs[runenv.EnvKeyProject] = options.Namespace
	}
	if options.A2AContextID != "" {
		envs[runenv.EnvKeyA2AContextID] = options.A2AContextID
	}
	paramsJSON := dag.ParamsJSON
	if options.paramsJSON != nil {
		paramsJSON = *options.paramsJSON
	}
	if paramsJSON != "" {
		envs[runenv.EnvKeyDAGParamsJSON] = paramsJSON
		envs[runenv.EnvKeyDAGParamsJSONCompat] = paramsJSON
	}
	return envs
}

// dagWikiDir returns the Wiki directory for the DAG in namespaceWikiDir, the
// wiki directory of the run's namespace when set, or else under the
// configured Wiki root. It is empty when neither is set.
func dagWikiDir(ctx context.Context, dag *ir.DAG, namespaceWikiDir string) string {
	dir := namespaceWikiDir
	if dir == "" {
		cfg := config.GetConfig(ctx)
		if cfg.Paths.WikiDir == "" {
			return ""
		}
		dir = cfg.Paths.WikiDir
		if workspaceName, ok := workspace.WorkspaceNameFromLabels(dag.Labels); ok {
			dir = filepath.Join(dir, fileutil.ExistingName(dir, fileutil.EscapeName(workspaceName), workspaceName))
		}
	}
	return filepath.Join(dir, fileutil.ExistingName(dir, fileutil.EscapeName(dag.Name), dag.Name))
}
