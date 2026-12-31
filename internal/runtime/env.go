// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// Env holds information about the DAG and the current step to execute
// including the variables (environment variables and DAG variables) that are
// available to the step.
type Env struct {
	// Embedded execution metadata from the parent DAG run.
	Context

	// Unified scope chain for environment variable lookups.
	// This scope is the source for $VAR and ${VAR} expansion.
	// Layers (highest to lowest precedence): StepEnv > Outputs > Secrets > DAGEnv > OS
	Scope *cmnvalue.EnvScope

	// The current step being executed within this environment context
	Step ir.Step

	// Maps step IDs to their execution information (stdout, stderr, exitCode)
	// allowing steps to reference outputs from other steps using expressions
	// like ${stepID.stdout} or ${stepID.exitCode} in their configurations.
	// Step references are resolved separately from environment variables.
	StepMap map[string]cmnvalue.StepInfo

	// promptProducerSteps holds declarations in the visible plan scopes,
	// including producers that have not yet become upstream of this step.
	promptProducerSteps map[string]ir.Step

	// Foreach contains the current item scope for foreach body evaluation.
	Foreach cmnvalue.Values
	// ForeachItem identifies, within the DAG run, the foreach item whose
	// body the step runs in, nested items included; empty outside a body.
	ForeachItem string
	// ForeachItemKey identifies the same item by its key, and each enclosing
	// item by its own, so that a retry finds the item's child runs even when
	// the item's position has changed. It is empty outside a body.
	ForeachItemKey string
	// subRunIteration is the push-back iteration that the child runs of the step
	// belong to, or 0 when no push-back made them start over. subRunRestarts
	// counts the retries of earlier steps since then that made them start over.
	// A step of a foreach body has those of its foreach step.
	subRunIteration int
	subRunRestarts  int
	// ForeachLane tells the item apart from the items that run beside it:
	// a foreach step runs at most max_concurrent items at a time, each in a
	// lane, and a lane runs its items one after another. It names the step
	// and the lane, after those of the enclosing loops, and is empty outside
	// a body.
	ForeachLane string
	// ForeachParentEntries holds the values a foreach body step reads from
	// its foreach step: that step's env and the output variables visible to
	// it. They are kept apart from the DAG context scope because a child run
	// inherits that scope, and these values belong to the foreach step.
	ForeachParentEntries []cmnvalue.EnvEntry
	// handlerStopped is closed once the run is stopped, for a handler and the
	// steps in its foreach, and nil for other steps. The stop ends the wait of
	// such a step for its conditions after its first round, but not the step.
	handlerStopped <-chan struct{}

	// Inputs contains final materialization paths scoped to the current step.
	Inputs cmnvalue.Values
	// Outputs contains attempt staging paths scoped to the current step.
	Outputs cmnvalue.Values

	// Identity is what the step's process needs to use the step's identities.
	// It is nil for a step without one.
	Identity *StepIdentity

	// OutputFile is the output file of the step on the host. Unlike the
	// variable DAGU_OUTPUT_FILE, the step cannot change it.
	OutputFile string
	// ProgramOutputFile is the path of the output file where the program of
	// the step runs. It is empty when the program opens OutputFile itself.
	ProgramOutputFile string

	// logMasker masks the logs of the step, or is nil when they hold nothing
	// to mask.
	logMasker *masking.Masker

	// reportedRefs records strict step-output references already warned about,
	// so one unresolved reference in a step logs once even though the command
	// text is resolved more than once. A nil map disables the deduplication.
	reportedRefs map[string]struct{}

	// Resolved absolute path for the step's working directory, determined by:
	// 1. Step's Dir field if specified (resolved to absolute path)
	// 2. Current working directory if Dir is not specified
	// This path is also set as the PWD environment variable
	WorkingDir string
}

// NewOutputTail returns a writer to out that keeps the end of the text, masked
// as the logs of the step are, for the error of the step.
func NewOutputTail(ctx context.Context, out io.Writer) *executor.TailWriter {
	env := GetEnv(ctx)
	return executor.NewTailWriterWithEncoding(out, 0, env.LogEncodingCharset, env.logMasker)
}

// AllEnvs returns all environment variables that needs to be passed to the command.
// Uses EnvScope as the source of environment variables.
func (e Env) AllEnvs() []string {
	if e.Scope == nil {
		return nil
	}
	return e.Scope.ToSlice()
}

