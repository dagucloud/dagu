// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sandbox runs an agent step (Spec 103, "The sandbox of an agent
// step").
//
// In each process, the process of an agent step gets no variable whose
// name starts with DAGU_, except DAGU_OUTPUT_FILE. A step with sandbox: true
// also runs with isolation as the restricted user of the host.
//
// Begin prepares the step and End ends it. Between the two calls, each
// process of the step starts through StartManagedProcess.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
)

// ErrRunAborted marks an error of a sandboxed agent step after which the run
// stops: a process of the restricted user survives, or a git folder changed.
// Dagu cannot give a safe work directory to a later step.
var ErrRunAborted = errors.New("the run stops")

// SandboxOffLine is the line of the step log of a step without sandbox: true.
const SandboxOffLine = "sandbox: off (this step runs as the Dagu user)"

// WaitingLine is the line of the step log while the step waits for the end of
// another sandboxed agent step.
const WaitingLine = "sandbox: waiting for the restricted user"

// WaitingRunLine is the line of the step log while a sandboxed agent step
// waits for the end of the other running steps of its run.
const WaitingRunLine = "sandbox: waiting for the end of the other steps of the run"

// WaitingAgentLine is the line of the step log while a step waits for the end
// of a sandboxed agent step of its run.
const WaitingAgentLine = "sandbox: waiting for the end of the sandboxed agent step"

// WriteLine writes one line to a step log.
func WriteLine(w io.Writer, line string) { writeLine(w, line) }

// systemVarPrefix is the prefix of the variables that the process of an agent
// step does not get.
const systemVarPrefix = "DAGU_"

// Request describes one agent step for Begin.
type Request struct {
	// StepName names the step in the errors.
	StepName string
	// Sandbox reports that the step sets sandbox: true and runs with
	// isolation.
	Sandbox bool
	// Config is the block sandbox of the configuration.
	Config config.SandboxConfig
	// WorkDir is the work directory of the run (DAG_RUN_WORK_DIR).
	WorkDir string
	// PrivateDir is the private folder of the run: the folder directly above
	// WorkDir, of the user of the worker, which holds files of the run only.
	// Only the restricted user of the step can pass it during an isolated
	// step. An isolated step fails without it.
	PrivateDir string
	// ManagedRoot is the root of the work directories that Dagu makes for
	// its runs (paths.dag_run_work_dir). A folder of a run below it can get
	// an ACL entry during the step that lets only the restricted user pass
	// it, so that the restricted user can reach the work directory.
	ManagedRoot string
	// WorkingDir is the working directory of the step. It must be in WorkDir.
	WorkingDir string
	// OutputLimit is the size limit of the output file.
	OutputLimit int64
	// ConfigFile is the configuration file that the process read, or where
	// it looked for one when it read none (config.SandboxConfig.File). The
	// error of a step with sandbox: true on a host without a sandbox names it.
	ConfigFile string
	// LockDir is the data directory of Dagu. Its folder sandbox holds the
	// lock file of the host when /run/dagu is not available.
	LockDir string
	// Log is the step log for the lines of this package.
	Log io.Writer
	// Secrets finds the values of the secrets of the run. A process of the
	// step does not start while a variable of its final environment, after
	// isolation set HOME, TMPDIR and the output file, holds one. Nil finds
	// none.
	Secrets *masking.Masker
	// OnStart is called once, right before the first process of the step
	// starts. Nil calls nothing.
	OnStart func()
}

// Step is one agent step between Begin and End.
type Step struct {
	name    string
	iso     *isolation
	secrets *masking.Masker
	onStart func()
	started sync.Once

	endOnce sync.Once
	endErr  error
}

type stepKey struct{}

// ancestorKey marks a context inside an isolated step, also in a child run
// that the step starts.
type ancestorKey struct{}

// WithStep returns ctx with the agent step.
func WithStep(ctx context.Context, step *Step) context.Context {
	ctx = context.WithValue(ctx, stepKey{}, step)
	if step.Isolated() {
		ctx = context.WithValue(ctx, ancestorKey{}, step.name)
	}
	return ctx
}

// InSandboxedStep reports whether ctx is inside an isolated step, also in a
// child run that the step starts.
func InSandboxedStep(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	_, ok := ctx.Value(ancestorKey{}).(string)
	return ok
}

// childRunKey holds the work directory of the run of the agent step that
// started a child run.
type childRunKey struct{}

