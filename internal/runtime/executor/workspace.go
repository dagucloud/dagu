// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

type workspaceSeedKey struct{}

// ErrDAGWorkspaceSourceUnavailable indicates that the current host cannot
// resolve a dependency-bearing DAG's source workspace.
var ErrDAGWorkspaceSourceUnavailable = errors.New("DAG file dependencies require a local source workspace")

// WithWorkspaceSeed carries an immutable workspace through inline child workflows.
func WithWorkspaceSeed(ctx context.Context, seed WorkspaceSeed) context.Context {
	return context.WithValue(ctx, workspaceSeedKey{}, seed)
}

// WithoutWorkspaceSeed shadows an inherited seed at a new run boundary.
func WithoutWorkspaceSeed(ctx context.Context) context.Context {
	return context.WithValue(ctx, workspaceSeedKey{}, struct{}{})
}

func workspaceSeedFromContext(ctx context.Context) (WorkspaceSeed, bool) {
	seed, ok := ctx.Value(workspaceSeedKey{}).(WorkspaceSeed)
	return seed, ok
}

// WorkspaceDAGPath returns the authored definition's relative path in the
// materialized run workspace, when an immutable workspace was supplied.
func WorkspaceDAGPath(ctx context.Context) (string, bool) {
	seed, ok := workspaceSeedFromContext(ctx)
	return seed.Descriptor.DAGPath, ok
}

// PrepareDAGWorkspace snapshots the files declared by a DAG.
func PrepareDAGWorkspace(ctx context.Context, dag *ir.DAG) (*WorkspaceSeed, error) {
	return prepareDAGWorkspace(ctx, dag, true)
}

// PrepareLocalDAGWorkspace snapshots local file dependencies without requiring
// the authored DAG to be inside the dependency root. Local prompts still read
// from the authored DAG directory.
func PrepareLocalDAGWorkspace(ctx context.Context, dag *ir.DAG) (*WorkspaceSeed, error) {
	return prepareDAGWorkspace(ctx, dag, false)
}

func prepareDAGWorkspace(ctx context.Context, dag *ir.DAG, distributed bool) (*WorkspaceSeed, error) {
	root, opts, err := dagWorkspacePackOptions(ctx, dag, distributed)
	if err != nil || opts == nil {
		return nil, err
	}
	descriptor, archive, err := workspacebundle.PackDirectory(root, *opts)
	if err != nil {
		return nil, fmt.Errorf("prepare DAG file dependencies: %w", err)
	}
	return &WorkspaceSeed{Descriptor: *descriptor, Archive: archive}, nil
}

// PrepareDAGWorkspaceFile snapshots declared files into a staged archive under bundleDir.
func PrepareDAGWorkspaceFile(ctx context.Context, dag *ir.DAG, bundleDir string) (*workspacebundle.Descriptor, string, error) {
	root, opts, err := dagWorkspacePackOptions(ctx, dag, true)
	if err != nil || opts == nil {
		return nil, "", err
	}
	if strings.TrimSpace(bundleDir) == "" {
		return nil, "", fmt.Errorf("workspace bundle directory is not configured")
	}
	descriptor, archivePath, err := workspacebundle.PackDirectoryToFile(root, filepath.Join(bundleDir, "staging"), *opts)
	if err != nil {
		return nil, "", fmt.Errorf("prepare DAG file dependencies: %w", err)
	}
	return descriptor, archivePath, nil
}

func dagWorkspacePackOptions(ctx context.Context, dag *ir.DAG, distributed bool) (string, *workspacebundle.PackOptions, error) {
	includes := dagFileDependencies(dag)
	if len(includes) == 0 {
		return "", nil, nil
	}
	if dag.YamlData == nil {
		return "", nil, fmt.Errorf("DAG file dependencies require the dispatched definition")
	}

	var sourceFile string
	if strings.TrimSpace(dag.SourceFile) != "" {
		var err error
		sourceFile, err = filepath.Abs(dag.SourceFile)
		if err != nil {
			return "", nil, fmt.Errorf("resolve DAG source file %q: %w", dag.SourceFile, err)
		}
	}
	root := dag.WorkingDir
	if strings.TrimSpace(root) == "" {
		if sourceFile == "" {
			return "", nil, ErrDAGWorkspaceSourceUnavailable
		}
		root = filepath.Dir(sourceFile)
	} else {
		var err error
		root, err = runtimeenv.ResolveWorkingDir(ctx, dag)
		if err != nil {
			return "", nil, fmt.Errorf("resolve DAG working directory %q: %w", dag.WorkingDir, err)
		}
	}
	// A distributed worker has only the dependency workspace. A local run
	// instead reads prompts from the authored source even when the bundle
	// contains a synthetic workflow path.
	if distributed && dagHasHarnessPromptFiles(dag) && (sourceFile == "" || !workspacebundle.IsPathWithin(root, sourceFile)) {
		return "", nil, fmt.Errorf("with.prompt_files: authored DAG must be inside the file dependency workspace")
	}
	dagPath, err := workspaceDAGPath(root, sourceFile)
	if err != nil {
		return "", nil, err
	}
	schemas, err := paramsSchemaIncludes(dag.YamlData, root, sourceFile, dagPath, distributed)
	if err != nil {
		return "", nil, err
	}
	includes = append(includes, schemas...)
	return root, &workspacebundle.PackOptions{
		DAGPath:  dagPath,
		DAGData:  dag.YamlData,
		Includes: includes,
	}, nil
}