// UserEnvsMap returns user-defined environment variables as a map,
// excluding OS environment (BaseEnv). Use this for isolated execution environments.
// Uses EnvScope as the source of environment variables.
func (e Env) UserEnvsMap() map[string]string {
	if e.Scope == nil {
		return make(map[string]string)
	}
	return e.Scope.AllUserEnvs()
}

// withInferredSkillToolEnvs prepends the Aqua bin directory without
// replacing a DAG-defined (possibly secret) PATH with the worker's base PATH.
func withInferredSkillToolEnvs(scope *cmnvalue.EnvScope, toolEnvs map[string]string) *cmnvalue.EnvScope {
	entries := maps.Clone(toolEnvs)
	workerPath := entries["PATH"]
	delete(entries, "PATH")
	scope = scope.WithEntries(entries, cmnvalue.EnvSourceDAGEnv)
	if workerPath == "" {
		return scope
	}
	bin, _, _ := strings.Cut(workerPath, string(os.PathListSeparator))
	var path cmnvalue.EnvEntry
	var ok bool
	if os.PathSeparator == '\\' {
		// Select the winning spelling first: an exact-key lookup could
		// otherwise return a lower-precedence uppercase PATH.
		for key := range scope.ToMap() {
			if strings.EqualFold(key, "PATH") {
				path, ok = scope.GetEntry(key)
				break
			}
		}
	} else {
		path, ok = scope.GetEntry("PATH")
	}
	if !ok {
		return scope.WithEntry("PATH", workerPath, cmnvalue.EnvSourceDAGEnv)
	}
	if path.Source == cmnvalue.EnvSourceSecret && path.Value != "" {
		// Keep the original value masked as well as the augmented PATH.
		label := "inferred_skill_original_path"
		secrets := scope.AllSecrets()
		for {
			if _, exists := secrets[label]; !exists {
				break
			}
			label += "_"
		}
		scope = scope.WithMaskedSecrets(map[string]string{label: path.Value})
	}
	path.Key = "PATH"
	if path.Value == "" {
		path.Value = bin
	} else {
		path.Value = bin + string(os.PathListSeparator) + path.Value
	}
	return scope.WithEnvEntries([]cmnvalue.EnvEntry{path})
}

// NewEnv creates a new Env configured for executing the provided step.
// It resolves the step's working directory and sets initial per-step environment
// variables: PWD to the resolved working directory and the DAG run step name.
func NewEnv(ctx context.Context, step ir.Step) Env {
	return newEnvWithSteps(ctx, step, nil)
}

// newEnvWithSteps is NewEnv with working_dir resolved against the outputs of
// steps, which also seed the env's StepMap.
func newEnvWithSteps(ctx context.Context, step ir.Step, steps map[string]cmnvalue.StepInfo) Env {
	rCtx := stepDAGContext(ctx, step)
	workingDir := resolveWorkingDir(ctx, step, rCtx, steps)
	return newEnv(ctx, step, rCtx, workingDir, steps)
}

// NewEnvWithError creates an Env and returns working directory resolution errors.
func NewEnvWithError(ctx context.Context, step ir.Step) (Env, error) {
	return newEnvWithStepsStrict(ctx, step, nil)
}

// newEnvWithStepsStrict is newEnvWithSteps with strict working_dir resolution.
func newEnvWithStepsStrict(ctx context.Context, step ir.Step, steps map[string]cmnvalue.StepInfo) (Env, error) {
	rCtx := stepDAGContext(ctx, step)
	workingDir, err := resolveWorkingDirStrict(ctx, step, rCtx, steps)
	if err != nil {
		return Env{}, err
	}
	return newEnv(ctx, step, rCtx, workingDir, steps), nil
}

