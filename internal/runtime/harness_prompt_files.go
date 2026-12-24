// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// maxHarnessPromptBytes bounds the combined raw file contents and separators.
const maxHarnessPromptBytes int64 = 4 << 20

// loadHarnessPromptFiles reads prompt text before normal command evaluation.
// No provider sees the paths themselves. The files of a sandboxed step, for
// which folders is set, also follow the rule of folders.
func loadHarnessPromptFiles(ctx context.Context, paths []string, folders *sandbox.Folders) (string, error) {
	env := GetEnv(ctx)
	var root, dir string
	if isLocalWorkerID(env.WorkerID) {
		// Local dependencies may have been packed from a separate working
		// directory. Its synthetic DAG path is not a prompt-file location.
		if env.DAG == nil || env.DAG.SourceFile == "" {
			return "", fmt.Errorf("with.prompt_files: authored DAG source directory is unavailable")
		}
		dir = filepath.Dir(env.DAG.SourceFile)
		root = dir
	} else {
		// A worker must not attempt to open a coordinator's source path.
		dagPath, ok := executor.WorkspaceDAGPath(ctx)
		if !ok {
			return "", fmt.Errorf("with.prompt_files: distributed execution requires file dependencies")
		}
		if env.RunWorkDir == "" || dagPath == "" {
			return "", fmt.Errorf("with.prompt_files: materialized DAG workspace is unavailable")
		}
		root = env.RunWorkDir
		dir = filepath.Join(root, filepath.Dir(filepath.FromSlash(dagPath)))
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("with.prompt_files: resolve workspace: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("with.prompt_files: resolve DAG directory: %w", err)
	}
	var prompt strings.Builder
	remaining := maxHarnessPromptBytes
	for i, raw := range paths {
		if i > 0 {
			remaining -= 2
			if remaining <= 0 {
				return "", fmt.Errorf("with.prompt_files %q: combined prompt exceeds %d bytes", raw, maxHarnessPromptBytes)
			}
			prompt.WriteString("\n\n")
		}
		path, err := ir.NormalizeHarnessPromptFilePath(raw)
		if err != nil {
			return "", fmt.Errorf("with.prompt_files %q: %w", raw, err)
		}
		text, err := readHarnessPromptFile(root, filepath.Join(dir, filepath.FromSlash(path)), remaining, folders)
		if err != nil {
			return "", fmt.Errorf("with.prompt_files %q: %w", raw, err)
		}
		remaining -= int64(len(text))
		prompt.WriteString(text)
	}
	return prompt.String(), nil
}

func readHarnessPromptFile(root, path string, remaining int64, folders *sandbox.Folders) (string, error) {
	if remaining <= 0 {
		return "", fmt.Errorf("combined prompt exceeds %d bytes", maxHarnessPromptBytes)
	}
	// On Unix the open is nonblocking, so a FIFO cannot hang setup before
	// the descriptor-based regular-file check. Opens are confined to root.
	f, err := openHarnessPromptFile(root, path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	if folders != nil {
		if err := checkSandboxedPromptFile(info, path, *folders); err != nil {
			return "", err
		}
	}
	if info.Size() > remaining {
		return "", fmt.Errorf("combined prompt exceeds %d bytes", maxHarnessPromptBytes)
	}
	// Stat is only a fast rejection; a file may grow during the read.
	data, err := io.ReadAll(io.LimitReader(f, remaining+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > remaining {
		return "", fmt.Errorf("combined prompt exceeds %d bytes", maxHarnessPromptBytes)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("not valid UTF-8 text")
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("prompt file is empty")
	}
	return string(data), nil
}

// checkSandboxedPromptFile checks that path, whose file in the folder of the
// DAG info describes, leads to that file under the rule of folders too
// (Spec 117, "Files"). A program of a sandbox can put a symbolic link in a
// folder that Dagu shared with it, such as one to the .env of the project,
// which the open in the folder of the DAG follows.
func checkSandboxedPromptFile(info os.FileInfo, path string, folders sandbox.Folders) error {
	f, err := folders.OpenRegularFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	checked, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, checked) {
		return errors.New("the file changed while Dagu opened it")
	}
	return nil
}

// validateHarnessPromptDependencies checks references against the runtime
// predecessor scope. External files are deliberately not read at plan time,
// so references inside them cannot create inferred graph edges.
func validateHarnessPromptDependencies(ctx context.Context, env Env, field cmnvalue.Field, prompt string) error {
	check := func(id string) error {
		if _, ok := env.StepMap[id]; !ok {
			return fmt.Errorf("with.prompt_files: step %q is not an available predecessor; declare depends on that step", id)
		}
		return nil
	}
	refs := field.StepDependencyReferences(prompt)
	if len(refs) == 0 {
		return nil
	}
	// Legacy dotted references may resolve a JSON environment value instead
	// of a step property. Consider only declarations in the current plan
	// and enclosing foreach plans, not unrelated foreach bodies.
	producers := env.promptProducerSteps
	if producers == nil && env.DAG != nil {
		producers = make(map[string]ir.Step, len(env.DAG.Steps))
		for _, step := range env.DAG.Steps {
			if step.ID != "" {
				producers[step.ID] = step
			}
		}
	}
	resolver := resolverWithoutNotices(env)
	for _, ref := range refs {
		id := ref.StepName
		if ref.RuntimePath == "" {
			if err := check(id); err != nil {
				return err
			}
			continue
		}
		step, visible := producers[id]
		if !visible {
			continue
		}
		if _, ok := env.StepMap[id]; !ok {
			if !resolver.ResolvesLegacyStepReference(ctx, field, ref) {
				return check(id)
			}
			continue
		}
		if ir.IsPotentiallyReusableBuildStep(env.DAG, step) {
			return fmt.Errorf("with.prompt_files: runtime outputs from reusable build step %s are unavailable on reuse; use ${steps.%s.outputs.<name>}", step.Name, id)
		}
	}
	return nil
}
