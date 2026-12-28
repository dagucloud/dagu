// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/signal"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtimeenv"
)

var (
	ErrExecutorConfigRequired = errors.New("docker step configuration is required")
)

// Docker executor runs a command in a Docker container.
/* Example DAG:
```yaml
steps:
 - name: exec-in-existing
   type: docker
   with:
     container_name: <container-name>
     auto_remove: true
     exec:
       user: root     # optional
       working_dir: /  # optional
       env:           # optional
         - MY_VAR=value
   command: echo "Hello from existing container"

 - name: create-new
   type: docker
   with:
     image: alpine:latest
     auto_remove: true
   command: echo "Hello from new container"
```
*/

var _ executor.Executor = (*docker)(nil)
var _ executor.ExitCoder = (*docker)(nil)

type containerClientCtxKey struct{}
type registryAuthCtxKey struct{}

// WithContainerClient creates a new context with a client for container
func WithContainerClient(ctx context.Context, cli *Client) context.Context {
	return context.WithValue(ctx, containerClientCtxKey{}, cli)
}

// GetContainerClient retrieves the container client from the context.
func GetContainerClient(ctx context.Context) *Client {
	if cli, ok := ctx.Value(containerClientCtxKey{}).(*Client); ok {
		return cli
	}
	return nil
}

// WithRegistryAuth creates a new context with registry authentication.
func WithRegistryAuth(ctx context.Context, auths map[string]*ir.AuthConfig) context.Context {
	return context.WithValue(ctx, registryAuthCtxKey{}, auths)
}

// getRegistryAuth retrieves the registry authentication from the context.
func getRegistryAuth(ctx context.Context) map[string]*ir.AuthConfig {
	if auths, ok := ctx.Value(registryAuthCtxKey{}).(map[string]*ir.AuthConfig); ok {
		return auths
	}
	return nil
}

// RegistryAuthFromContext exposes the context registry auth to other executors
// (the harness executor reuses it so containerized harness steps pull private
// images with the same auth as the docker executor).
func RegistryAuthFromContext(ctx context.Context) map[string]*ir.AuthConfig {
	return getRegistryAuth(ctx)
}

type docker struct {
	step      ir.Step
	stdout    io.Writer
	stderr    io.Writer
	context   context.Context
	cancel    func()
	cfg       *Config
	container *Client
	mu        sync.Mutex // guards context, cancel, container, killed, done, exitCode
	exitCode  int
	killed    bool
	done      chan struct{}
}

func (e *docker) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *docker) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *docker) Kill(sig os.Signal) error {
	e.mu.Lock()
	e.killed = true
	cancel := e.cancel
	e.cancel = nil
	container := e.container
	runCtx := e.context
	done := e.done
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if container == nil {
		return nil
	}

	if sig == syscall.SIGKILL {
		return container.Stop(sig)
	}
	if sig == syscall.SIGTERM && e.step.SignalOnStop != "" {
		sig = syscall.Signal(signal.GetSignalNum(e.step.SignalOnStop))
	}

	// Wait for max clean up time before forcefully killing the container,
	// unless Run returns first.
	go func() {
		env := runtime.GetEnv(runCtx)
		timer := time.NewTimer(env.DAG.MaxCleanUpTime)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			logger.Warn(runCtx, "Forcefully stopping container after max clean up time",
				slog.String("container", e.step.Name),
			)
			_ = container.Stop(syscall.SIGKILL)
		}
	}()

	return container.Stop(sig)
}