func newEnv(ctx context.Context, step ir.Step, rCtx Context, workingDir string, steps map[string]cmnvalue.StepInfo) Env {
	// Build step-specific env vars
	stepEnvs := map[string]string{
		runenv.EnvKeyDAGRunStepName: step.Name,
		"PWD":                       workingDir,
	}

	// Build scope from DAG context + step envs.
	// The scope chain inherits from rCtx.EnvScope (filtered BaseEnv + DAG env + secrets).
	// and adds step-specific environment variables
	scope := rCtx.EnvScope
	var foreach cmnvalue.Values
	var foreachItem, foreachItemKey, foreachLane string
	var subRunIteration, subRunRestarts int
	var foreachParentEntries []cmnvalue.EnvEntry
	var handlerStopped <-chan struct{}
	if inherited, ok := lookupRunEnv(ctx, rCtx); ok {
		foreach = inherited.Foreach
		foreachItem = inherited.ForeachItem
		foreachItemKey = inherited.ForeachItemKey
		subRunIteration = inherited.subRunIteration
		subRunRestarts = inherited.subRunRestarts
		foreachLane = inherited.ForeachLane
		foreachParentEntries = inherited.ForeachParentEntries
		handlerStopped = inherited.handlerStopped
	}
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, true) // Fallback: OS layer only
	}
	// Only the trusted host-local harness step that declared skills gets
	// the inferred tool environment. Other steps keep their original PATH.
	if len(rCtx.HarnessSkillToolEnvs) > 0 && step.ExecutorConfig.Type == "harness" &&
		step.Container == nil && step.Nodes == nil {
		raw := step.ExecutorConfig.Config["skills"]
		skills, err := ir.ParseHarnessSkills(raw)
		switch {
		case !ir.IsHarnessSkillsRef(raw) && (err != nil || len(skills) == 0):
		case step.Sandboxed():
			// The installer of the skills runs on this host, and the CLI in
			// the sandbox gets none of the host's tools.
			scope = scope.WithEntries(rCtx.HarnessSkillToolEnvs, cmnvalue.EnvSourceTools)
		default:
			scope = withInferredSkillToolEnvs(scope, rCtx.HarnessSkillToolEnvs)
		}
	}
	scope = scope.WithEnvEntries(foreachParentEntries)
	scope = scope.WithEntries(stepEnvs, cmnvalue.EnvSourceStepEnv)

	env := Env{
		Context:              rCtx,
		Scope:                scope,
		Step:                 step,
		StepMap:              make(map[string]cmnvalue.StepInfo, len(steps)),
		Foreach:              foreach,
		ForeachItem:          foreachItem,
		ForeachItemKey:       foreachItemKey,
		subRunIteration:      subRunIteration,
		subRunRestarts:       subRunRestarts,
		ForeachLane:          foreachLane,
		ForeachParentEntries: foreachParentEntries,
		handlerStopped:       handlerStopped,
		WorkingDir:           workingDir,
		reportedRefs:         make(map[string]struct{}),
	}
	maps.Copy(env.StepMap, steps)
	return env
}

// setSubRunIteration makes the child runs of node those of the latest push-back
// or retry of an earlier step that made them start over.
func (e *Env) setSubRunIteration(node *Node) {
	if replaced := node.State().ReplacedSubRuns; replaced != nil {
		e.subRunIteration, e.subRunRestarts = replaced.Iteration, replaced.Restarts
	}
}

func resolveWorkingDir(ctx context.Context, step ir.Step, rCtx Context, steps map[string]cmnvalue.StepInfo) string {
	dag := rCtx.DAG

	if step.Dir != "" {
		expandedDir := expandStepDir(ctx, step.Dir, rCtx, step, steps)
		return resolveExpandedDir(ctx, expandedDir, step.Name, dag, rCtx)
	}

	if workDir := dagWorkingDir(ctx, dag, rCtx); workDir != "" {
		return workDir
	}

	return fallbackWorkingDir(ctx, step.Name)
}

func resolveWorkingDirStrict(ctx context.Context, step ir.Step, rCtx Context, steps map[string]cmnvalue.StepInfo) (string, error) {
	dag := rCtx.DAG

	if step.Dir != "" {
		expandedDir, err := expandStepDirStrict(ctx, step.Dir, rCtx, step, steps)
		if err != nil {
			return "", err
		}
		return resolveExpandedDirStrict(ctx, expandedDir, step.Name, dag, rCtx)
	}

	workDir, err := dagWorkingDirStrict(ctx, dag, rCtx)
	if err != nil {
		return "", err
	}
	if workDir != "" {
		return workDir, nil
	}

	return fallbackWorkingDir(ctx, step.Name), nil
}

