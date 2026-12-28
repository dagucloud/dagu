// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/sshconn"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"golang.org/x/crypto/ssh"
)

// remoteOutputFilePrefix starts the path of the output file of a step on the
// server. Every POSIX system has /tmp.
const remoteOutputFilePrefix = "/tmp/dagu-output-"

var _ executor.Executor = (*sshExecutor)(nil)

type sshClientCtxKey struct{}

// WithSSHClient creates a new context with client
func WithSSHClient(ctx context.Context, cli *sshconn.Client) context.Context {
	return context.WithValue(ctx, sshClientCtxKey{}, cli)
}

// getSSHClientFromContext retrieves the Client from the context.
func getSSHClientFromContext(ctx context.Context) *sshconn.Client {
	if cli, ok := ctx.Value(sshClientCtxKey{}).(*sshconn.Client); ok {
		return cli
	}
	return nil
}

type sshExecutor struct {
	executorLifecycle
	step      ir.Step
	client    *sshconn.Client
	stdout    io.Writer
	stderr    io.Writer
	shell     string
	shellArgs []string
}

func NewSSHExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	client, err := resolveSSHClient(ctx, step)
	if err != nil {
		return nil, fmt.Errorf("failed to set up ssh step: %w", err)
	}
	if client == nil {
		return nil, fmt.Errorf("ssh configuration is not found")
	}

	shell, shellArgs := resolveShell(step, client)

	return &sshExecutor{
		step:      step,
		client:    client,
		shell:     shell,
		shellArgs: shellArgs,
		stdout:    os.Stdout,
		stderr:    os.Stderr,
	}, nil
}

func (e *sshExecutor) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *sshExecutor) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *sshExecutor) Kill(_ os.Signal) error {
	return e.shutdown(true)
}

func (e *sshExecutor) Run(ctx context.Context) error {
	if len(e.step.Commands) == 0 && e.step.Script == "" {
		return nil
	}

	runCtx, ok := e.begin(ctx)
	if !ok {
		return context.Canceled
	}

	defer func() {
		if closeErr := e.shutdown(false); closeErr != nil {
			logger.Warn(ctx, "SSH cleanup error", tag.Error(closeErr))
		}
	}()

	conn, session, err := e.client.NewSession(runCtx)
	if err != nil {
		return fmt.Errorf("failed to create SSH session: %w", err)
	}

	if !e.registerTransport(conn) {
		_ = session.Close()
		_ = conn.Close()
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	}
	if !e.registerResource(session) {
		_ = session.Close()
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	}

	env := runtime.GetEnv(ctx)
	session.Stdout = e.stdout
	session.Stderr = e.stderr
	session.Stdin = strings.NewReader(e.buildScript(env.ProgramOutputFile))

	err = e.runWithCancellation(runCtx, func() error {
		return session.Run(e.buildShellCommand())
	})
	if ctxErr := runCtx.Err(); ctxErr != nil {
		// The command can still run on the server and write to the file, so
		// the file stays there.
		return ctxErr
	}
	if err != nil {
		if env.ProgramOutputFile != "" {
			e.removeOutputFile(runCtx, conn, env.ProgramOutputFile)
		}
		return fmt.Errorf("ssh execution failed: %w", err)
	}
	if env.ProgramOutputFile == "" {
		return nil
	}
	return e.receiveOutputFile(runCtx, conn, env.ProgramOutputFile, env.OutputFile)
}

// runWithCancellation runs run, and closes the connection to end it when ctx
// ends first.
func (e *sshExecutor) runWithCancellation(ctx context.Context, run func() error) error {
	done := make(chan error, 1)
	go func() {
		done <- run()
	}()

	select {
	case err := <-done:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	case <-ctx.Done():
		// Closing the transport unblocks Session.Wait even when the server keeps
		// the channel open until the remote process exits.
		_ = e.shutdown(true)
		<-done
		return ctx.Err()
	}
}

// receiveOutputFile copies the output file at path on the server to hostPath,
// and removes it from the server.
func (e *sshExecutor) receiveOutputFile(ctx context.Context, conn *ssh.Client, path, hostPath string) error {
	err := e.runWithCancellation(ctx, func() error {
		return e.copyOutputFile(conn, path, hostPath, maxOutputSize(ctx))
	})
	if err == nil || ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("failed to copy %s from the server: %w", runenv.EnvKeyDAGUOutputFile, err)
}