func (e *docker) Run(ctx context.Context) error {
	logger.Debug(ctx, "Docker executor: Run started",
		slog.String("stepName", e.step.Name),
		slog.Int("numCommands", len(e.step.Commands)),
	)

	ctx, cancelFunc := context.WithCancel(ctx)
	defer cancelFunc()
	done := make(chan struct{})

	// A Kill that arrives before Run has nothing to cancel, so Run honors it.
	e.mu.Lock()
	if e.killed {
		e.mu.Unlock()
		return context.Canceled
	}
	e.context = ctx
	e.cancel = cancelFunc
	e.done = done
	e.mu.Unlock()
	defer close(done)

	// Wrap stderr with a tail writer to capture recent output for inclusion in
	// error messages. Use encoding from DAGContext to properly decode non-UTF-8 output.
	env := runtime.GetEnv(ctx)
	tw := runtime.NewOutputTail(ctx, e.stderr)
	e.stderr = tw

	// Only use DAG-level container client if this step does NOT have its own container config.
	// When a step has its own container configuration (e.cfg != nil), it should run in its own
	// container instead of the DAG-level shared container.
	cli := GetContainerClient(ctx)
	if cli != nil && e.cfg == nil {
		logger.Debug(ctx, "Docker executor: using existing container client from context")
		return e.runInExistingContainer(ctx, cli, tw)
	}

	if e.cfg == nil {
		logger.Error(ctx, "Docker executor: config is nil")
		return ErrExecutorConfigRequired
	}

	// A ctx-only cancel (timeout_sec) stops the container through the client, so
	// it needs the same stop signal and grace period Kill applies.
	if e.step.SignalOnStop != "" {
		e.cfg.StopSignal = e.step.SignalOnStop
	}
	e.cfg.StopGrace = env.DAG.MaxCleanUpTime

	logger.Debug(ctx, "Docker executor: initializing new container client",
		slog.String("image", e.cfg.Image),
		slog.String("containerName", e.cfg.ContainerName),
	)
	cli, err := InitializeClient(ctx, e.cfg)
	if err != nil {
		logger.Error(ctx, "Docker executor: failed to initialize client", slog.Any("error", err))
		if tail := tw.Tail(); tail != "" {
			return fmt.Errorf("failed to setup container: %w\nrecent stderr (tail):\n%s", err, tail)
		}
		return fmt.Errorf("failed to setup container: %w", err)
	}
	logger.Debug(ctx, "Docker executor: container client initialized")

	// Publishing the client under the lock that checks killed makes each Kill
	// either stop this container or keep it from starting.
	e.mu.Lock()
	if e.killed {
		e.mu.Unlock()
		cli.Close(ctx)
		return context.Canceled
	}
	e.container = cli
	e.mu.Unlock()
	defer cli.Close(ctx)

	return e.runInNewContainer(ctx, cli, tw)
}

// runInExistingContainer executes commands in an existing container from context.
func (e *docker) runInExistingContainer(ctx context.Context, cli *Client, tw *executor.TailWriter) error {
	execOpts := nativeExecOptions()
	execOpts.Identity = runtime.GetEnv(ctx).Identity
	defer cli.RemoveIdentityConfig(ctx, execOpts.Identity)
	out, err := cli.placeOutputFile(ctx, StepOutputFile(ctx))
	if err != nil {
		return err
	}
	defer cli.removeOutputFile(ctx, out)
	execOpts.Env = out.env()

	// If no commands, run with empty command (use image default)
	if len(e.step.Commands) == 0 {
		exitCode, err := cli.Exec(ctx, nil, nil, e.stdout, e.stderr, execOpts)
		e.setExitCode(exitCode)
		if err != nil {
			if tail := tw.Tail(); tail != "" {
				return fmt.Errorf("%w\nrecent stderr (tail):\n%s", err, tail)
			}
			return err
		}
		return cli.copyOutputFile(ctx, out)
	}

	// Execute each command sequentially
	for i, cmdEntry := range e.step.Commands {
		cmd := containerCommand(cli.cfg.Shell, cmdEntry)

		logger.Debug(ctx, "Docker executor: executing command in existing container",
			slog.Int("commandIndex", i+1),
			slog.Int("totalCommands", len(e.step.Commands)),
			slog.Any("cmd", cmd),
		)

		exitCode, err := cli.Exec(ctx, cmd, nil, e.stdout, e.stderr, execOpts)
		e.setExitCode(exitCode)

		if err != nil {
			if tail := tw.Tail(); tail != "" {
				return fmt.Errorf("command %d failed: %w\nrecent stderr (tail):\n%s", i+1, err, tail)
			}
			return fmt.Errorf("command %d failed: %w", i+1, err)
		}

		// Check context cancellation between commands
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}

	return cli.copyOutputFile(ctx, out)
}