// ForChildRun returns ctx for a child run that an agent step starts, such
// as a DAG tool of the tool bridge. workDir is the work directory of the run
// of the agent step. The child run runs outside the sandbox: its processes
// do not get the rules of the agent step. An agent step of the child run still
// cannot get isolation, because the parent step holds the restricted user.
func ForChildRun(ctx context.Context, workDir string) context.Context {
	if FromContext(ctx) == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, childRunKey{}, workDir)
	return context.WithValue(ctx, stepKey{}, (*Step)(nil))
}

// ParentWorkDir returns the work directory of the run of the agent step
// that started the child run of ctx, and false outside such a child run. The
// agent step can change that directory while the child run runs, so the steps
// of the child run get the protections of a later step of a run with an agent
// step.
func ParentWorkDir(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	workDir, ok := ctx.Value(childRunKey{}).(string)
	return workDir, ok
}

// FromContext returns the agent step of ctx, or nil for another step.
func FromContext(ctx context.Context) *Step {
	if ctx == nil {
		return nil
	}
	step, _ := ctx.Value(stepKey{}).(*Step)
	return step
}

// Begin prepares an agent step. Inside an isolated step, such as in a
// child run of its tool call, it fails the step. Without req.Sandbox, it
// writes SandboxOffLine to the step log and the step runs without isolation.
// With req.Sandbox, the step runs with isolation as the restricted user, and
// fails before it starts on a host without a sandbox. A failure of the
// isolation fails the step.
func Begin(ctx context.Context, req Request) (*Step, error) {
	if parent, ok := ctx.Value(ancestorKey{}).(string); ok {
		// The parent step holds the restricted user until it ends, and the
		// agent of the parent chose the input of this step.
		return nil, fmt.Errorf("agent step %q cannot run inside the sandboxed agent step %q", req.StepName, parent)
	}
	step := &Step{name: req.StepName, secrets: req.Secrets, onStart: req.OnStart}
	if !req.Sandbox {
		writeLine(req.Log, SandboxOffLine)
		return step, nil
	}
	if req.Config.Mode != config.SandboxModeUser {
		return nil, noSandboxError(req.StepName, req.ConfigFile)
	}
	if !separateUser(req.Config) {
		// Begin stops each process of the restricted user: with these IDs, it
		// would stop the processes of the worker.
		return nil, fmt.Errorf("agent step %q: %w", req.StepName, errNotSeparateUser)
	}
	return isolate(ctx, req, step)
}

// noSandboxError is the error of a step with sandbox: true on a host without
// a sandbox. It names the configuration file configFile, and is one line,
// since a step error shows on one line in the status of a run.
func noSandboxError(stepName, configFile string) error {
	where := "the configuration file"
	if configFile != "" {
		where = strconv.Quote(configFile)
	}
	return fmt.Errorf(`agent step %q: with.sandbox: true needs a sandbox on this host: set "sandbox: {mode: user}" in %s on Linux, or set with.sandbox: false`,
		stepName, where)
}

// CheckWorkerSandbox runs the checks of CheckLocalSandbox for a worker that
// runs at most maxActiveRuns runs at once, before it enrolls or polls, on its
// range config.SandboxConfig.WorkerRange. A check of the range also names
// worker.max_active_runs.
func CheckWorkerSandbox(cfg *config.Config, maxActiveRuns int) (SandboxResult, error) {
	size := uint64(1)
	if maxActiveRuns > 1 {
		size = uint64(maxActiveRuns) //nolint:gosec // positive
	}
	rangeOf := func() (config.SandboxRange, error) { return cfg.Sandbox.WorkerRange(maxActiveRuns) }
	return checkSandbox(cfg.Sandbox.Mode, idRange{first: cfg.Sandbox.UID, size: size}, rangeOf, usableBy(cfg.Paths.DataDir))
}

// CheckLocalSandbox checks, before a process that is not a worker runs steps
// itself, that it can run agent steps with the sandbox of cfg. With
// sandbox.mode: user, its range of restricted users
// (config.SandboxConfig.LocalRange) must hold no ID of the process, and the
// process must meet the prerequisites of isolation, use every ID of the range
// as a user ID and a group ID, and switch to the first ID, which needs Linux.
// The switch is not tried while an isolated step holds the first ID: the
// result is then incomplete. Another mode needs no check. The error names
// the failed check, and a check of the range names the range and
// sandbox.uid.
func CheckLocalSandbox(cfg *config.Config) (SandboxResult, error) {
	return checkSandbox(cfg.Sandbox.Mode, idRange{first: cfg.Sandbox.UID, size: 1}, cfg.Sandbox.LocalRange, usableBy(cfg.Paths.DataDir))
}