// StepWorkingDir returns the working directory of step from the values that
// the run has before its first step.
func StepWorkingDir(ctx context.Context, step ir.Step) (string, error) {
	return resolveWorkingDirStrict(ctx, step, stepDAGContext(ctx, step), nil)
}

type dagValueResolutionScope struct {
	consts            cmnvalue.Values
	params            cmnvalue.Values
	paramsJSON        string
	paramDeclarations cmnvalue.Values
	dateNames         cmnvalue.Values
}

func newDAGValueResolutionScope(dag *ir.DAG) dagValueResolutionScope {
	if dag != nil {
		return dagValueResolutionScope{
			consts:            cmnvalue.Values(dag.Consts),
			params:            dag.ParamValues(),
			paramsJSON:        dag.ParamsJSON,
			paramDeclarations: dag.ParamDeclarations(),
			dateNames:         dag.DateNames(),
		}
	}
	return dagValueResolutionScope{}
}

// staticScope returns the declarations the DAG's references are checked
// against.
func (s dagValueResolutionScope) staticScope() cmnvalue.StaticScope {
	return cmnvalue.StaticScope{Consts: s.consts, Params: s.paramDeclarations, Dates: s.dateNames}
}

func expandRuntimeValue(ctx context.Context, raw string, rCtx Context, dag *ir.DAG, scope *cmnvalue.EnvScope, step ir.Step, field cmnvalue.Field, steps map[string]cmnvalue.StepInfo) (string, error) {
	dagScope := newDAGValueResolutionScope(dag)
	if rCtx.DAG == nil {
		rCtx.DAG = dag
	}
	var foreach cmnvalue.Values
	if inherited, ok := lookupRunEnv(ctx, rCtx); ok {
		foreach = inherited.Foreach
	}
	resolver := cmnvalue.NewResolver(
		dagScope.staticScope(),
		cmnvalue.RuntimeScope{
			Consts:         dagScope.consts,
			Params:         dagScope.params,
			ParamsJSON:     dagScope.paramsJSON,
			Env:            scope,
			Steps:          steps,
			Foreach:        foreach,
			BuiltinContext: builtinContextFromDAGContext(rCtx, scope, step),
			Dates:          rCtx.Dates,
			Node:           rCtx.Node,
		},
	)
	return resolver.String(ctx, raw, field)
}

// expandStepDir expands value references and environment variables in step.Dir.
func expandStepDir(ctx context.Context, dir string, rCtx Context, step ir.Step, steps map[string]cmnvalue.StepInfo) string {
	dag := rCtx.DAG
	expanded, err := expandRuntimeValue(ctx, dir, rCtx, dag, rCtx.EnvScope, step, cmnvalue.StepDirField("working_dir"), steps)
	if err != nil {
		logger.Warn(ctx, "Failed to evaluate step working directory",
			tag.Dir(dir),
			tag.Error(err),
		)
		expanded = dir
	}
	return expandStepDirEnvOnly(expanded, dag)
}

func expandStepDirStrict(ctx context.Context, dir string, rCtx Context, step ir.Step, steps map[string]cmnvalue.StepInfo) (string, error) {
	dag := rCtx.DAG
	expanded, err := expandRuntimeValue(ctx, dir, rCtx, dag, rCtx.EnvScope, step, cmnvalue.StepDirField("working_dir"), steps)
	if err != nil {
		return "", fmt.Errorf("failed to evaluate step working directory %q: %w", dir, err)
	}
	return expandStepDirEnvOnly(expanded, dag), nil
}

func expandStepDirEnvOnly(dir string, dag *ir.DAG) string {
	scope := cmnvalue.NewEnvScope(nil, true)
	if dag != nil {
		for _, env := range dag.Env {
			if k, v, ok := strings.Cut(env, "="); ok {
				scope = scope.WithEntry(k, v, cmnvalue.EnvSourceDAGEnv)
			}
		}
	}
	return scope.ExpandPath(dir)
}

// resolveExpandedDir resolves an expanded directory path to an absolute path.
func resolveExpandedDir(ctx context.Context, expandedDir, stepName string, dag *ir.DAG, rCtx Context) string {
	if filepath.IsAbs(expandedDir) || strings.HasPrefix(expandedDir, "~") {
		dir, err := cmnvalue.ResolvePath(expandedDir)
		if err != nil {
			logger.Warn(ctx, "Failed to resolve working directory for step",
				tag.Step(stepName),
				tag.Dir(expandedDir),
				tag.Error(err),
			)
			return expandedDir
		}
		return dir
	}

	if workDir := dagWorkingDir(ctx, dag, rCtx); workDir != "" {
		return filepath.Clean(filepath.Join(workDir, expandedDir))
	}

	logger.Warn(ctx, "Failed to resolve working directory for step",
		tag.Step(stepName),
		tag.Dir(expandedDir),
	)
	return expandedDir
}