// runInNewContainer executes commands in a newly created container.
func (e *docker) runInNewContainer(ctx context.Context, cli *Client, tw *executor.TailWriter) error {
	// If no step-level commands, use container.command (StartCmd) if specified
	if len(e.step.Commands) == 0 {
		exitCode, err := cli.Run(ctx, e.cfg.StartCmd, nil, e.stdout, e.stderr, StepOutputFile(ctx))
		e.setExitCode(exitCode)
		if err != nil {
			logger.Error(ctx, "Docker executor: Run completed with error", slog.Any("error", err))
			if tail := tw.Tail(); tail != "" {
				return fmt.Errorf("%w\nrecent stderr (tail):\n%s", err, tail)
			}
		}
		return err
	}

	// For single command, use the simple Run approach
	if len(e.step.Commands) == 1 {
		cmd := containerCommand(e.cfg.Shell, e.step.Commands[0])
		cmd = wrapCommandWithShell(e.cfg.Shell, cmd)

		logger.Debug(ctx, "Docker executor: calling container.Run for single command",
			slog.Any("cmd", cmd),
		)

		exitCode, err := cli.Run(ctx, cmd, nil, e.stdout, e.stderr, StepOutputFile(ctx))
		e.setExitCode(exitCode)

		if err != nil {
			logger.Error(ctx, "Docker executor: command failed", slog.Any("error", err))
			if tail := tw.Tail(); tail != "" {
				return fmt.Errorf("%w\nrecent stderr (tail):\n%s", err, tail)
			}
		}
		return err
	}

	// For multiple commands, start container in background and exec all commands
	logger.Debug(ctx, "Docker executor: starting container in background for multiple commands",
		slog.Int("numCommands", len(e.step.Commands)),
	)

	// Start container in background - this will use startup:command mode if configured,
	// otherwise the default keepalive. The container stays running while we exec commands.
	if err := cli.StartBackground(ctx); err != nil {
		logger.Error(ctx, "Docker executor: failed to start container in background", slog.Any("error", err))
		if tail := tw.Tail(); tail != "" {
			return fmt.Errorf("failed to start container: %w\nrecent stderr (tail):\n%s", err, tail)
		}
		return fmt.Errorf("failed to start container: %w", err)
	}

	out, err := cli.placeOutputFile(ctx, StepOutputFile(ctx))
	if err != nil {
		return err
	}
	if !e.cfg.AutoRemove {
		// The container runs on after the step.
		defer cli.removeOutputFile(ctx, out)
	}
	execOpts := nativeExecOptions()
	execOpts.Env = out.env()

	// Execute all commands via Exec
	for i, cmdEntry := range e.step.Commands {
		// Check context cancellation between commands
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		cmd := containerCommand(e.cfg.Shell, cmdEntry)

		logger.Debug(ctx, "Docker executor: executing command",
			slog.Int("commandIndex", i+1),
			slog.Int("totalCommands", len(e.step.Commands)),
			slog.Any("cmd", cmd),
		)

		exitCode, err := cli.Exec(ctx, cmd, nil, e.stdout, e.stderr, execOpts)
		e.setExitCode(exitCode)

		if err != nil {
			logger.Error(ctx, "Docker executor: command failed",
				slog.Int("commandIndex", i+1),
				slog.Any("error", err),
			)
			if tail := tw.Tail(); tail != "" {
				return fmt.Errorf("command %d failed: %w\nrecent stderr (tail):\n%s", i+1, err, tail)
			}
			return fmt.Errorf("command %d failed: %w", i+1, err)
		}
	}

	logger.Debug(ctx, "Docker executor: all commands completed successfully")
	return cli.copyOutputFile(ctx, out)
}

// ExitCode implements ExitCoder.
func (e *docker) ExitCode() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exitCode
}

