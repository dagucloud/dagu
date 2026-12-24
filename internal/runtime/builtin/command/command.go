// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepprocess"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

var errNoCommandSpecified = fmt.Errorf("no command specified")

// workingDirMode is the mode of a working directory that a step creates.
const workingDirMode = 0o750

var _ executor.Executor = (*commandExecutor)(nil)
var _ executor.Stopper = (*commandExecutor)(nil)
var _ executor.ExitCoder = (*commandExecutor)(nil)

type commandExecutor struct {
	mu         sync.Mutex
	config     *commandConfig
	process    stepprocess.Process
	scriptFile string
	exitCode   int
	// stoppedBeforeStart records a termination requested before the process
	// existed, so Run does not start the command afterwards.
	stoppedBeforeStart bool
	// stderrTail stores a rolling tail of recent stderr lines
	stderrTail *executor.TailWriter
	// sandbox is the sandbox of a sandboxed step. A command of several
	// gets it from the step, and Run opens it otherwise.
	sandbox *sandboxstep.Sandbox
	opener  stepprocess.Gate
}

// ExitCode implements ExitCoder.
func (e *commandExecutor) ExitCode() int {
	return e.exitCode
}

func (e *commandExecutor) Run(ctx context.Context) error {
	// The lines about the sandbox go to the step's log, but not into the
	// tail of the error.
	log := e.config.Stderr
	if e.config.Script != "" {
		scriptFile, err := e.config.setupScript()
		if err != nil {
			return fmt.Errorf("failed to setup script: %w", err)
		}
		e.scriptFile = scriptFile
		defer func() {
			_ = e.config.removeScript(scriptFile)
		}()
	}
	// Wrap stderr with a tailing writer so we can include recent
	// stderr output (rolling, up to limit) in error messages.
	// Use encoding from DAGContext to properly decode non-UTF-8 output.
	tw := runtime.NewOutputTail(ctx, e.config.Stderr)
	e.stderrTail = tw
	e.config.Stderr = tw

	// Ensure the working directory exists. This precedes opening the stdin
	// file because a relative stdin path resolves against it.
	if e.config.Dir != "" {
		if err := e.config.makeDir(); err != nil {
			return fmt.Errorf("failed to create working directory: %w", err)
		}
	}

	// Open the stdin file, if configured, so its contents are piped to the
	// command's standard input.
	if e.config.StdinPath != "" {
		stdinPath, err := resolveStdinPath(e.config.StdinPath, e.config.Dir)
		if err != nil {
			return err
		}
		stdin, err := e.config.openStdin(stdinPath)
		if err != nil {
			return fmt.Errorf("failed to open stdin file %q: %w", stdinPath, err)
		}
		defer func() { _ = stdin.Close() }()
		e.config.Stdin = stdin
	}

	if e.config.Sandboxed && e.sandbox == nil {
		box, err := e.opener.Open(ctx, log)
		if err != nil {
			// The step failed, although no command ran.
			if !errors.Is(err, stepprocess.ErrStoppedBeforeStart) {
				e.exitCode = 1
			}
			return err
		}
		defer stepprocess.Close(ctx, box)
		e.sandbox = box
	}

	start, err := e.prepare(ctx)
	if err != nil {
		return fmt.Errorf("failed to create command: %w", err)
	}
	return e.startAndWait(ctx, start)
}

// startAndWait starts the process of the command with start, and waits for
// it to end.
func (e *commandExecutor) startAndWait(ctx context.Context, start func() (stepprocess.Process, error)) error {
	// The setup of Run runs unlocked, so a stop during it lands here and the
	// command does not start; a later stop reaches the process.
	e.mu.Lock()
	if e.stoppedBeforeStart {
		e.mu.Unlock()
		return stepprocess.ErrStoppedBeforeStart
	}
	process, err := start()
	if err != nil {
		e.exitCode = exitCodeFromError(err)
		e.mu.Unlock()
		if tail := e.stderrTail.Tail(); tail != "" {
			tail = e.annotateStderrTail(tail)
			return fmt.Errorf("%w\nrecent stderr (tail):\n%s", err, tail)
		}
		return err
	}
	e.process = process
	e.mu.Unlock()

	// Wait for the command to finish or the context to be cancelled.
	// This ensures timeout is enforced even if cmd.Wait() blocks due to
	// stuck I/O or unkillable child processes.
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- process.Wait()
	}()

	select {
	case <-ctx.Done():
		// Context cancelled (timeout or manual cancellation)
		// Kill the process to ensure it doesn't hang
		_ = e.stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout})
		// Wait for cmd.Wait() to return after killing
		<-waitDone
		e.exitCode = 124 // Standard timeout exit code
		return ctx.Err()
	case err := <-waitDone:
		if errors.Is(err, stepprocess.ErrStoppedBeforeStart) {
			// The stop came while the command started in a sandbox: no
			// command ran, as for a stop before the start.
			return err
		}
		if err != nil {
			e.exitCode = exitCodeFromError(err)
			if tail := e.stderrTail.Tail(); tail != "" {
				tail = e.annotateStderrTail(tail)
				return fmt.Errorf("%w\nrecent stderr (tail):\n%s", err, tail)
			}
			return err
		}
		return nil
	}
}