func resolveExpandedDirStrict(ctx context.Context, expandedDir, stepName string, dag *ir.DAG, rCtx Context) (string, error) {
	if filepath.IsAbs(expandedDir) || strings.HasPrefix(expandedDir, "~") {
		dir, err := cmnvalue.ResolvePath(expandedDir)
		if err != nil {
			return "", fmt.Errorf("failed to resolve working directory for step %q: %w", stepName, err)
		}
		return dir, nil
	}

	workDir, err := dagWorkingDirStrict(ctx, dag, rCtx)
	if err != nil {
		return "", err
	}
	if workDir != "" {
		return filepath.Clean(filepath.Join(workDir, expandedDir)), nil
	}

	return expandedDir, nil
}

func dagWorkingDir(ctx context.Context, dag *ir.DAG, rCtx Context) string {
	if dag != nil && dag.WorkingDirExplicit && dag.WorkingDir != "" {
		return expandDAGWorkingDir(ctx, dag.WorkingDir, rCtx)
	}
	if workDir := dagRunWorkDir(rCtx); workDir != "" {
		return workDir
	}
	if dag != nil && dag.WorkingDir != "" {
		return expandDAGWorkingDir(ctx, dag.WorkingDir, rCtx)
	}
	return ""
}

func dagWorkingDirStrict(ctx context.Context, dag *ir.DAG, rCtx Context) (string, error) {
	if dag != nil && dag.WorkingDirExplicit && dag.WorkingDir != "" {
		return expandDAGWorkingDirStrict(ctx, dag.WorkingDir, rCtx)
	}
	if workDir := dagRunWorkDir(rCtx); workDir != "" {
		return workDir, nil
	}
	if dag != nil && dag.WorkingDir != "" {
		return expandDAGWorkingDirStrict(ctx, dag.WorkingDir, rCtx)
	}
	return "", nil
}

func dagRunWorkDir(rCtx Context) string {
	if rCtx.EnvScope == nil {
		return ""
	}
	workDir, ok := rCtx.EnvScope.Get(runenv.EnvKeyDAGRunWorkDir)
	if !ok {
		return ""
	}
	return strings.TrimSpace(workDir)
}

func expandDAGWorkingDir(ctx context.Context, workingDir string, rCtx Context) string {
	wd, err := expandRuntimeValue(ctx, workingDir, rCtx, rCtx.DAG, rCtx.EnvScope, ir.Step{}, cmnvalue.DAGWorkingDirField("working_dir"), nil)
	if err != nil {
		logger.Warn(ctx, "Failed to evaluate working directory",
			tag.Dir(workingDir),
			tag.Error(err),
		)
		wd = workingDir
	}
	wd = expandDAGWorkingDirEnvOnly(wd, rCtx.EnvScope)
	if strings.HasPrefix(wd, "~") {
		resolved, err := cmnvalue.ResolvePath(wd)
		if err != nil {
			logger.Warn(ctx, "Failed to resolve working directory",
				tag.Dir(wd),
				tag.Error(err),
			)
		} else {
			wd = resolved
		}
	}
	return wd
}

func expandDAGWorkingDirStrict(ctx context.Context, workingDir string, rCtx Context) (string, error) {
	wd, err := expandRuntimeValue(ctx, workingDir, rCtx, rCtx.DAG, rCtx.EnvScope, ir.Step{}, cmnvalue.DAGWorkingDirField("working_dir"), nil)
	if err != nil {
		return "", fmt.Errorf("failed to evaluate working directory %q: %w", workingDir, err)
	}
	wd = expandDAGWorkingDirEnvOnly(wd, rCtx.EnvScope)
	if strings.HasPrefix(wd, "~") {
		resolved, err := cmnvalue.ResolvePath(wd)
		if err != nil {
			return "", fmt.Errorf("failed to resolve working directory %q: %w", wd, err)
		}
		wd = resolved
	}
	return wd, nil
}