// copyOutputFile copies the file at path on the server to hostPath, up to one
// byte more than limit, and removes the file from the server. It writes
// hostPath only once the whole content has arrived.
func (e *sshExecutor) copyOutputFile(conn *ssh.Client, path, hostPath string, limit int64) error {
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	stdout, err := session.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := executor.NewTailWriter(io.Discard, 0)
	session.Stderr = stderr
	// The shell of the step reads the file, since it can run as another
	// user, such as through sudo. The name goes once the file is open, so
	// the file is removed however the copy ends. The path, on a line of its
	// own, marks where the content starts, after what startup files of the
	// shell print, and exec keeps a logout file from printing after it.
	quoted := cmdutil.ShellQuote(path)
	session.Stdin = strings.NewReader(fmt.Sprintf("{ rm -f %s; printf '\\n%%s\\n' %s; exec cat; } < %s\n", quoted, quoted, quoted))
	if err := session.Start(e.buildShellCommand()); err != nil {
		return err
	}

	content, readErr := readAfterLine(bufio.NewReader(stdout), path, limit+1)
	// One byte over the limit is enough for the parser of the file to reject
	// it, so the rest is never read.
	if readErr != nil || int64(len(content)) <= limit {
		if err := session.Wait(); err != nil {
			// The shell names the reason, such as a missing file.
			if reason := strings.TrimSpace(stderr.Tail()); reason != "" {
				return errors.New(reason)
			}
			return err
		}
		if readErr != nil {
			return readErr
		}
	}
	return os.WriteFile(hostPath, content, 0o600)
}

