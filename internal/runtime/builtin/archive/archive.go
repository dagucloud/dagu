// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/workpath"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

const (
	executorType = "archive"

	opExtract = "extract"
	opCreate  = "create"
	opList    = "list"
)

var (
	_ executor.Executor  = (*executorImpl)(nil)
	_ executor.ExitCoder = (*executorImpl)(nil)
)

func init() {
	executor.RegisterExecutor(executorType, newExecutor, validateStep, registry.ExecutorCapabilities{
		Command:    true,
		PathInputs: []string{"source", "destination"},
	})
}

func validateStep(step ir.Step) error {
	if step.ExecutorConfig.Type != executorType {
		return nil
	}
	// Check for command in Commands field
	var command string
	if len(step.Commands) > 0 {
		command = step.Commands[0].Command
	}
	if strings.TrimSpace(command) == "" {
		return ir.NewValidationError("command", nil, fmt.Errorf("%w: command is required", ErrConfig))
	}
	return nil
}

type executorImpl struct {
	mu       sync.Mutex
	stdout   io.Writer
	stderr   io.Writer
	cancel   context.CancelFunc
	ctx      context.Context
	exitCode int

	cfg        Config
	sourcePath string // cfg.Source under the step working directory
	destPath   string // cfg.Destination under the step working directory
	operation  string
	stepName   string
}

func newExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	cfg := defaultConfig()

	if step.ExecutorConfig.Config != nil {
		if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
			return nil, fmt.Errorf("invalid archive configuration: %w", err)
		}
	}

	// Extract command from Commands field
	var command string
	if len(step.Commands) > 0 {
		command = step.Commands[0].Command
	}
	op := strings.ToLower(strings.TrimSpace(command))
	if op == "" {
		return nil, ir.NewValidationError("command", nil, fmt.Errorf("%w: command must specify archive operation", ErrConfig))
	}

	switch op {
	case opExtract, opCreate, opList:
	default:
		return nil, fmt.Errorf("%w: unsupported archive operation %q", ErrConfig, op)
	}

	if err := validateConfig(op, &cfg); err != nil {
		return nil, err
	}
	// Filesystem access uses paths under the step working directory. cfg keeps
	// the paths as written for outputs and for the archive's root entry name.
	workDir := runtimepkg.GetEnv(ctx).WorkingDir
	destination := cfg.Destination
	if op == opExtract && destination == "" {
		destination = "."
	}

	rCtx, cancel := context.WithCancel(ctx)

	return &executorImpl{
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		cancel:     cancel,
		ctx:        rCtx,
		cfg:        cfg,
		sourcePath: workpath.Resolve(workDir, cfg.Source),
		destPath:   workpath.Resolve(workDir, destination),
		operation:  op,
		stepName:   step.Name,
	}, nil
}

func (e *executorImpl) SetStdout(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stdout = out
}

func (e *executorImpl) SetStderr(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stderr = out
}

func (e *executorImpl) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	execCtx := e.ctx
	execCancel := e.cancel
	e.mu.Unlock()
	if execCancel != nil {
		defer execCancel()
	}

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	if execCtx != nil {
		if execCtx.Err() != nil {
			runCancel()
		} else {
			stop := context.AfterFunc(execCtx, runCancel)
			defer stop()
		}
	}

	var err error
	if err = runCtx.Err(); err == nil {
		switch e.operation {
		case opExtract:
			err = e.runExtract(runCtx)
		case opCreate:
			err = e.runCreate(runCtx)
		case opList:
			err = e.runList(runCtx)
		default:
			err = fmt.Errorf("%w: unknown operation %q", ErrConfig, e.operation)
		}
	}

	e.mu.Lock()
	if err == nil {
		e.exitCode = 0
	} else {
		e.exitCode = e.exitCodeFor(err)
	}
	e.mu.Unlock()

	return err
}

func (e *executorImpl) Kill(_ os.Signal) error {
	e.mu.Lock()
	cancel := e.cancel
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (e *executorImpl) ExitCode() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exitCode
}

func (e *executorImpl) exitCodeFor(err error) int {
	switch {
	case errors.Is(err, context.Canceled):
		return 14
	case errors.Is(err, ErrConfig):
		return 2
	case errors.Is(err, ErrSourceNotFound):
		return 3
	case errors.Is(err, ErrDestination):
		return 4
	case errors.Is(err, ErrFormatDetection):
		return 5
	case errors.Is(err, ErrExtract):
		return 6
	case errors.Is(err, ErrCreate):
		return 7
	case errors.Is(err, ErrCompress):
		return 8
	case errors.Is(err, ErrDecompress):
		return 9
	case errors.Is(err, ErrPermission):
		return 10
	case errors.Is(err, ErrDiskSpace):
		return 11
	case errors.Is(err, ErrCorrupted):
		return 12
	case errors.Is(err, ErrPassword):
		return 13
	default:
		return 1
	}
}

// resultWriter marshals v into JSON and writes with a trailing newline.
func (e *executorImpl) resultWriter(v any) error {
	return encodeJSON(e.stdout, v)
}

func (e *executorImpl) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(e.stderr, "archive step warning: %s\n", msg)
}

func (e *executorImpl) ensureDir(path string) error {
	if e.cfg.DryRun {
		return nil
	}
	if err := os.MkdirAll(path, 0o755); err != nil { //nolint:gosec // a directory for the step's output keeps the usual mode
		if os.IsPermission(err) {
			return fmt.Errorf("%w: %w", ErrPermission, err)
		}
		return fmt.Errorf("%w: %w", ErrDestination, err)
	}
	return nil
}

func (e *executorImpl) secureJoin(base, rel string) (string, error) {
	if rel == "" {
		return "", nil
	}
	if rel == "." {
		return base, nil
	}
	target := filepath.Join(base, rel)
	if !pathWithin(base, target) {
		return "", fmt.Errorf("%w: target %q escapes destination", ErrCorrupted, rel)
	}
	return target, nil
}

func sanitizeArchivePath(name string, strip int, preserve bool) (string, error) {
	if name == "" {
		return "", nil
	}
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("%w: target %q escapes destination", ErrCorrupted, name)
	}
	clean := path.Clean(filepath.ToSlash(name))
	if clean == "" || clean == "." {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: target %q escapes destination", ErrCorrupted, name)
	}
	parts := strings.Split(clean, "/")
	if strip > 0 {
		if strip >= len(parts) {
			return "", nil
		}
		parts = parts[strip:]
	}
	if !preserve {
		return parts[len(parts)-1], nil
	}
	return filepath.Join(parts...), nil
}

// matchesFilters returns true if path matches include/exclude sets.
func matchesFilters(path string, include, exclude []string) bool {
	if len(include) > 0 {
		matched := false
		for _, pattern := range include {
			if globMatch(pattern, path) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	for _, pattern := range exclude {
		if globMatch(pattern, path) {
			return false
		}
	}
	return true
}

func pathWithin(base, target string) bool {
	baseClean := filepath.Clean(base)
	targetClean := filepath.Clean(target)

	rel, err := filepath.Rel(baseClean, targetClean)
	if err != nil {
		return false
	}
	if rel == "." || rel == "" {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}

	if runtime.GOOS == "windows" {
		baseClean = strings.ToLower(baseClean)
		targetClean = strings.ToLower(targetClean)
	}

	if !strings.HasSuffix(baseClean, string(os.PathSeparator)) {
		baseClean += string(os.PathSeparator)
	}
	if !strings.HasSuffix(targetClean, string(os.PathSeparator)) {
		targetClean += string(os.PathSeparator)
	}

	return strings.HasPrefix(targetClean, baseClean)
}