// setExitCode safely sets the exit code.
func (e *docker) setExitCode(code int) {
	e.mu.Lock()
	e.exitCode = code
	e.mu.Unlock()
}

// containerCommand returns the command that a container runs for cmdEntry.
// shell is the shell of that container. With one, the command is a single
// element, the text as written, because the quotes in it are for the shell.
// Without one, it is the program and its arguments.
func containerCommand(shell []string, cmdEntry ir.CommandEntry) []string {
	if len(shell) > 0 && cmdEntry.CmdWithArgs != "" {
		return []string{cmdEntry.CmdWithArgs}
	}
	if cmdEntry.Command == "" {
		return nil
	}
	return append([]string{cmdEntry.Command}, cmdEntry.Args...)
}

func newDocker(ctx context.Context, step ir.Step) (executor.Executor, error) {
	execCfg := step.ExecutorConfig
	registryAuths := getRegistryAuth(ctx)

	var cfg *Config

	// Priority 1: Step-level container field (new intuitive syntax)
	// This is the preferred way to configure containers at step level
	if step.Container != nil {
		// Expand environment variables in container fields at execution time
		env := runtime.GetEnv(ctx)
		expanded, err := EvalContainerFields(ctx, *step.Container)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate container config: %w", err)
		}
		// Step env is injected below the container's own declarations, which
		// include env_file variables (spec 006).
		stepEnv, err := evalEnvSequentially(ctx, step.Env)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate step env: %w", err)
		}
		expanded.Env = mergeEnvVars(stepEnv, expanded.Env)
		c, err := LoadConfig(env.WorkingDir, expanded, registryAuths)
		if err != nil {
			return nil, fmt.Errorf("failed to load step container config: %w", err)
		}
		// Set ShouldStart to true for step-level containers
		// This ensures the container is automatically created and started
		c.ShouldStart = true
		// Select the daemon (docker or podman) from the service-level
		// DAGU_CONTAINER_RUNTIME setting. Empty (docker/unset) preserves upstream
		// client.FromEnv behavior.
		host, err := ResolveDaemonHost(ServiceRuntimeEnv())
		if err != nil {
			return nil, err
		}
		c.DaemonHost = host
		cfg = c
	} else if len(execCfg.Config) > 0 {
		// Priority 2: Executor config map (legacy syntax: executor.config)
		env := runtime.GetEnv(ctx)
		c, err := LoadConfigFromMapWithWorkDir(env.WorkingDir, execCfg.Config, registryAuths)
		if err != nil {
			return nil, fmt.Errorf("failed to load container config: %w", err)
		}
		// Set ShouldStart to true for Step-level containers
		// This ensures the container is automatically created and started
		// if it does not exist or is stopped.
		c.ShouldStart = true
		host, err := ResolveDaemonHost(ServiceRuntimeEnv())
		if err != nil {
			return nil, err
		}
		c.DaemonHost = host
		cfg = c
	}

	if cfg != nil {
		env := runtime.GetEnv(ctx)
		cfg.Identity = env.Identity
		if env.DAG != nil && env.DAG.Resources.HasLimits() &&
			!ApplyResourceLimitsToConfig(cfg, env.DAG.Resources.Limits) {
			logger.Warn(ctx, "Resource limits requested but cannot be applied to an existing container")
		}
	}

	return &docker{
		cfg:    cfg,
		step:   step,
		stdout: os.Stdout,
		stderr: os.Stderr,
	}, nil
}

// mergeEnvVars merges two env var slices, with later values taking precedence.
// Both slices use "KEY=VALUE" format. If the same key appears in both,
// the value from the second slice (higher priority) is used.
func mergeEnvVars(base, override []string) []string {
	if len(base) == 0 {
		return override
	}
	if len(override) == 0 {
		return base
	}

	// Build a map of key -> value from base
	envMap := make(map[string]string)
	for _, env := range base {
		if idx := strings.Index(env, "="); idx > 0 {
			envMap[env[:idx]] = env[idx+1:]
		}
	}

	// Override with values from the second slice
	for _, env := range override {
		if idx := strings.Index(env, "="); idx > 0 {
			envMap[env[:idx]] = env[idx+1:]
		}
	}

	// Convert back to slice
	result := make([]string, 0, len(envMap))
	for key, value := range envMap {
		result = append(result, key+"="+value)
	}

	return result
}