// readAfterLine skips r up to and including the first line that is line, and
// returns at most limit bytes that follow it.
func readAfterLine(r *bufio.Reader, line string, limit int64) ([]byte, error) {
	for {
		got, err := r.ReadSlice('\n')
		if string(got) == line+"\n" {
			return io.ReadAll(io.LimitReader(r, limit))
		}
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the shell on the server sent no output file")
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

// removeOutputFile removes the output file at path from the server after the
// command failed.
func (e *sshExecutor) removeOutputFile(ctx context.Context, conn *ssh.Client, path string) {
	err := e.runWithCancellation(ctx, func() error {
		session, err := conn.NewSession()
		if err != nil {
			return err
		}
		defer func() { _ = session.Close() }()
		session.Stdin = strings.NewReader("rm -f " + cmdutil.ShellQuote(path) + "\n")
		return session.Run(e.buildShellCommand())
	})
	if err != nil {
		logger.Warn(ctx, "Failed to remove the output file from the SSH server", tag.Error(err))
	}
}

// maxOutputSize returns the max_output_size of the DAG.
func maxOutputSize(ctx context.Context) int64 {
	if rc, ok := runtime.LookupDAGContext(ctx); ok && rc.DAG != nil && rc.DAG.MaxOutputSize > 0 {
		return int64(rc.DAG.MaxOutputSize)
	}
	return ir.DefaultMaxOutputSize
}

// buildShellCommand constructs the shell command string with arguments.
func (e *sshExecutor) buildShellCommand() string {
	return sshconn.ShellCommand(e.shell, e.shellArgs)
}

// buildScript constructs a complete script for SSH execution, wrapped in a function.
// The function wrapper ensures the shell reads all input before execution,
// making it robust against slow networks and buffering issues. Given an
// outputFile, the script creates the output file of the step there and exports
// its path.
func (e *sshExecutor) buildScript(outputFile string) string {
	var body strings.Builder

	if outputFile != "" {
		// The umask makes the file its owner's alone, and noclobber creates it
		// exclusively, so a file put there first is never truncated. The step
		// stops when the file cannot be created.
		fmt.Fprintf(&body, "export %s=%s\n", runenv.EnvKeyDAGUOutputFile, cmdutil.ShellQuote(outputFile))
		fmt.Fprintf(&body, "(umask 077 && set -C && : > \"$%s\") || return\n", runenv.EnvKeyDAGUOutputFile)
	}

	// For SSH execution, only use working directory if explicitly set at step level.
	// DAG-level workingDir is for LOCAL execution and may not exist on the remote host.
	// If step.Dir is empty, run in SSH user's home directory.
	workingDir := e.step.Dir

	// Change to working directory if explicitly specified
	if workingDir != "" {
		fmt.Fprintf(&body, "cd %s || return 1\n", cmdutil.ShellQuote(workingDir))
	}

	// Add error handling (exit on first error)
	body.WriteString("set -e\n")

	// Add script content or commands
	if e.step.Script != "" {
		body.WriteString(e.step.Script)
		if !strings.HasSuffix(e.step.Script, "\n") {
			body.WriteString("\n")
		}
	} else {
		for _, cmd := range e.step.Commands {
			body.WriteString(e.buildCommandString(cmd))
			body.WriteString("\n")
		}
	}

	// Wrap in function - shell MUST read entire body before executing
	return sshconn.Script(body.String())
}

// buildCommandString constructs a command string from a CommandEntry.
// For SSH, we prefer CmdWithArgs (the original command string) so that
// variable references like $HOME are passed through to the remote shell
// without being single-quoted.
func (e *sshExecutor) buildCommandString(cmd ir.CommandEntry) string {
	if cmd.CmdWithArgs != "" {
		return cmd.CmdWithArgs
	}
	if len(cmd.Args) == 0 {
		return cmd.Command
	}
	return cmd.Command + " " + cmdutil.ShellQuoteArgs(cmd.Args)
}

// resolveShell determines the shell to use for remote execution.
// Priority:
// 1. Shell specified in SSH configuration (step-level or DAG-level).
// 2. Shell specified in the step's Shell field.
// 3. /bin/sh as POSIX-compliant fallback.
// Note: DAG-level shell (dag.Shell) is NOT used as it's configured for local execution.
func resolveShell(step ir.Step, client *sshconn.Client) (string, []string) {
	if client != nil && client.Shell != "" {
		return client.Shell, slices.Clone(client.ShellArgs)
	}
	if step.Shell != "" {
		// The step's shell is split into words when the DAG loads, and the
		// words keep their shell syntax, such as ~ and $VAR. They are joined
		// and sent as written, for the server's shell to read.
		return strings.Join(append([]string{step.Shell}, step.ShellArgs...), " "), nil
	}
	return sshconn.DefaultShell, nil
}

func init() {
	caps := registry.ExecutorCapabilities{
		Command:          true,
		MultipleCommands: true,
		Script:           true,
		Shell:            true,
		CommandContext: func(ctx context.Context, step ir.Step) cmnvalue.CommandContext {
			return cmnvalue.CommandContext{
				Target:          cmnvalue.CommandTargetSSH,
				ShellConfigured: hasShellConfigured(ctx, step),
			}
		},
		ScriptContext: func(ctx context.Context, step ir.Step) cmnvalue.CommandContext {
			return cmnvalue.CommandContext{
				Target:          cmnvalue.CommandTargetSSH,
				ShellConfigured: hasShellConfigured(ctx, step),
			}
		},
		// Only a step that declares outputs gets a file on the server, so any
		// other step runs in one session, which matters to a server that
		// forces a command on each session. The random name keeps another
		// user of the server from placing a file or a link there first.
		OutputFilePath: func(_ context.Context, step ir.Step) string {
			if len(step.ValueOutputs()) == 0 {
				return ""
			}
			return remoteOutputFilePrefix + rand.Text()
		},
	}
	executor.RegisterExecutor("ssh", NewSSHExecutor, nil, caps)
}

func hasShellConfigured(ctx context.Context, step ir.Step) bool {
	if config := step.ExecutorConfig.Config; len(config) > 0 {
		if rawShell, ok := config["shell"]; ok {
			if cmdutil.IsShellValueSet(rawShell) {
				return true
			}
		} else if node := nodeConnectionFor(ctx, config); node != nil && strings.TrimSpace(node.cfg.Shell) != "" {
			return true
		}
		return step.Shell != ""
	}
	if cli := getSSHClientFromContext(ctx); cli != nil && cli.Shell != "" {
		return true
	}
	return step.Shell != ""
}