// prepare returns a function that starts the command: in the sandbox of the
// step if it has one, and on the host otherwise.
func (e *commandExecutor) prepare(ctx context.Context) (func() (stepprocess.Process, error), error) {
	if e.sandbox != nil {
		return e.prepareInSandbox(ctx)
	}
	cmd, err := e.config.newCmd(ctx, e.scriptFile)
	if err != nil {
		return nil, err
	}
	return func() (stepprocess.Process, error) { return stepprocess.StartHost(ctx, cmd) }, nil
}

// prepareInSandbox returns a function that starts the command in the sandbox
// of the step, which also sees the folder of its script.
func (e *commandExecutor) prepareInSandbox(ctx context.Context) (func() (stepprocess.Process, error), error) {
	args, err := e.config.commandLine(ctx, e.scriptFile)
	if err != nil {
		return nil, err
	}
	var extra []owner.Share
	if e.scriptFile != "" {
		extra = append(extra, owner.Share{Path: filepath.Dir(e.scriptFile)})
	}
	cmd, err := e.sandbox.Command(ctx, extra, args)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = e.config.Stdin
	cmd.Stdout = e.config.Stdout
	cmd.Stderr = e.config.Stderr
	return func() (stepprocess.Process, error) { return stepprocess.StartSandboxed(ctx, cmd), nil }, nil
}

func (e *commandExecutor) SetStdout(out io.Writer) {
	e.config.Stdout = out
}

func (e *commandExecutor) SetStderr(out io.Writer) {
	e.config.Stderr = out
}

func (e *commandExecutor) Kill(sig os.Signal) error {
	return e.Stop(cmdutil.TerminationFromSignal(sig))
}

func (e *commandExecutor) Stop(intent cmdutil.TerminationIntent) error {
	return e.stop(cmdutil.StopRequest{Intent: intent})
}

func (e *commandExecutor) stop(req cmdutil.StopRequest) error {
	e.mu.Lock()
	process := e.process
	// A signal for a process that does not exist yet cannot be delivered;
	// only a termination is kept, as a reason not to start.
	if process == nil && req.Intent.IsTermination() {
		e.stoppedBeforeStart = true
		e.opener.Stop()
	}
	e.mu.Unlock()
	if process == nil {
		return nil
	}
	// A stop in a sandbox can wait for the sandbox, so it runs unlocked.
	return process.Stop(req)
}

// resolveStdinPath expands a leading tilde and anchors a relative path to the
// step working directory.
func resolveStdinPath(path, dir string) (string, error) {
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("failed to expand %q: %w", path, err)
		}
		return filepath.Join(home, path[1:]), nil
	}
	if dir != "" && !filepath.IsAbs(path) {
		return filepath.Join(dir, path), nil
	}
	return path, nil
}

// annotateStderrTail returns a cleaned version of the tail with the temp script
// path stripped for use in the error field.
func (e *commandExecutor) annotateStderrTail(tail string) string {
	if e.config.Script == "" || e.scriptFile == "" {
		return tail
	}

	// Strip temp script path from stderr for clean display.
	// e.g. "/tmp/dagu_script-123.sh:3: not found" → "line 3: not found"
	baseName := filepath.Base(e.scriptFile)
	cleaned := strings.ReplaceAll(tail, e.scriptFile+":", "line ")
	cleaned = strings.ReplaceAll(cleaned, baseName+":", "line ")
	cleaned = strings.ReplaceAll(cleaned, e.scriptFile+": ", "")
	cleaned = strings.ReplaceAll(cleaned, baseName+": ", "")

	return cleaned
}

type commandConfig struct {
	Ctx              context.Context
	Dir              string
	Command          string
	Args             []string
	Script           string
	Shell            []string // Shell command and arguments, e.g., ["/bin/sh", "-e"]
	ShellCommandArgs string   // The command string to execute via shell -c
	ShellPackages    []string // Packages for nix-shell
	Stdout           io.Writer
	Stderr           io.Writer
	// StdinPath is the resolved path of the file piped to the command's stdin.
	StdinPath          string
	Stdin              io.Reader
	UserSpecifiedShell bool
	// Sandboxed reports that the command runs in the sandbox of the step,
	// where Shell and the programs are looked up.
	Sandboxed bool
}