// ResolveDAGWorkingDir resolves a DAG-level working directory for the run
// context in ctx: value references and environment variables first, then ~.
func ResolveDAGWorkingDir(ctx context.Context, dag *ir.DAG) (string, error) {
	if dag == nil || dag.WorkingDir == "" {
		return "", nil
	}
	rCtx := GetDAGContext(ctx)
	if rCtx.DAG == nil {
		rCtx.DAG = dag
	}
	return expandDAGWorkingDirStrict(ctx, dag.WorkingDir, rCtx)
}

func expandDAGWorkingDirEnvOnly(workingDir string, scope *cmnvalue.EnvScope) string {
	if scope != nil {
		return scope.ExpandPath(workingDir)
	}
	return cmnvalue.NewEnvScope(nil, true).ExpandPath(workingDir)
}

// fallbackWorkingDir returns a fallback working directory when none is specified.
func fallbackWorkingDir(ctx context.Context, stepName string) string {
	logger.Warn(ctx, "Failed to resolve working directory for step",
		tag.Step(stepName),
	)

	wd, err := os.Getwd()
	if err == nil {
		return wd
	}
	logger.Error(ctx, "Failed to get current working directory", tag.Error(err))

	dir, err := os.UserHomeDir()
	if err != nil {
		logger.Error(ctx, "Failed to get user home directory", tag.Error(err))
	}
	return dir
}

// Shell returns the shell command to use for this execution context.
func (e Env) Shell(ctx context.Context) []string {
	shell, err := e.ResolveShell(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to evaluate shell", tag.Error(err))
		return nil
	}
	return shell
}

// ResolveShell returns the shell command to use for this execution context.
func (e Env) ResolveShell(ctx context.Context) ([]string, error) {
	var dagShell string
	if e.DAG != nil {
		dagShell = e.DAG.Shell
	}
	return e.resolveShell(ctx, dagShell, defaultShell)
}

// SandboxDefaultShell is the shell of a sandboxed step that chooses none
// (Spec 117, "Environment and User").
const SandboxDefaultShell = "/bin/sh"

// SandboxShell returns the shell command of a sandboxed step. The default
// shell of the host does not apply in a sandbox.
func (e Env) SandboxShell(ctx context.Context) ([]string, error) {
	var dagShell string
	switch {
	case e.DAG == nil:
	case e.DAG.ShellDefaulted:
		dagShell = SandboxDefaultShell
	default:
		dagShell = e.DAG.Shell
	}
	return e.resolveShell(ctx, dagShell, func(context.Context) []string { return []string{SandboxDefaultShell} })
}

// resolveShell returns the shell command of the step, with dagShell as the
// shell of the DAG, or the one of fallback when neither the step nor the DAG
// has one.
func (e Env) resolveShell(ctx context.Context, dagShell string, fallback func(context.Context) []string) ([]string, error) {
	// Shell precedence: Step shell -> DAG shell -> fallback
	if e.Step.Shell != "" {
		shell, err := evalShellWithScope(ctx, e.DAG, e.Scope, e.Step.Shell, e.Step.ShellArgs, cmnvalue.StepShellField)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate step shell %q: %w", e.Step.Shell, err)
		}
		return shell, nil
	}

	if e.Step.ShellArgs != nil {
		if dagShell != "" {
			shell, err := evalShellInvocationWithScope(ctx, e.DAG, e.Scope, dagShell, e.Step.ShellArgs, cmnvalue.DAGShellField, cmnvalue.StepShellField)
			if err != nil {
				return nil, fmt.Errorf("failed to evaluate inherited DAG shell with step shell args: %w", err)
			}
			return shell, nil
		}

		shell, err := evalShellArgsWithScope(ctx, e.DAG, e.Scope, fallback(ctx), e.Step.ShellArgs, cmnvalue.StepShellField)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate step shell arguments: %w", err)
		}
		return shell, nil
	}

	if dagShell != "" {
		shell, err := evalShellWithScope(ctx, e.DAG, e.Scope, dagShell, e.DAG.ShellArgs, cmnvalue.DAGShellField)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate DAG shell %q: %w", dagShell, err)
		}
		return shell, nil
	}

	return fallback(ctx), nil
}