func workspaceDAGPath(root, sourceFile string) (string, error) {
	if sourceFile != "" && workspacebundle.IsPathWithin(root, sourceFile) {
		rel, err := filepath.Rel(root, sourceFile)
		if err != nil {
			return "", fmt.Errorf("resolve workspace DAG path: %w", err)
		}
		normalized, err := workspacebundle.NormalizeRelativePath(rel)
		if err != nil {
			return "", fmt.Errorf("normalize workspace DAG path: %w", err)
		}
		return normalized, nil
	}

	for suffix := 0; ; suffix++ {
		name := ".dagu-workflow.yaml"
		if suffix > 0 {
			name = fmt.Sprintf(".dagu-workflow-%d.yaml", suffix)
		}
		_, err := os.Lstat(filepath.Join(root, name))
		if os.IsNotExist(err) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("inspect workspace DAG path %q: %w", name, err)
		}
	}
}

// HasDAGFileDependencies reports whether a DAG or any inline child declares
// files that must be included in its execution workspace.
func HasDAGFileDependencies(dag *ir.DAG) bool {
	return len(dagFileDependencies(dag)) > 0
}

func dagFileDependencies(dag *ir.DAG) []string {
	var dependencies []string
	walkDAGFileSteps(dag, func(step *ir.Step) {
		dependencies = append(dependencies, step.Dependencies...)
	})
	return dependencies
}

// paramsSchemaIncludes returns the paths below root of the files that the
// documents of definition name as the schema of their params. A worker loads the
// definition from dagPath in the workspace and looks for a relative schema next
// to it. A distributed run whose schema lies next to sourceFile but not in the
// workspace gets an error, since its worker cannot find the schema.
func paramsSchemaIncludes(definition []byte, root, sourceFile, dagPath string, distributed bool) ([]string, error) {
	docs, err := spec.Documents(definition)
	if err != nil {
		return nil, fmt.Errorf("read the params schema of the DAG: %w", err)
	}
	var includes []string
	for _, doc := range docs {
		ref := paramsSchemaRef(doc)
		if ref == "" || filepath.IsAbs(ref) {
			continue
		}
		include := path.Join(path.Dir(dagPath), filepath.ToSlash(ref))
		packed, err := os.Lstat(filepath.Join(root, filepath.FromSlash(include)))
		inWorkspace := err == nil && packed.Mode().IsRegular() && filepath.IsLocal(filepath.FromSlash(include))

		// The load reads the schema from the working directory first.
		if workingDir, _ := doc["working_dir"].(string); strings.TrimSpace(workingDir) != "" {
			if info, err := statSchema(workingDir, ref); err == nil {
				if inWorkspace && os.SameFile(info, packed) {
					includes = append(includes, include)
				}
				continue
			}
		}
		if sourceFile == "" {
			continue
		}
		info, err := statSchema(filepath.Dir(sourceFile), ref)
		switch {
		case err != nil:
		case inWorkspace && os.SameFile(info, packed):
			includes = append(includes, include)
		case distributed:
			return nil, fmt.Errorf("params.schema %q: the schema must be a regular file inside the file dependency workspace %s; move it there, or set working_dir to a folder that holds it and the DAG file", ref, root)
		}
	}
	return includes, nil
}

func statSchema(dir, ref string) (os.FileInfo, error) {
	file, err := fileutil.ResolvePath(filepath.Join(dir, ref))
	if err != nil {
		return nil, err
	}
	return os.Stat(file)
}

// paramsSchemaRef returns the path or the URL that doc names as the schema of
// its params, or "" when it names none. Params with other keys than schema and
// values, or a schema that is a plain word without values, are ordinary params.
func paramsSchemaRef(doc map[string]any) string {
	params, _ := doc["params"].(map[string]any)
	ref, _ := params["schema"].(string)
	ref = strings.TrimSpace(ref)
	_, hasValues := params["values"]
	if hasValues {
		if len(params) > 2 {
			return ""
		}
		return ref
	}
	if len(params) > 1 || !strings.ContainsAny(ref, `/\.`) {
		return ""
	}
	return ref
}

func dagHasHarnessPromptFiles(dag *ir.DAG) bool {
	found := false
	walkDAGFileSteps(dag, func(step *ir.Step) {
		found = found || len(step.HarnessPromptFiles) > 0
	})
	return found
}

func walkDAGFileSteps(dag *ir.DAG, visit func(*ir.Step)) {
	if dag == nil {
		return
	}
	var collect func(*ir.Step)
	collect = func(step *ir.Step) {
		if step == nil {
			return
		}
		visit(step)
		if step.Foreach != nil {
			for i := range step.Foreach.Steps {
				collect(&step.Foreach.Steps[i])
			}
		}
	}
	for i := range dag.Steps {
		collect(&dag.Steps[i])
	}
	for _, handler := range []*ir.Step{
		dag.HandlerOn.Init,
		dag.HandlerOn.Failure,
		dag.HandlerOn.Success,
		dag.HandlerOn.Abort,
		dag.HandlerOn.Exit,
		dag.HandlerOn.Wait,
	} {
		collect(handler)
	}
	for _, localDAG := range dag.LocalDAGs {
		walkDAGFileSteps(localDAG, visit)
	}
}