// makeDir makes the working directory of the command. The path of a
// sandboxed step follows the rule of runtime.SandboxFolders.
func (cfg *commandConfig) makeDir() error {
	if cfg.Sandboxed {
		return runtime.SandboxFolders(cfg.Ctx).MkdirAll(cfg.Dir, workingDirMode)
	}
	return os.MkdirAll(cfg.Dir, workingDirMode)
}

// openStdin opens the file at path for the standard input of the command.
// As for makeDir, the path of a sandboxed step follows the rule of
// runtime.SandboxFolders.
func (cfg *commandConfig) openStdin(path string) (*os.File, error) {
	if cfg.Sandboxed {
		return runtime.SandboxFolders(cfg.Ctx).OpenFile(path, os.O_RDONLY, 0)
	}
	return os.Open(path) // #nosec G304 -- the path comes from the workflow.
}

func (cfg *commandConfig) newCmd(ctx context.Context, scriptFile string) (*exec.Cmd, error) {
	args, err := cfg.commandLine(ctx, scriptFile)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(cfg.Ctx, args[0], args[1:]...) // nolint: gosec
	cmd.Env = append(cmd.Env, runtime.AllEnvs(ctx)...)
	cmd.Dir = cfg.Dir
	cmd.Stdin = cfg.Stdin
	cmd.Stdout = cfg.Stdout
	cmd.Stderr = cfg.Stderr
	cmdutil.SetupCommand(cmd)

	return cmd, nil
}

// commandLine returns the program and the arguments of the command.
func (cfg *commandConfig) commandLine(ctx context.Context, scriptFile string) ([]string, error) {
	if scriptFile == "" && cfg.ShellCommandArgs != "" && strings.ContainsAny(cfg.ShellCommandArgs, "\r\n") {
		return nil, fmt.Errorf("resolved command text contains a line break")
	}

	switch {
	case cfg.Command != "" && scriptFile != "":
		cmdBuilder := &shellCommandBuilder{
			Dir:                cfg.Dir,
			Command:            cfg.Command,
			Args:               cfg.Args,
			Shell:              cfg.Shell,
			ShellCommandArgs:   cfg.ShellCommandArgs,
			ShellPackages:      cfg.ShellPackages,
			Script:             scriptFile,
			UserSpecifiedShell: cfg.UserSpecifiedShell,
		}
		return cmdBuilder.Build()

	case len(cfg.Shell) > 0 && scriptFile != "":
		// Check if the resolved script has a shebang and the step did not force a shell.
		shebang, shebangArgs, err := cfg.detectShebang()
		if err != nil {
			return nil, fmt.Errorf("failed to detect shebang: %w", err)
		}
		if shebang != "" {
			if cfg.Sandboxed {
				return argv(shebang, append(shebangArgs, scriptFile)...), nil
			}
			shebangPath, err := resolveShebangExecutable(ctx, shebang)
			if err != nil {
				return nil, err
			}
			return argv(shebangPath, append(shebangArgs, scriptFile)...), nil
		}
		// Use shell command builder to properly execute the script file
		// This ensures each shell type uses the correct flags (e.g., cmd.exe /c, powershell -File)
		cmdBuilder := &shellCommandBuilder{
			Dir:                cfg.Dir,
			Shell:              cfg.Shell,
			ShellPackages:      cfg.ShellPackages,
			Script:             scriptFile,
			UserSpecifiedShell: cfg.UserSpecifiedShell,
		}
		return cmdBuilder.Build()

	case len(cfg.Shell) > 0 && cfg.ShellCommandArgs != "":
		cmdBuilder := &shellCommandBuilder{
			Dir:                cfg.Dir,
			Command:            cfg.Command,
			Args:               cfg.Args,
			Shell:              cfg.Shell,
			ShellCommandArgs:   cfg.ShellCommandArgs,
			ShellPackages:      cfg.ShellPackages,
			UserSpecifiedShell: cfg.UserSpecifiedShell,
		}
		return cmdBuilder.Build()

	default:
		command := cfg.Command
		args := cloneArgs(cfg.Args)
		if command == "" {
			// No command specified, fallback to shell
			if len(cfg.Shell) == 0 {
				return nil, errNoCommandSpecified
			}
			command = cfg.Shell[0]
			args = append(cloneArgs(cfg.Shell[1:]), args...)
		}
		if cfg.Sandboxed {
			return argv(command, args...), nil
		}
		return argv(cmdutil.ResolveExecutable(resolveRuntimeToolCommand(ctx, command)), args...), nil
	}
}

func (cfg *commandConfig) detectShebang() (string, []string, error) {
	if cfg.UserSpecifiedShell {
		return "", nil, nil
	}
	return parseScriptShebang(cfg.Script)
}

// exitCodeFromError returns the process exit code represented by err.
// 0 if err is nil; if err is an *exec.ExitError (or wraps one) returns its ExitCode(); otherwise returns 1.
func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	if exitErr, ok := errors.AsType[*guest.ExitError](err); ok {
		return exitErr.Code
	}
	return 1
}