// DAGShell returns the evaluated shell command for DAG-level operations.
// This is used for preconditions and other operations that run before any steps.
// Unlike Env.Shell(), this doesn't require a step context.
func DAGShell(ctx context.Context) []string {
	shell, err := ResolveDAGShell(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to evaluate DAG shell", tag.Error(err))
		return nil
	}
	return shell
}

// ResolveDAGShell returns the evaluated shell command for DAG-level operations.
func ResolveDAGShell(ctx context.Context) ([]string, error) {
	rCtx := GetDAGContext(ctx)
	dag := rCtx.DAG

	if dag == nil || dag.Shell == "" {
		return defaultShell(ctx), nil
	}

	scope := rCtx.EnvScope
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, true) // Fallback: OS layer only
	}

	shell, err := evalShellWithScope(ctx, dag, scope, dag.Shell, dag.ShellArgs, cmnvalue.DAGShellField)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate DAG shell %q: %w", dag.Shell, err)
	}
	return shell, nil
}

// evalShellWithScope evaluates shell command and arguments using the given scope.
func evalShellWithScope(ctx context.Context, dag *ir.DAG, scope *cmnvalue.EnvScope, shell string, shellArgs []string, fieldForPath func(string) cmnvalue.Field) ([]string, error) {
	return evalShellInvocationWithScope(ctx, dag, scope, shell, shellArgs, fieldForPath, fieldForPath)
}

func evalShellInvocationWithScope(ctx context.Context, dag *ir.DAG, scope *cmnvalue.EnvScope, shell string, shellArgs []string, shellFieldForPath func(string) cmnvalue.Field, argFieldForPath func(string) cmnvalue.Field) ([]string, error) {
	dagScope := newDAGValueResolutionScope(dag)
	resolver := cmnvalue.NewResolver(
		dagScope.staticScope(),
		cmnvalue.RuntimeScope{Consts: dagScope.consts, Params: dagScope.params, ParamsJSON: dagScope.paramsJSON, Env: scope, Dates: GetDAGContext(ctx).Dates, Node: GetDAGContext(ctx).Node},
	)
	shellCmd, err := resolver.String(ctx, shell, shellFieldForPath("shell"))
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate shell: %w", err)
	}

	return evalShellArgsWithResolver(ctx, []string{shellCmd}, shellArgs, argFieldForPath, resolver)
}

func evalShellArgsWithScope(ctx context.Context, dag *ir.DAG, scope *cmnvalue.EnvScope, shell []string, shellArgs []string, fieldForPath func(string) cmnvalue.Field) ([]string, error) {
	dagScope := newDAGValueResolutionScope(dag)
	resolver := cmnvalue.NewResolver(
		dagScope.staticScope(),
		cmnvalue.RuntimeScope{Consts: dagScope.consts, Params: dagScope.params, ParamsJSON: dagScope.paramsJSON, Env: scope, Dates: GetDAGContext(ctx).Dates, Node: GetDAGContext(ctx).Node},
	)
	return evalShellArgsWithResolver(ctx, shell, shellArgs, fieldForPath, resolver)
}

func evalShellArgsWithResolver(ctx context.Context, shell []string, shellArgs []string, fieldForPath func(string) cmnvalue.Field, resolver cmnvalue.Resolver) ([]string, error) {
	result := append([]string(nil), shell...)
	if len(result) == 0 {
		return result, nil
	}
	for i, arg := range shellArgs {
		evaluated, err := resolver.String(ctx, arg, fieldForPath(fmt.Sprintf("shell_args[%d]", i)))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate shell argument %q: %w", arg, err)
		}
		result = append(result, evaluated)
	}
	return result, nil
}

// defaultShell returns the global default shell.
func defaultShell(ctx context.Context) []string {
	shellCmd := cmdutil.GetShellCommand(config.GetConfig(ctx).Core.DefaultShell)
	if shellCmd != "" {
		return []string{shellCmd}
	}
	logger.Debug(ctx, "Global default shell is not set or could not be determined")
	return nil
}

// DAGRunRef returns the DAGRunRef for the current execution context.
func (e Env) DAGRunRef() ir.DAGRunRef {
	return ir.NewDAGRunRef(e.DAG.Name, e.DAGRunID)
}

