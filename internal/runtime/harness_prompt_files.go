// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// maxHarnessPromptBytes bounds the combined raw file contents and separators.
const maxHarnessPromptBytes int64 = 4 << 20

// loadHarnessPromptFiles reads prompt text before normal command evaluation.
// No provider sees the paths themselves.
func loadHarnessPromptFiles(ctx context.Context, paths []string) (string, error) {
	env := GetEnv(ctx)
	var root, dir string
	if dagPath, ok := executor.WorkspaceDAGPath(ctx); ok {
		if env.RunWorkDir == "" || dagPath == "" {
			return "", fmt.Errorf("with.prompt_files: materialized DAG workspace is unavailable")
		}
		root = env.RunWorkDir
		dir = filepath.Join(root, filepath.Dir(filepath.FromSlash(dagPath)))
	} else {
		// A worker must not attempt to open a coordinator's source path.
		if !isLocalWorkerID(env.WorkerID) {
			return "", fmt.Errorf("with.prompt_files: distributed execution requires file dependencies")
		}
		if env.DAG == nil || env.DAG.SourceFile == "" {
			return "", fmt.Errorf("with.prompt_files: authored DAG source directory is unavailable")
		}
		dir = filepath.Dir(env.DAG.SourceFile)
		root = dir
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
		text, err := readHarnessPromptFile(root, filepath.Join(dir, filepath.FromSlash(path)), remaining)
		if err != nil {
			return "", fmt.Errorf("with.prompt_files %q: %w", raw, err)
		}
		remaining -= int64(len(text))
		prompt.WriteString(text)
	}
	return prompt.String(), nil
}

func readHarnessPromptFile(root, path string, remaining int64) (string, error) {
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

// validateHarnessPromptDependencies checks references against the runtime
// predecessor scope. External files are deliberately not read at plan time,
// so references inside them cannot create inferred graph edges.
func validateHarnessPromptDependencies(env Env, field cmnvalue.Field, prompt string) error {
	check := func(id string) error {
		if _, ok := env.StepMap[id]; !ok {
			return fmt.Errorf("with.prompt_files: step %q is not an available predecessor; declare depends on that step", id)
		}
		return nil
	}
	for _, ref := range field.StepOutputReferences(prompt) {
		if err := check(ref.StepName); err != nil {
			return err
		}
	}
	// Legacy dotted references can also name JSON environment values, so
	// only treat them as step references when the ID belongs to this DAG.
	var checkSteps func([]ir.Step) error
	checkSteps = func(steps []ir.Step) error {
		for _, step := range steps {
			if step.ID != "" && field.HasStepRuntimeOutputReference(prompt, step.ID) {
				if ir.IsPotentiallyReusableBuildStep(env.DAG, step) {
					return fmt.Errorf("with.prompt_files: runtime outputs from reusable build step %s are unavailable on reuse; use ${steps.%s.outputs.<name>}", step.Name, step.ID)
				}
				if err := check(step.ID); err != nil {
					return err
				}
			}
			if step.Foreach != nil {
				if err := checkSteps(step.Foreach.Steps); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if env.DAG != nil {
		return checkSteps(env.DAG.Steps)
	}
	return nil
}