// EvalContainerFields evaluates environment variables in container fields at runtime.
// Only fields that commonly use variables are evaluated:
// - Exec, Image, Name, User, WorkingDir, Network (string fields)
// - Volumes, Ports, Env, Command, Shell (slice fields)
// Fields like PullPolicy, Startup, WaitFor, KeepContainer are NOT evaluated
// as they have specific enum/boolean values.
// EnvFile paths are evaluated, then each file's variables are injected into
// Env at lower precedence than explicit entries.
func EvalContainerFields(ctx context.Context, ct ir.Container) (ir.Container, error) {
	var err error

	// Evaluate exec field (for exec-into-existing-container mode)
	if ct.Exec, err = runtime.ResolveString(ctx, ct.Exec, cmnvalue.ContainerField("container.exec")); err != nil {
		return ct, fmt.Errorf("failed to evaluate exec: %w", err)
	}

	// Evaluate string fields
	if ct.Image, err = runtime.ResolveString(ctx, ct.Image, cmnvalue.ContainerField("container.image")); err != nil {
		return ct, fmt.Errorf("failed to evaluate image: %w", err)
	}
	if ct.Name, err = runtime.ResolveString(ctx, ct.Name, cmnvalue.ContainerField("container.name")); err != nil {
		return ct, fmt.Errorf("failed to evaluate name: %w", err)
	}
	if ct.User, err = runtime.ResolveString(ctx, ct.User, cmnvalue.ContainerField("container.user")); err != nil {
		return ct, fmt.Errorf("failed to evaluate user: %w", err)
	}
	if ct.WorkingDir, err = runtime.ResolveString(ctx, ct.WorkingDir, cmnvalue.ContainerField("container.working_dir")); err != nil {
		return ct, fmt.Errorf("failed to evaluate workingDir: %w", err)
	}
	if ct.Network, err = runtime.ResolveString(ctx, ct.Network, cmnvalue.ContainerField("container.network")); err != nil {
		return ct, fmt.Errorf("failed to evaluate network: %w", err)
	}

	// Evaluate slice fields
	if ct.Volumes, err = evalStringSlice(ctx, ct.Volumes, "container.volumes", func(path string) cmnvalue.Field {
		return cmnvalue.ContainerField(path)
	}); err != nil {
		return ct, fmt.Errorf("failed to evaluate volumes: %w", err)
	}
	if ct.Ports, err = evalStringSlice(ctx, ct.Ports, "container.ports", func(path string) cmnvalue.Field {
		return cmnvalue.ContainerField(path)
	}); err != nil {
		return ct, fmt.Errorf("failed to evaluate ports: %w", err)
	}
	if ct.Env, err = evalEnvSequentially(ctx, ct.Env); err != nil {
		return ct, fmt.Errorf("failed to evaluate env: %w", err)
	}
	if ct.EnvFile, err = evalStringSlice(ctx, ct.EnvFile, "container.env_file", func(path string) cmnvalue.Field {
		return cmnvalue.ContainerField(path)
	}); err != nil {
		return ct, fmt.Errorf("failed to evaluate env_file: %w", err)
	}
	if ct.Env, err = loadEnvFileVars(ctx, ct.EnvFile, ct.Env); err != nil {
		return ct, fmt.Errorf("failed to load env_file: %w", err)
	}
	if ct.Command, err = evalStringSlice(ctx, ct.Command, "container.command", func(path string) cmnvalue.Field {
		return cmnvalue.DirectCommandField(path, cmnvalue.CommandContext{Target: cmnvalue.CommandTargetDocker})
	}); err != nil {
		return ct, fmt.Errorf("failed to evaluate command: %w", err)
	}
	if ct.Shell, err = evalStringSlice(ctx, ct.Shell, "container.shell", func(path string) cmnvalue.Field {
		return cmnvalue.ShellCommandField(path, cmnvalue.CommandContext{Target: cmnvalue.CommandTargetDocker, ShellConfigured: true})
	}); err != nil {
		return ct, fmt.Errorf("failed to evaluate shell: %w", err)
	}

	return ct, nil
}

