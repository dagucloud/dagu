// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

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
		if env.WorkerID != "" {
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
	parts := make([]string, 0, len(paths))
	for _, raw := range paths {
		path, err := ir.NormalizeHarnessPromptFilePath(raw)
		if err != nil {
			return "", fmt.Errorf("with.prompt_files %q: %w", raw, err)
		}
		text, err := readHarnessPromptFile(root, filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return "", fmt.Errorf("with.prompt_files %q: %w", raw, err)
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n"), nil
}

func readHarnessPromptFile(root, path string) (string, error) {
	// Reuse the protected work-file reader, including symlink and special-file
	// checks on Linux. An earlier untrusted step must not redirect this read.
	f, err := untrusted.OpenWorkFile(root, path, os.O_RDONLY, 0)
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
	data, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("not valid UTF-8 text")
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("prompt file is empty")
	}
	return string(data), nil
}
