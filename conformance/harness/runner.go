// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/stretchr/testify/require"
)

// Runner executes Dagu commands against an isolated conformance test project.
type Runner struct {
	t   *testing.T
	dir string
	// commandTimeout replaces the platform default budget when set.
	commandTimeout time.Duration
	// binary replaces the configured Dagu binary when set.
	binary string
}

// Result captures a completed Dagu command invocation.
type Result struct {
	t        *testing.T
	exitCode int
	stdout   string
	stderr   string
}

// Process is a running Dagu command.
type Process struct {
	t        *testing.T
	proc     *cmdutil.ManagedProcess
	done     chan struct{}
	stdout   *lockedBuffer
	stderr   *lockedBuffer
	err      error
	stopOnce sync.Once
}

// lockedBuffer is a buffer that a test can read while the command still writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Output returns what the command wrote to stdout and stderr until now. It is safe to call
// while the command runs.
func (p *Process) Output() string {
	return p.stdout.String() + p.stderr.String()
}

// Stdout returns what the command wrote to stdout until now. It is safe to
// call while the command runs.
func (p *Process) Stdout() string {
	return p.stdout.String()
}

// ExitCode returns the command's process exit code.
func (r *Result) ExitCode() int {
	return r.exitCode
}

// Stdout returns the command's standard output.
func (r *Result) Stdout() string {
	return r.stdout
}

// Stderr returns the command's standard error.
func (r *Result) Stderr() string {
	return r.stderr
}

const defaultCommandTimeout = 30 * time.Second

func defaultCommandTimeoutForPlatform() time.Duration {
	if runtime.GOOS == "windows" {
		return defaultCommandTimeout * 3
	}
	return defaultCommandTimeout
}

// WaitTimeout returns the budget for polling until an expected state is
// observed. It matches the budget a single command gets: the platform default,
// or DAGU_CONFORMANCE_COMMAND_TIMEOUT when set.
func WaitTimeout(t *testing.T) time.Duration {
	t.Helper()
	return commandTimeout(t)
}

// NewRunner creates an isolated project seeded with package-local testdata,
// or an empty one for a package without testdata.
func NewRunner(t *testing.T) *Runner {
	t.Helper()

	r := &Runner{
		t:   t,
		dir: t.TempDir(),
	}
	if err := os.CopyFS(r.dir, os.DirFS("testdata")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatalf("copying testdata: %v", err)
	}
	return r
}

// InDir returns a runner whose commands run in dir, an absolute directory,
// instead of the isolated project.
func (r *Runner) InDir(dir string) *Runner {
	clone := *r
	clone.dir = dir
	return &clone
}

// WithCommandTimeout gives each of the runner's commands timeout instead of
// the platform default, for commands that start slow subsystems such as a
// browser. DAGU_CONFORMANCE_COMMAND_TIMEOUT still takes precedence.
func (r *Runner) WithCommandTimeout(timeout time.Duration) *Runner {
	r.commandTimeout = timeout
	return r
}

// WithBinary returns a runner whose commands run the Dagu binary at path
// instead of the configured one.
func (r *Runner) WithBinary(path string) *Runner {
	clone := *r
	clone.binary = path
	return &clone
}