// evalStringSlice evaluates each string in a slice as a step-owned field.
func evalStringSlice(ctx context.Context, ss []string, path string, fieldForPath func(string) cmnvalue.Field) ([]string, error) {
	if len(ss) == 0 {
		return ss, nil
	}
	result := make([]string, len(ss))
	for i, s := range ss {
		fieldPath := fmt.Sprintf("%s[%d]", path, i)
		evaluated, err := runtime.ResolveString(ctx, s, fieldForPath(fieldPath))
		if err != nil {
			return nil, err
		}
		result[i] = evaluated
	}
	return result, nil
}

// loadEnvFileVars reads each env_file entry and returns the env list extended
// with the file variables. File values are not evaluated further, and
// explicit env entries override file variables for the same key.
func loadEnvFileVars(ctx context.Context, files, env []string) ([]string, error) {
	if len(files) == 0 {
		return env, nil
	}

	rtEnv := runtime.GetEnv(ctx)
	var dagLocation string
	if rtEnv.DAG != nil {
		dagLocation = rtEnv.DAG.Location
	}
	fileVars, err := runtimeenv.LoadEnvFiles(files, rtEnv.WorkingDir, dagLocation)
	if err != nil {
		return nil, err
	}
	return mergeEnvByKey(fileVars, env), nil
}

// evalEnvSequentially evaluates "KEY=VALUE" env entries in order,
// accumulating resolved keys so that later entries can reference earlier
// ones (e.g., B=${A} where A is defined earlier in the same list).
func evalEnvSequentially(ctx context.Context, envs []string) ([]string, error) {
	if len(envs) == 0 {
		return envs, nil
	}
	env := runtime.GetEnv(ctx)
	scope := env.Scope
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, false)
	}
	result := make([]string, 0, len(envs))
	for _, entry := range envs {
		key, rawVal, found := strings.Cut(entry, "=")
		if !found {
			result = append(result, entry)
			continue
		}
		val, err := runtime.ValueResolverWithScope(ctx, scope).String(ctx, rawVal, cmnvalue.ContainerEnvField("container.env."+key))
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", key, err)
		}
		scope = scope.WithEntry(key, val, cmnvalue.EnvSourceStepEnv)
		result = append(result, key+"="+val)
	}
	return result, nil
}

func init() {
	caps := registry.ExecutorCapabilities{
		Command:          true,
		MultipleCommands: true,
		Container:        true,
		Identity:         true,
		WritesOutputFile: true,
		CommandContext: func(ctx context.Context, step ir.Step) cmnvalue.CommandContext {
			return cmnvalue.CommandContext{
				Target:          cmnvalue.CommandTargetDocker,
				ShellConfigured: hasShellConfigured(ctx, step),
			}
		},
		// Env vars are expanded on host before passing to container (default behavior)
		ConfigWarnings: configWarnings,
		OutputFilePath: func(context.Context, ir.Step) string { return NewOutputFilePath() },
	}
	executor.RegisterExecutor("docker", newDocker, nil, caps)
	executor.RegisterExecutor("container", newDocker, nil, caps)
}

func hasShellConfigured(ctx context.Context, step ir.Step) bool {
	if step.Container != nil {
		return cmdutil.HasShellArgs(step.Container.Shell)
	}
	if len(step.ExecutorConfig.Config) > 0 {
		return cmdutil.IsShellValueSet(step.ExecutorConfig.Config["shell"])
	}

	env, ok := runtime.LookupEnv(ctx)
	if ok && env.DAG != nil && env.DAG.Container != nil {
		return cmdutil.HasShellArgs(env.DAG.Container.Shell)
	}

	return false
}