// SandboxResult is the result of a sandbox check.
type SandboxResult struct {
	// Range is the range of restricted users that was checked. It is empty
	// without one, or when the range itself failed.
	Range config.SandboxRange
	// Incomplete reports a check that passed without trying the switch,
	// because an isolated step of a Dagu process held the restricted user.
	// A run can start on it; a diagnostic cannot report success.
	Incomplete bool
}

// idRange is a range of user IDs by its numbers alone.
type idRange struct {
	first uint32
	size  uint64
}

// rangeCheck is the check of one idRange in this process. mu makes
// concurrent checks of the range wait for one another, so that a range
// passes its checks once.
type rangeCheck struct {
	mu     sync.Mutex
	passed *SandboxResult
}

// rangeChecks holds a *rangeCheck for each idRange checked in this process.
// The IDs and the privileges of a process do not change, and the switch
// starts a process, so a range that passed is not checked again.
var rangeChecks sync.Map

// checkSandbox checks for mode the range ids: rangeOf checks it against the
// IDs of the process, then use checks that the process can use it and
// reports whether that check is complete. A complete pass is kept for the
// process.
func checkSandbox(mode config.SandboxMode, ids idRange, rangeOf func() (config.SandboxRange, error), use func(config.SandboxRange) (bool, error)) (SandboxResult, error) {
	if mode != config.SandboxModeUser {
		return SandboxResult{}, nil
	}
	entry, _ := rangeChecks.LoadOrStore(ids, &rangeCheck{})
	check := entry.(*rangeCheck)
	check.mu.Lock()
	defer check.mu.Unlock()
	if check.passed != nil {
		return *check.passed, nil
	}
	checked, err := rangeOf()
	if err != nil {
		return SandboxResult{}, sandboxCheckError(mode, err)
	}
	complete, err := use(checked)
	result := SandboxResult{Range: checked, Incomplete: !complete}
	if err != nil {
		return SandboxResult{Range: checked}, sandboxCheckError(mode, err)
	}
	if complete {
		check.passed = &result
	}
	return result, nil
}

// usableBy returns the check that the process can use a range of restricted
// users, with the lock of the restricted user in the data directory dataDir.
// The check is not complete when it could not try the switch.
func usableBy(dataDir string) func(config.SandboxRange) (bool, error) {
	return func(ids config.SandboxRange) (bool, error) {
		if err := checkIsolationSupport(); err != nil {
			return false, err
		}
		if err := checkIDMaps(os.DirFS(procSelf), ids); err != nil {
			return false, err
		}
		// The process uses the first ID of the range as its restricted user,
		// whose group ID is its user ID.
		probed, err := probeSwitch(ids.First, dataDir)
		if err != nil {
			return false, fmt.Errorf("the range of restricted user IDs %s: %w", ids, err)
		}
		return probed, nil
	}
}

// sandboxCheckError is the error of a failed check of the sandbox of mode.
func sandboxCheckError(mode config.SandboxMode, err error) error {
	return fmt.Errorf("sandbox.mode is %q, but a sandboxed agent step cannot run as the restricted user: %w", mode, err)
}

// MakeRunTempDir makes a new folder in the temp folder for the private
// folder of a run, with pattern as os.MkdirTemp takes it, and returns it with
// the func that removes it. With sandbox.mode: user on Linux, no other user
// may be able to rename or replace the temp folder or a folder above it, each
// a folder of root or of the user of the worker that no other user can write,
// or a sticky folder, as /tmp is (Spec 103, "Isolation", rule 3). The folder
// is then made in the checked temp folder, and the removal goes through it and
// follows no link. Otherwise remove removes the folder.
func MakeRunTempDir(cfg config.SandboxConfig, pattern string, remove func(string) error) (string, func() error, error) {
	if cfg.Mode == config.SandboxModeUser {
		dir, removeDir, err := makeCheckedTempDir(pattern)
		if err != nil {
			return "", nil, fmt.Errorf("sandbox.mode is %q: %w", cfg.Mode, err)
		}
		if dir != "" {
			return dir, removeDir, nil
		}
	}
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error { return remove(dir) }, nil
}

// errNotSeparateUser is the error of a restricted user that is the user ID 0
// or has an ID of the worker user.
var errNotSeparateUser = errors.New("sandbox.uid must not be 0 or an ID of the worker user")

// separateUser reports whether the restricted user of cfg, whose group ID is
// its user ID, is neither the ID 0 nor the user ID or the group ID of the
// worker. The IDs compare as the 32 bits that the kernel uses.
func separateUser(cfg config.SandboxConfig) bool {
	return cfg.UID != 0 && cfg.UID != idBits(os.Geteuid()) && cfg.UID != idBits(os.Getegid())
}