// MailerConfig returns the SMTP mailer configuration with variables evaluated.
func (e Env) MailerConfig(ctx context.Context) (mailer.Config, error) {
	if e.DAG.SMTP == nil {
		return mailer.Config{}, nil
	}
	resolver := resolverFromEnv(ctx, e.dagOnlyEnv())
	got, err := resolver.Object(ctx, *e.DAG.SMTP, cmnvalue.HostConfigObjectField("smtp"))
	if err != nil {
		return mailer.Config{}, err
	}
	config, ok := got.(ir.SMTPConfig)
	if !ok {
		return mailer.Config{}, fmt.Errorf("type assertion failed: expected ir.SMTPConfig, got %T", got)
	}
	return mailer.BuildConfig(config.Host, config.Port, config.Username, config.Password, config.OAuth)
}

// MailAccount returns the mail account configured for address, with variables
// evaluated. Only that account is resolved.
func (e Env) MailAccount(ctx context.Context, address string) (*ir.MailAccount, error) {
	key := strings.ToLower(strings.TrimSpace(address))
	account := e.DAG.MailAccounts[key]
	if account == nil {
		return nil, fmt.Errorf("mail account %q is not configured", address)
	}
	resolver := resolverFromEnv(ctx, e.dagOnlyEnv())
	got, err := resolver.Object(ctx, *account, cmnvalue.HostConfigObjectField("mail_accounts."+key))
	if err != nil {
		return nil, fmt.Errorf("mail account %q: %w", key, err)
	}
	resolved, ok := got.(ir.MailAccount)
	if !ok {
		return nil, fmt.Errorf("type assertion failed: expected ir.MailAccount, got %T", got)
	}
	return &resolved, nil
}

// EvalBool evaluates the given value with the variables within the execution context
func (e Env) EvalBool(ctx context.Context, value any) (bool, error) {
	switch v := value.(type) {
	case string:
		s, err := resolverFromEnv(ctx, e).String(ctx, v, cmnvalue.WorkflowField("bool"))
		if err != nil {
			return false, err
		}
		return strconv.ParseBool(s)
	case bool:
		return v, nil
	default:
		return false, fmt.Errorf("unsupported type %T for bool (value: %+v)", value, value)
	}
}

// WithEnvVars returns a new Env with the given environment variable(s) added to the Scope.
func (e Env) WithEnvVars(envs ...string) Env {
	if len(envs)%2 != 0 {
		panic("invalid number of arguments")
	}
	newEnvs := make(map[string]string)
	for i := 0; i+1 < len(envs); i += 2 {
		newEnvs[envs[i]] = envs[i+1]
	}
	e.Scope = e.Scope.WithEntries(newEnvs, cmnvalue.EnvSourceStepEnv)
	return e
}

// Context key for storing Env in context
type envCtxKey struct{}

// WithEnv returns a new context with the given execution context.
func WithEnv(ctx context.Context, e Env) context.Context {
	return context.WithValue(ctx, envCtxKey{}, e)
}

// LookupEnv returns the execution environment when one is present in ctx.
func LookupEnv(ctx context.Context) (Env, bool) {
	v, ok := ctx.Value(envCtxKey{}).(Env)
	return v, ok
}

// lookupRunEnv returns the environment in ctx when it is one of the run of
// rCtx. A child run in this process starts with the context of the step that
// calls it, but its own steps are not in the foreach item of that step, as they
// are not on a worker.
func lookupRunEnv(ctx context.Context, rCtx Context) (Env, bool) {
	env, ok := LookupEnv(ctx)
	return env, ok && env.DAGRunID == rCtx.DAGRunID
}

// GetEnv returns the execution context from the given context.
func GetEnv(ctx context.Context) Env {
	v, ok := LookupEnv(ctx)
	if !ok {
		return NewEnv(ctx, ir.Step{})
	}
	return v
}

// AllEnvs returns all environment variables that needs to be passed to the command.
// Each element is in the form of "key=value".
func AllEnvs(ctx context.Context) []string {
	return GetEnv(ctx).AllEnvs()
}

// AllEnvsMap builds a map of environment variables from the current Env.
// It returns the EnvScope's ToMap directly, avoiding the round-trip through
// string splitting.
func AllEnvsMap(ctx context.Context) map[string]string {
	env := GetEnv(ctx)
	if env.Scope == nil {
		return make(map[string]string)
	}
	return env.Scope.ToMap()
}