// NewCommand creates an executor that will run the provided step.
// It returns an executor configured from the step, or an error if creating the command configuration fails.
// If the step has multiple commands, it returns a multiCommandExecutor that runs them sequentially.
func NewCommand(ctx context.Context, step ir.Step) (executor.Executor, error) {
	// If there are multiple commands, use the multi-command executor
	if len(step.Commands) > 1 {
		return newMultiCommandExecutor(ctx, step)
	}

	cfg, err := NewCommandConfig(ctx, step)
	if err != nil {
		return nil, fmt.Errorf("failed to create command: %w", err)
	}

	return &commandExecutor{config: cfg}, nil
}

// NewCommandConfig creates a commandConfig populated from the given context and step.
// The returned config uses the environment from runtime.GetEnv(ctx) for Dir and Shell,
// extracts Command/Args from the first command entry, and sets UserSpecifiedShell to true
// when the step explicitly provided a Shell.
// It returns the constructed *commandConfig and a nil error.
func NewCommandConfig(ctx context.Context, step ir.Step) (*commandConfig, error) {
	env := runtime.GetEnv(ctx)

	var command string
	var args []string
	var shellCmdArgs string

	// Extract command and args from the first command entry
	if len(step.Commands) > 0 {
		command = step.Commands[0].Command
		args = step.Commands[0].Args
		shellCmdArgs = step.Commands[0].CmdWithArgs
	}

	// Fall back to step-level ShellCmdArgs if not set in command entry
	if shellCmdArgs == "" {
		shellCmdArgs = step.ShellCmdArgs
	}

	shell, err := stepShell(ctx, env, step)
	if err != nil {
		return nil, err
	}
	return &commandConfig{
		Ctx:                ctx,
		Dir:                env.WorkingDir,
		Command:            command,
		Args:               args,
		Script:             step.Script,
		Shell:              shell,
		ShellCommandArgs:   shellCmdArgs,
		ShellPackages:      step.ShellPackages,
		StdinPath:          step.Stdin,
		UserSpecifiedShell: step.Shell != "",
		Sandboxed:          step.Sandboxed(),
	}, nil
}

// stepShell returns the shell of step: the one of the host, or of its
// sandbox if it has one, where a shell that does not resolve fails the step.
func stepShell(ctx context.Context, env runtime.Env, step ir.Step) ([]string, error) {
	if step.Sandboxed() {
		return env.SandboxShell(ctx)
	}
	return env.Shell(ctx), nil
}

// init registers command executors ("", "shell", "command") with the executor
// framework, associating each with NewCommand and validateCommandStep.
func init() {
	caps := registry.ExecutorCapabilities{
		Command:          true,
		MultipleCommands: true,
		Script:           true,
		Shell:            true,
		Stdin:            true,
		Identity:         true,
		Sandbox:          true,
		CommandContext:   commandContext,
		ScriptContext:    commandContext,
	}
	executor.RegisterExecutor("", NewCommand, validateCommandStep, caps)
	executor.RegisterExecutor("shell", NewCommand, validateCommandStep, caps)
	executor.RegisterExecutor("command", NewCommand, validateCommandStep, caps)
}

// commandContext returns where the command of step runs, and in which shell.
func commandContext(ctx context.Context, step ir.Step) cmnvalue.CommandContext {
	target := cmnvalue.CommandTargetLocal
	if step.Sandboxed() {
		target = cmnvalue.CommandTargetSandbox
	}
	shell := commandContextShell(ctx, step)
	return cmnvalue.CommandContext{
		Target:          target,
		Shell:           shell,
		ShellConfigured: len(shell) > 0,
	}
}

func commandContextShell(ctx context.Context, step ir.Step) []string {
	if env, ok := runtime.LookupEnv(ctx); ok {
		return contextShell(ctx, env, step)
	}
	if _, ok := runtime.LookupDAGContext(ctx); ok {
		return contextShell(ctx, runtime.NewEnv(ctx, step), step)
	}
	if step.Shell != "" {
		shell := []string{step.Shell}
		return append(shell, step.ShellArgs...)
	}
	shellCmd := runtime.SandboxDefaultShell
	if !step.Sandboxed() {
		shellCmd = cmdutil.GetShellCommand(config.GetConfig(ctx).Core.DefaultShell)
	}
	if shellCmd == "" {
		return nil
	}
	shell := []string{shellCmd}
	return append(shell, step.ShellArgs...)
}

// contextShell returns the shell of step for the resolution of its values,
// or nil when the shell does not resolve.
func contextShell(ctx context.Context, env runtime.Env, step ir.Step) []string {
	shell, err := stepShell(ctx, env, step)
	if err != nil {
		logger.Error(ctx, "Failed to evaluate shell", tag.Error(err))
	}
	return shell
}