// idBits returns the 32 bits of an ID that os gives as an int, which is
// negative for an ID above 2147483647 where int has 32 bits.
func idBits(id int) uint32 {
	return uint32(id) //nolint:gosec // keeps the 32 bits of the ID
}

// Isolated reports whether the step runs as the restricted user.
func (s *Step) Isolated() bool {
	return s != nil && s.iso != nil
}

// Home returns the HOME and TMPDIR of the process of an isolated step, or ""
// without isolation.
func (s *Step) Home() string {
	if !s.Isolated() {
		return ""
	}
	return s.iso.home
}

// OutputFile returns the file of DAGU_OUTPUT_FILE that the process of the step
// writes. With isolation, it is a file of the restricted user, and End copies
// it to target before Dagu reads the outputs. Without isolation, it is target.
func (s *Step) OutputFile(target string) string {
	if !s.Isolated() || target == "" {
		return target
	}
	return s.iso.setOutputTarget(target)
}

// End ends the step after a success, a failure, a timeout or a stop. With
// isolation, it stops each process of the restricted user, gives the work
// directory back to the user of the worker, and copies the output file. It
// runs once; a later call returns the first result.
func (s *Step) End(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.endOnce.Do(func() {
		if s.iso != nil {
			s.endErr = s.iso.end(context.WithoutCancel(ctx))
		}
	})
	return s.endErr
}

// StartManagedProcess starts cmd as cmdutil.StartManagedProcess does. For an
// agent step in ctx, it first applies the rules of the step to cmd: the
// variables, and with isolation the user, the group, HOME, TMPDIR, the output
// file and the place of the working directory.
func StartManagedProcess(ctx context.Context, cmd *exec.Cmd) (*cmdutil.ManagedProcess, error) {
	step := FromContext(ctx)
	if step == nil || cmd == nil {
		if cmd != nil && gitSafetyFrom(ctx) {
			// Environ also gives the variables that a nil Env inherits.
			cmd.Env = WithGitSafety(cmd.Environ())
		}
		return cmdutil.StartManagedProcess(cmd)
	}
	release, err := step.prepare(cmd)
	if err != nil {
		return nil, err
	}
	if step.onStart != nil {
		step.started.Do(step.onStart)
	}
	process, err := cmdutil.StartManagedProcess(cmd)
	release()
	if err != nil {
		if step.iso != nil {
			step.iso.abandon()
		}
		return nil, err
	}
	if step.iso != nil {
		if err := step.iso.started(process.PID()); err != nil {
			// A process that left the process group can hold the pipes of cmd
			// until End stops it, and End runs only after this returns: the wait
			// goes on alone after one second. cmd.WaitDelay cannot bound it:
			// os/exec reads that field from its own goroutine once the context
			// of cmd ends.
			waited := make(chan struct{})
			go func() {
				defer close(waited)
				_ = process.Wait()
				_ = process.Release()
			}()
			select {
			case <-waited:
			case <-time.After(time.Second):
			}
			return nil, err
		}
	}
	return process, nil
}

// prepare applies the rules of the step to cmd before it starts. The caller
// calls release once the start returns.
func (s *Step) prepare(cmd *exec.Cmd) (release func(), err error) {
	env := filterEnv(cmd.Env)
	if s.iso == nil {
		if err := s.checkEnv(env); err != nil {
			return nil, err
		}
		cmd.Env = env
		return func() {}, nil
	}
	return s.iso.prepare(cmd, env, s.checkEnv)
}

// checkEnv fails when a variable of env, the final environment of a process
// of the step, holds the value of a secret of the run. The error names the
// variable and never the value.
func (s *Step) checkEnv(env []string) error {
	if s.secrets == nil {
		return nil
	}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if s.secrets.Matches(value) {
			return fmt.Errorf("agent step %q: the variable %s that the process needs holds the value of a secret of the run; the process does not start", s.name, key)
		}
	}
	return nil
}

// filterEnv returns the variables without those whose names start with DAGU_,
// except DAGU_OUTPUT_FILE. It never returns nil, so that a process never
// inherits the variables of Dagu.
func filterEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), systemVarPrefix) && key != runenv.EnvKeyDAGUOutputFile {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// setEnv returns env with key set to value, once.
func setEnv(env []string, key, value string) []string {
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if name == key {
			continue
		}
		result = append(result, entry)
	}
	return append(result, key+"="+value)
}

// handoffSuffix ends the name of the file next to the work directory that
// exists from the handoff of the work directory until a restore makes it safe.
const handoffSuffix = ".sandbox-handoff"