// CopyBinary places the configured Dagu binary in dir and returns its path
// there, for behavior that depends on the folder of the executable. The
// binary is large, so it is linked when dir is on the same volume.
func CopyBinary(t *testing.T, dir string) string {
	t.Helper()

	// A link to a symlink would still run the binary from its own folder.
	src, err := filepath.EvalSymlinks(daguBinary(t))
	if err != nil {
		t.Fatalf("resolving DAGU_BIN: %v", err)
	}
	dst := filepath.Join(dir, filepath.Base(src))
	if err := os.Link(src, dst); err == nil {
		return dst
	}
	in, err := os.Open(src) //nolint:gosec // src is the configured test binary
	if err != nil {
		t.Fatalf("opening DAGU_BIN %q: %v", src, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700) //nolint:gosec // dst is in the test's directory
	if err != nil {
		t.Fatalf("creating %q: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copying DAGU_BIN to %q: %v", dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("closing %q: %v", dst, err)
	}
	return dst
}

// Run executes the configured Dagu binary inside the isolated project.
func (r *Runner) Run(args ...string) *Result {
	r.t.Helper()
	return r.run(nil, nil, nil, args...)
}

// RunWithEnv executes the configured Dagu binary with extra environment entries.
func (r *Runner) RunWithEnv(env []string, args ...string) *Result {
	r.t.Helper()
	return r.run(env, nil, nil, args...)
}

// RunWithStdout executes the configured Dagu binary with extra environment
// entries and its standard output going to stdout, such as a pipe the test
// closed. The result holds no standard output.
func (r *Runner) RunWithStdout(env []string, stdout io.Writer, args ...string) *Result {
	r.t.Helper()
	return r.run(env, nil, stdout, args...)
}

// RunWithStdin executes the configured Dagu binary with the supplied input and
// extra environment entries. The caller retains ownership of stdin.
func (r *Runner) RunWithStdin(env []string, stdin io.Reader, args ...string) *Result {
	r.t.Helper()
	return r.run(env, stdin, nil, args...)
}

// StartWithEnv starts the configured Dagu binary and returns without waiting.
func (r *Runner) StartWithEnv(env []string, args ...string) *Process {
	r.t.Helper()
	return r.start(env, nil, nil, args...)
}

// StartWithStdin starts the configured Dagu binary with stdin as its
// standard input and returns without waiting. The caller retains ownership
// of stdin. A file, rather than a reader, lets the command's exit end the
// wait for it whether or not stdin reaches its end.
func (r *Runner) StartWithStdin(env []string, stdin *os.File, args ...string) *Process {
	r.t.Helper()
	return r.start(env, stdin, nil, args...)
}

// StartWithFiles is StartWithStdin that also passes extra, from file
// descriptor 3 on, as exec.Cmd.ExtraFiles does. Windows does not support it.
func (r *Runner) StartWithFiles(env []string, stdin *os.File, extra []*os.File, args ...string) *Process {
	r.t.Helper()
	return r.start(env, stdin, extra, args...)
}

// Command returns a command of the configured Dagu binary in the isolated
// project, with the isolated environment and env, for a test that sets its
// standard files or process attributes itself, and starts and waits for it.
func (r *Runner) Command(env []string, args ...string) *exec.Cmd {
	r.t.Helper()
	// Binary-level tests intentionally execute the configured Dagu binary.
	cmd := exec.Command(r.binaryPath(), args...) //nolint:gosec
	cmd.Dir = r.dir
	cmd.Env = appendEnv(append(isolatedEnv(r.t), "PWD="+r.dir), env...)
	return cmd
}

func (r *Runner) start(env []string, stdin *os.File, extra []*os.File, args ...string) *Process {
	r.t.Helper()

	stdout := &lockedBuffer{}
	stderr := &lockedBuffer{}
	cmd := r.Command(env, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.ExtraFiles = extra
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	proc, err := cmdutil.StartManagedProcess(cmd)
	if err != nil {
		r.t.Fatalf("starting dagu %s: %v", strings.Join(args, " "), err)
	}

	process := &Process{
		t:      r.t,
		proc:   proc,
		done:   make(chan struct{}),
		stdout: stdout,
		stderr: stderr,
	}
	go func() {
		process.err = proc.Wait()
		_ = proc.Release()
		close(process.done)
	}()
	r.t.Cleanup(func() {
		process.Stop()
	})
	return process
}

// Test service ports come from below the default ephemeral port ranges of
// Linux (32768 and up), macOS, and Windows (49152 and up). The kernel hands
// out ports in those ranges to outgoing connections and port-0 binds, so a
// port found free there can be taken by any connection on the machine before
// the service binds it.
const (
	servicePortMin = 10000
	servicePortMax = 32000
	// servicePortAttempts bounds the search for a port no one has bound.
	servicePortAttempts = 100
)

// FreePort returns a loopback TCP port, outside the ephemeral range, that is
// free for a test service to bind. No other FreePort call, in this process
// or in another test process, returns the port until t ends.
func FreePort(t *testing.T) int {
	t.Helper()
	for range servicePortAttempts {
		port := servicePortMin + rand.IntN(servicePortMax-servicePortMin) //nolint:gosec // Spreads test ports; needs no unpredictability.
		address := fmt.Sprintf("127.0.0.1:%d", port)
		// The service binds the port only after it starts, and test packages
		// run side by side, so two tests could each find the same port free
		// and one would reach the other's service. A UDP socket on the same
		// number marks the port as taken: no TCP service contends for it,
		// and the system frees it even when the test process is killed.
		reservation, err := net.ListenPacket("udp", address)
		if err != nil {
			continue
		}
		listener, err := net.Listen("tcp", address)
		if err != nil {
			_ = reservation.Close()
			continue
		}
		t.Cleanup(func() { _ = reservation.Close() })
		if err := listener.Close(); err != nil {
			t.Fatalf("releasing TCP port: %v", err)
		}
		return port
	}
	t.Fatalf("no free TCP port between %d and %d", servicePortMin, servicePortMax)
	return 0
}

// Done is closed after the command exits.
func (p *Process) Done() <-chan struct{} {
	return p.done
}

// Stop terminates the command and waits for it to exit. A graceful shutdown
// is requested first so the managed process can reap children and settle
// persisted state before its temp directory is removed; teardown falls back
// to a force kill of the process group if the process does not exit within
// the grace window.
func (p *Process) Stop() {
	p.t.Helper()
	p.stopOnce.Do(func() {
		_, _ = p.proc.Stop(cmdutil.StopRequest{
			Intent: cmdutil.GracefulTermination(nil),
			Reason: cmdutil.StopReasonShutdown,
		})
		select {
		case <-p.done:
			return
		case <-time.After(stopGracePeriod):
		}
		_, _ = p.proc.Stop(cmdutil.StopRequest{
			Intent: cmdutil.ForceTermination(),
			Reason: cmdutil.StopReasonShutdown,
		})
	})
	<-p.done
}

// Kill ends the command at once, without the graceful shutdown Stop requests,
// and waits for it to exit.
func (p *Process) Kill() {
	p.t.Helper()
	_, _ = p.proc.Stop(cmdutil.StopRequest{
		Intent: cmdutil.ForceTermination(),
		Reason: cmdutil.StopReasonShutdown,
	})
	<-p.done
}

// stopGracePeriod bounds how long a managed process gets to shut down
// gracefully before its process group is force-killed.
const stopGracePeriod = 5 * time.Second

// PID returns the command's process ID.
func (p *Process) PID() int {
	return p.proc.PID()
}

// ExitCode returns the process exit code after the command exits.
func (p *Process) ExitCode() int {
	p.t.Helper()
	<-p.done
	if exitErr, ok := errors.AsType[*exec.ExitError](p.err); ok {
		return exitErr.ExitCode()
	}
	if p.err != nil {
		p.t.Fatalf("waiting for command: %v", p.err)
	}
	return 0
}

// FailureOutput returns captured output after the command exits.
func (p *Process) FailureOutput() string {
	p.t.Helper()
	select {
	case <-p.done:
		return fmt.Sprintf("error: %v\nstdout:\n%s\nstderr:\n%s", p.err, p.stdout.String(), p.stderr.String())
	default:
		return "process is still running"
	}
}

func (r *Runner) run(extraEnv []string, stdin io.Reader, stdoutTo io.Writer, args ...string) *Result {
	r.t.Helper()

	timeout := commandTimeout(r.t)
	if r.commandTimeout > 0 && os.Getenv("DAGU_CONFORMANCE_COMMAND_TIMEOUT") == "" {
		timeout = r.commandTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	// Binary-level tests intentionally execute the configured Dagu binary.
	cmd := exec.CommandContext(ctx, r.binaryPath(), args...) //nolint:gosec
	cmd.Dir = r.dir
	cmd.Env = appendEnv(append(isolatedEnv(r.t), "PWD="+r.dir), extraEnv...)
	cmd.Stdin = stdin
	cmd.Stdout = &stdout
	if stdoutTo != nil {
		cmd.Stdout = stdoutTo
	}
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() != nil {
		r.t.Fatalf(
			"dagu command timed out after %s: dagu %s\nstdout:\n%s\nstderr:\n%s",
			timeout,
			strings.Join(args, " "),
			stdout.String(),
			stderr.String(),
		)
	}

	exitCode := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			r.t.Fatalf("running dagu %s: %v", strings.Join(args, " "), err)
		}
		exitCode = exitErr.ExitCode()
	}

	return &Result{
		t:        r.t,
		exitCode: exitCode,
		stdout:   stdout.String(),
		stderr:   stderr.String(),
	}
}

func appendEnv(env []string, extra ...string) []string {
	result := append([]string(nil), env...)
	for _, entry := range extra {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			result = removeEnvKey(result, key)
		}
		result = append(result, entry)
	}
	return result
}

func removeEnvKey(env []string, key string) []string {
	result := env[:0]
	for _, entry := range env {
		entryKey, _, ok := strings.Cut(entry, "=")
		if ok && sameEnvKey(entryKey, key) {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func sameEnvKey(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// ExpectNoFile fails the test when name exists in the isolated project.
func (r *Runner) ExpectNoFile(name string) {
	r.t.Helper()

	path := r.projectPath(name)
	if _, err := os.Stat(path); err == nil {
		r.t.Fatalf("expected %s to be absent", name)
	} else if !os.IsNotExist(err) {
		r.t.Fatalf("checking %s: %v", name, err)
	}
}

// ExpectFileContent fails the test when name does not contain content.
func (r *Runner) ExpectFileContent(name string, content string) {
	r.t.Helper()

	path := r.projectPath(name)
	actual, err := os.ReadFile(path) // #nosec G304 -- projectPath confines test fixture paths to the temp project.
	if err != nil {
		r.t.Fatalf("reading %s: %v", name, err)
	}
	require.Equal(r.t, content, string(actual))
}

// ExpectTextFileContent fails the test when content differs after CRLF normalization.
func (r *Runner) ExpectTextFileContent(name string, content string) {
	r.t.Helper()

	path := r.projectPath(name)
	actual, err := os.ReadFile(path) // #nosec G304 -- projectPath confines test fixture paths to the temp project.
	if err != nil {
		r.t.Fatalf("reading %s: %v", name, err)
	}
	require.Equal(r.t, normalizeText(content), normalizeText(string(actual)))
}

func normalizeText(content string) string {
	return strings.ReplaceAll(content, "\r\n", "\n")
}

// ExpectFileContains fails the test when name lacks any required text.
func (r *Runner) ExpectFileContains(name string, parts ...string) {
	r.t.Helper()

	path := r.projectPath(name)
	actual, err := os.ReadFile(path) // #nosec G304 -- projectPath confines test fixture paths to the temp project.
	if err != nil {
		r.t.Fatalf("reading %s: %v", name, err)
	}
	for _, part := range parts {
		require.Contains(r.t, string(actual), part)
	}
}

// ExpectFileNotContains fails the test when name contains any forbidden text.
func (r *Runner) ExpectFileNotContains(name string, parts ...string) {
	r.t.Helper()

	path := r.projectPath(name)
	actual, err := os.ReadFile(path) // #nosec G304 -- projectPath confines test fixture paths to the temp project.
	if err != nil {
		r.t.Fatalf("reading %s: %v", name, err)
	}
	for _, part := range parts {
		require.NotContains(r.t, string(actual), part)
	}
}

// ExpectGlobFileContent fails unless exactly one project-local file matches pattern and contains content.
func (r *Runner) ExpectGlobFileContent(pattern string, content string) {
	r.t.Helper()

	matches, err := r.projectGlob(pattern)
	if err != nil {
		r.t.Fatalf("matching %s: %v", pattern, err)
	}
	if len(matches) != 1 {
		relMatches := make([]string, 0, len(matches))
		for _, match := range matches {
			rel, relErr := filepath.Rel(r.dir, match)
			if relErr != nil {
				relMatches = append(relMatches, match)
				continue
			}
			relMatches = append(relMatches, filepath.ToSlash(rel))
		}
		r.t.Fatalf("expected one match for %s, got %d: %s", pattern, len(matches), strings.Join(relMatches, ", "))
	}

	actual, err := os.ReadFile(matches[0]) // #nosec G304 -- projectGlob confines test fixture paths to the temp project.
	if err != nil {
		r.t.Fatalf("reading %s: %v", pattern, err)
	}
	require.Equal(r.t, content, string(actual))
}

// Mkdir creates a directory in the isolated project.
func (r *Runner) Mkdir(name string) {
	r.t.Helper()

	path := r.projectPath(name)
	if err := os.MkdirAll(path, 0o750); err != nil {
		r.t.Fatalf("creating %s: %v", name, err)
	}
}

// WriteFile writes a regular file in the isolated project.
func (r *Runner) WriteFile(name string, content string) {
	r.writeFile(name, content, 0o644)
}

// WriteExecutable writes an executable file in the isolated project.
func (r *Runner) WriteExecutable(name string, content string) {
	r.writeFile(name, content, 0o755)
}

// ProjectPath returns an absolute path inside the isolated project.
func (r *Runner) ProjectPath(name string) string {
	r.t.Helper()
	return r.projectPath(name)
}

func (r *Runner) writeFile(name string, content string, perm os.FileMode) {
	r.t.Helper()

	path := r.projectPath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		r.t.Fatalf("creating parent for %s: %v", name, err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		r.t.Fatalf("writing %s: %v", name, err)
	}
}

func (r *Runner) projectPath(name string) string {
	r.t.Helper()

	cleaned := filepath.Clean(filepath.FromSlash(name))
	if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
		r.t.Fatalf("project path %q escapes test project", name)
	}
	return filepath.Join(r.dir, cleaned)
}

func (r *Runner) projectGlob(pattern string) ([]string, error) {
	r.t.Helper()

	cleaned := filepath.Clean(filepath.FromSlash(pattern))
	if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(os.PathSeparator)) {
		r.t.Fatalf("project glob %q escapes test project", pattern)
	}
	return filepath.Glob(filepath.Join(r.dir, cleaned))
}

// ExpectExitCode fails the test when the command exit code differs.
func (r *Result) ExpectExitCode(code int) {
	r.t.Helper()

	require.Equal(r.t, code, r.exitCode, "stdout:\n%s\nstderr:\n%s", r.stdout, r.stderr)
}

// ExpectNonZeroExitCode fails the test when the command succeeds.
func (r *Result) ExpectNonZeroExitCode() {
	r.t.Helper()

	require.NotEqual(r.t, 0, r.exitCode, "stdout:\n%s\nstderr:\n%s", r.stdout, r.stderr)
}

// ExpectStdout fails the test when stdout differs.
func (r *Result) ExpectStdout(stdout string) {
	r.t.Helper()

	require.Equal(r.t, stdout, r.stdout)
}

// ExpectStdoutNotContains fails the test when stdout contains forbidden text.
func (r *Result) ExpectStdoutNotContains(parts ...string) {
	r.t.Helper()

	for _, part := range parts {
		require.NotContains(r.t, r.stdout, part)
	}
}

// ExpectStderr fails the test when stderr differs.
func (r *Result) ExpectStderr(stderr string) {
	r.t.Helper()

	require.Equal(r.t, stderr, r.stderr)
}

// ExpectStderrNotEmpty fails the test when stderr is empty.
func (r *Result) ExpectStderrNotEmpty() {
	r.t.Helper()

	require.NotEmpty(r.t, r.stderr)
}

// ExpectStderrContains fails the test when stderr lacks any required text.
func (r *Result) ExpectStderrContains(parts ...string) {
	r.t.Helper()

	for _, part := range parts {
		require.Contains(r.t, r.stderr, part, "exit code: %d\nstdout:\n%s\nstderr:\n%s", r.exitCode, r.stdout, r.stderr)
	}
}

// ExpectStderrNotContains fails the test when stderr contains forbidden text.
func (r *Result) ExpectStderrNotContains(parts ...string) {
	r.t.Helper()

	for _, part := range parts {
		require.NotContains(r.t, r.stderr, part)
	}
}

func commandTimeout(t *testing.T) time.Duration {
	t.Helper()

	raw := os.Getenv("DAGU_CONFORMANCE_COMMAND_TIMEOUT")
	if raw == "" {
		return defaultCommandTimeoutForPlatform()
	}

	timeout, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("invalid DAGU_CONFORMANCE_COMMAND_TIMEOUT %q: %v", raw, err)
	}
	if timeout <= 0 {
		t.Fatalf("invalid DAGU_CONFORMANCE_COMMAND_TIMEOUT %q: must be positive", raw)
	}
	return timeout
}

// Binary returns the configured Dagu binary, from DAGU_BIN.
func Binary(t *testing.T) string {
	t.Helper()
	return daguBinary(t)
}

// testHooksTag is the build tag of the hooks that some tests need in the
// binary, such as where it finds the Desktop folder. Releases never set it.
const testHooksTag = "dagu_desktop_test"

// RequireTestHooks fails unless binary has the hooks for tests, as `make
// conformance` and CI build it.
func RequireTestHooks(binary string) error {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return fmt.Errorf("reading the build of DAGU_BIN: %w", err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && slices.Contains(strings.Split(setting.Value, ","), testHooksTag) {
			return nil
		}
	}
	return errors.New("DAGU_BIN was built without -tags " + testHooksTag + ", so it lacks the hooks that this test needs")
}

func (r *Runner) binaryPath() string {
	r.t.Helper()
	if r.binary != "" {
		return r.binary
	}
	return daguBinary(r.t)
}

func daguBinary(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("DAGU_BIN")
	if bin == "" {
		t.Fatal("DAGU_BIN is required to run binary-level conformance tests")
	}

	if filepath.IsAbs(bin) {
		return statBinary(t, bin)
	}

	if !hasPathSeparator(bin) {
		path, err := exec.LookPath(bin)
		if err != nil {
			t.Fatalf("resolving DAGU_BIN %q: %v", bin, err)
		}
		return path
	}

	return resolveRelativeBinary(t, bin)
}

func hasPathSeparator(path string) bool {
	return strings.Contains(path, "/") || strings.Contains(path, `\`)
}

func statBinary(t *testing.T, path string) string {
	t.Helper()

	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolving DAGU_BIN %q: %v", path, err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("checking DAGU_BIN %q: %v", abs, err)
	}
	return abs
}

func resolveRelativeBinary(t *testing.T, path string) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolving working directory: %v", err)
	}

	for {
		candidate := filepath.Join(wd, path)
		if _, err := os.Stat(candidate); err == nil { // #nosec G703 -- DAGU_BIN is the configured test binary path.
			return statBinary(t, candidate)
		}

		parent := filepath.Dir(wd)
		if parent == wd {
			break
		}
		wd = parent
	}

	return statBinary(t, path)
}

func isolatedEnv(t *testing.T) []string {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "home")
	config := filepath.Join(root, "xdg")
	if err := os.MkdirAll(config, 0o750); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}

	env := make([]string, 0, len(os.Environ())+8)
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(key, "DAGU_") || isolatedEnvKey(key) {
			continue
		}
		env = append(env, entry)
	}

	env = append(env,
		"CI=1",
		"NO_COLOR=1",
		"DAGU_AUTH_MODE=none",
		// A scheduler serves its health check on a fixed port by default, so
		// tests that start schedulers side by side turn it off; a test that
		// needs it sets a port of its own.
		"DAGU_SCHEDULER_PORT=0",
		"DAGU_HOME="+filepath.Join(root, "dagu"),
		"DAGU_SKIP_EXAMPLES=true",
		"HOME="+home,
		"XDG_CONFIG_HOME="+config,
		"APPDATA="+filepath.Join(root, "appdata"),
		"USERPROFILE="+home,
	)
	if runtime.GOOS == "windows" {
		// Most conformance fixtures use POSIX shell snippets. GitHub-hosted
		// Windows runners provide Bash through Git for Windows; Windows-specific
		// suites can override this default with RunWithEnv.
		env = append(env, "DAGU_DEFAULT_SHELL=bash")
	}

	return env
}

func isolatedEnvKey(key string) bool {
	switch key {
	case "APPDATA", "HOME", "PWD", "USERPROFILE", "XDG_CONFIG_HOME":
		return true
	default:
		return false
	}
}