// handoffMarker returns the path of the marker of the work directory: next to
// it in the folder that holds it once the links resolve, where an isolated
// step makes the marker.
func handoffMarker(workDir string) (string, error) {
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	} else if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(dir, filepath.Base(abs))
	}
	return abs + handoffSuffix, nil
}

// notGivenBack is the error of a work directory whose marker exists.
func notGivenBack(workDir, marker string) error {
	return fmt.Errorf("the work directory %s was given to the restricted user and not given back safely: "+
		"remove the work directory and the file %s: %w", workDir, marker, ErrRunAborted)
}

// CheckWorkDir fails when the restricted user got the work directory of a run
// and no restore made it safe again: the process stopped during a sandboxed
// agent step, or the restore stopped the run. Each step of the run then fails,
// in any process, until the operator removes the work directory. The error
// wraps ErrRunAborted.
func CheckWorkDir(workDir string) error {
	if strings.TrimSpace(workDir) == "" {
		return nil
	}
	marker, err := handoffMarker(workDir)
	if err != nil {
		return fmt.Errorf("resolve the work directory %s: %w", workDir, err)
	}
	// An earlier release made the marker next to the work directory as the
	// path names it, also when that path is a link.
	lexical, err := filepath.Abs(workDir)
	if err != nil {
		return fmt.Errorf("resolve the work directory %s: %w", workDir, err)
	}
	for _, path := range []string{marker, lexical + handoffSuffix} {
		_, err = os.Lstat(path)
		switch {
		case err == nil:
			return notGivenBack(workDir, path)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("read %s: %w: %w", path, err, ErrRunAborted)
		}
	}
	return nil
}

// TempDir makes a new empty folder that only the user of the step's processes
// can use, and returns it with the func that removes it. With isolation, the
// folder is in the HOME of the step and belongs to the restricted user. A
// step without isolation, and a step that is not an agent step (a nil Step),
// get a folder in the temp folder of the system.
func (s *Step) TempDir(pattern string) (dir string, remove func() error, err error) {
	if s.Isolated() {
		return s.iso.tempDir(pattern)
	}
	dir, err = os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error { return removeOwnDir(dir) }, nil
}

// WorkTempDir makes a new empty folder in the work directory of the run that
// the process of an isolated step can use as its working directory, and
// returns it with the func that removes it. The folder belongs to the
// restricted user. A step without isolation, and a step that is not an agent
// step (a nil Step), get "" and a func that removes nothing: their processes
// can use a working directory anywhere.
func (s *Step) WorkTempDir(pattern string) (dir string, remove func() error, err error) {
	if !s.Isolated() {
		return "", func() error { return nil }, nil
	}
	return s.iso.workTempDir(pattern)
}

// ReadOnlyDir makes a new empty folder for files that the worker writes for
// the step's processes, which they can read and cannot write, rename, or
// replace, and returns it with the func that removes it. With isolation, the
// folder is in the private folder of the step and belongs to the user of the
// worker. A step without isolation, and a step that is not an agent step (a
// nil Step), get a folder in the temp folder of the system.
func (s *Step) ReadOnlyDir(pattern string) (dir string, remove func() error, err error) {
	if s.Isolated() {
		return s.iso.readOnlyDir(pattern)
	}
	dir, err = os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error { return removeOwnDir(dir) }, nil
}

// removeOwnDir removes dir, a folder of the process's own user, also when a
// process left a folder in it that its owner cannot write or read.
func removeOwnDir(dir string) error {
	if fileutil.RemoveAll(dir) == nil {
		return nil
	}
	// WalkDir passes each folder to the func before it reads the folder.
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700) //nolint:gosec // a folder of the step's own user
		}
		return nil
	})
	return fileutil.RemoveAll(dir)
}

// ShareReadOnly lets the restricted user read and run the regular file at path
// and not write it; only the worker and the members of the restricted group
// can read it. Without isolation, it does nothing.
func (s *Step) ShareReadOnly(path string) error {
	if !s.Isolated() {
		return nil
	}
	return s.iso.shareReadOnly(path)
}

// ShareReadOnlyTree lets the restricted user read each folder and regular file
// of the tree at dir, a folder that ReadOnlyDir made, and change none of them;
// only the worker and the members of the restricted group can read them. No
// file gets the execute permission. The end of ctx stops the share with its
// error. Without isolation, it does nothing.
func (s *Step) ShareReadOnlyTree(ctx context.Context, dir string) error {
	if !s.Isolated() {
		return nil
	}
	return s.iso.shareReadOnlyTree(ctx, dir)
}

func writeLine(w io.Writer, line string) {
	if w == nil {
		return
	}
	_, _ = io.WriteString(w, line+"\n")
}
