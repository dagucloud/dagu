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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
)

// beginAgentStep prepares an agent.run step (Spec 103) before the setup of
// its executor, so that the fields of the step resolve with the HOME, the
// TMPDIR and the output file of the process. It returns ctx unchanged and nil
// for another step.
func beginAgentStep(ctx context.Context, node *Node) (context.Context, *sandbox.Step, error) {
	step := node.Step()
	if step.AgentRun == nil {
		return ctx, nil, nil
	}
	env, ok := LookupEnv(ctx)
	if !ok {
		env = NewEnv(ctx, step)
	}
	cfg := config.GetConfig(ctx)
	session, err := sandbox.Begin(ctx, sandbox.Request{
		StepName:    step.Name,
		Sandbox:     step.AgentRun.Sandbox,
		Config:      cfg.Sandbox,
		WorkDir:     GetDAGContext(ctx).RunWorkDir,
		PrivateDir:  GetDAGContext(ctx).RunPrivateDir,
		SearchDirs:  searchDirs(cfg, GetDAGContext(ctx)),
		WorkingDir:  env.WorkingDir,
		OutputLimit: maxOutputSize(ctx),
		ConfigFile:  cfg.Sandbox.File(),
		Log:         node.outputs.stderrLog(),
		Secrets:     RunSecretMatcher(env.Scope),
		// The protections for later steps start with the agent CLI itself
		// (Spec 103).
		OnStart: GetDAGContext(ctx).MarkAgentStepRan,
	})
	if err != nil {
		return ctx, nil, err
	}
	ctx = sandbox.WithStep(ctx, session)
	if home := session.Home(); home != "" {
		env.Scope = env.Scope.WithEntries(map[string]string{"HOME": home, "TMPDIR": home}, cmnvalue.EnvSourceStepEnv)
		ctx = WithEnv(ctx, env)
	}
	if session.Isolated() {
		env, err = shareWebhookPayload(env, GetDAGContext(ctx).WebhookPayloadFile, func(path string) (string, error) {
			return copyWebhookPayload(session, path)
		})
		if err != nil {
			return ctx, nil, errors.Join(err, session.End(ctx))
		}
		ctx = WithEnv(ctx, env)
	}
	return ctx, session, nil
}

// searchDirs returns the folders from the root of the work directories of
// the run down to the folder above its private folder, which hold nothing but
// folders of work directories (Spec 103, "Folders above the work directory").
// The root is paths.dag_run_work_dir, or the one of the project of the run
// when it lies elsewhere. A folder of a project set apart below
// paths.dag_run_work_dir also holds the record of the project, so it is not
// one of them. A private folder outside these roots, such as the folder of a
// bundled run in the temp folder, gets none.
func searchDirs(cfg *config.Config, rCtx Context) []string {
	private := rCtx.RunPrivateDir
	roots := []string{cfg.Paths.DAGRunWorkDir}
	var setApart string
	if root := projectWorkRoot(cfg, rCtx); root != "" && root != cfg.Paths.DAGRunWorkDir {
		if within(cfg.Paths.DAGRunWorkDir, root) {
			setApart = root
		} else {
			roots = append(roots, root)
		}
	}
	for _, root := range roots {
		if root == "" || private == "" || private == root || !within(root, private) {
			continue
		}
		var dirs []string
		for dir := filepath.Dir(private); ; dir = filepath.Dir(dir) {
			if dir != setApart {
				dirs = append(dirs, dir)
			}
			if dir == root {
				return dirs
			}
		}
	}
	return nil
}

// projectWorkRoot returns the root of the work directories of the project of
// the run, or "" for a run without a project.
func projectWorkRoot(cfg *config.Config, rCtx Context) string {
	if rCtx.Project == "" {
		return ""
	}
	paths, err := cfg.ProjectPaths(rCtx.Project)
	if rCtx.Library {
		paths, err = cfg.LibraryPaths(rCtx.Project)
	}
	if err != nil {
		return ""
	}
	return paths.DAGRunWorkDir
}

// within reports whether path is below root, both clean absolute paths.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// shareWebhookPayload points WEBHOOK_PAYLOAD_FILE of an isolated step at a
// copy of payloadFile that share returns: the restricted user cannot enter the
// folder of the file of the worker. Only the file that the run made is shared.
// A WEBHOOK_PAYLOAD_FILE that the workflow set to another path stays as it is,
// so that neither the workflow nor the output of an agent step can name a
// file of the worker for the restricted user to read.
func shareWebhookPayload(env Env, payloadFile string, share func(path string) (string, error)) (Env, error) {
	if payloadFile == "" {
		return env, nil
	}
	if current, _ := env.Scope.Get(runenv.EnvKeyWebhookPayloadFile); current != payloadFile {
		return env, nil
	}
	shared, err := share(payloadFile)
	if err != nil {
		return env, err
	}
	env.Scope = env.Scope.WithEntry(runenv.EnvKeyWebhookPayloadFile, shared, cmnvalue.EnvSourceStepEnv)
	return env, nil
}

// copyWebhookPayload copies payloadFile into a new folder of session, which
// the step's processes can read and cannot change, and returns the copy. The
// folder of an isolated step is in its private folder, which the end of the
// step removes.
func copyWebhookPayload(session *sandbox.Step, payloadFile string) (string, error) {
	dir, _, err := session.ReadOnlyDir("dagu-webhook-")
	if err != nil {
		return "", err
	}
	shared := filepath.Join(dir, "payload")
	if err := copyFile(payloadFile, shared); err != nil {
		return "", fmt.Errorf("copy the webhook payload file: %w", err)
	}
	if err := session.ShareReadOnly(shared); err != nil {
		return "", err
	}
	return shared, nil
}

// copyFile copies the file src to the new file dst, which only its owner can
// read.
func copyFile(src, dst string) (err error) {
	in, err := os.Open(src) //nolint:gosec // The payload file that the run made.
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // A new file in a folder that the worker made.
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}

// withPrivateHome gives a later step of an isolated run, or a step of a child
// run that a sandboxed agent step started, a private HOME when the restricted
// user can write or replace the HOME of the worker or an XDG folder (Spec
// 103, "Protections for later steps"). Then a file that an agent step
// planted there, such as a git config with hooks, does not reach the later
// step. The step log names the private HOME and the reason.
// The caller calls the returned function at the end of the step, which
// removes the private HOME.
func withPrivateHome(ctx context.Context, node *Node) (context.Context, func(), error) {
	cfg := config.GetConfig(ctx).Sandbox
	if !isolatedRun(ctx) && !sandbox.InSandboxedStep(ctx) {
		return ctx, func() {}, nil
	}
	env, ok := LookupEnv(ctx)
	if !ok {
		env = NewEnv(ctx, node.Step())
	}
	home, _ := env.Scope.Get("HOME")
	private, err := sandbox.MakePrivateHome(cfg, GetDAGContext(ctx).RunWorkDir, env.WorkingDir, home, env.Scope.Get)
	if err != nil {
		return ctx, nil, fmt.Errorf("step %q: make a private HOME: %w", node.Step().Name, err)
	}
	if private == nil {
		return ctx, func() {}, nil
	}
	sandbox.WriteLine(node.outputs.stderrLog(), sandbox.PrivateHomeLine(private))
	env.Scope = env.Scope.WithEntries(private.Env, cmnvalue.EnvSourceStepEnv)
	return WithEnv(ctx, env), func() {
		if err := private.Remove(); err != nil {
			logger.Warn(ctx, "Failed to remove the private HOME of a step", tag.Step(node.Name()), tag.Error(err))
		}
	}, nil
}

// hasAgentStep reports whether the run of ctx has an agent step.
func hasAgentStep(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return ok && rCtx.HasAgentStep
}

// isolatedRun reports whether the run has an agent.run step with sandbox:
// true and the configuration has a restricted user.
func isolatedRun(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return ok && rCtx.HasSandboxedStep && config.GetConfig(ctx).Sandbox.Mode == config.SandboxModeUser
}

// shareRunFolder holds the private folder of an isolated run shared, so that
// a sandboxed agent step of another process on it ends first
// (sandbox.ShareFolder). It returns the func that releases the folder.
func shareRunFolder(ctx context.Context) (func(), error) {
	if !isolatedRun(ctx) {
		return func() {}, nil
	}
	unlock, err := sandbox.ShareFolder(ctx, GetDAGContext(ctx).RunPrivateDir, io.Discard)
	if err != nil {
		return func() {}, err
	}
	return unlock, nil
}

// gatedStep reports whether the step takes a place in the gate of its run. A
// foreach step does not: its item bodies are steps of the run, which take
// their own places. A human task runs no process. A call or parallel step
// takes a place for as long as its child runs run, since a child run has a
// gate of its own.
func gatedStep(step ir.Step) bool {
	return step.Foreach == nil && step.HumanTask == nil
}

// enterStepGate takes the place of the node in the gate of its run (Spec 103,
// "Isolation", rule 1). In a run with a sandboxed agent step, that step holds
// the run alone, and another step waits for its end.
// It returns the function that gives the place back. An error is the end of
// ctx or a work directory that was not given back safely.
func enterStepGate(ctx context.Context, node *Node) (func(), error) {
	if !isolatedRun(ctx) {
		return func() {}, checkWorkDir(ctx)
	}
	if !gatedStep(node.Step()) {
		return func() {}, nil
	}
	gate := GetDAGContext(ctx).StepGate
	log := node.outputs.stderrLog()
	if run := node.Step().AgentRun; run != nil && run.Sandbox {
		// The marker of a sandboxed agent step of another process on the
		// private folder stays until that step ends. sandbox.Begin checks the
		// markers once it holds the lock of the folder.
		return gate.Write(ctx, func() { sandbox.WriteLine(log, sandbox.WaitingRunLine) })
	}
	leave, err := gate.Read(ctx, func() { sandbox.WriteLine(log, sandbox.WaitingAgentLine) })
	return unlessUnsafeWorkDir(ctx, leave, err)
}

// enterReaderGate takes the place of a reader in the gate for the code of a
// node that Dagu runs itself, such as its preconditions, also for an agent
// step.
func enterReaderGate(ctx context.Context, node *Node) (func(), error) {
	if !isolatedRun(ctx) {
		return func() {}, checkWorkDir(ctx)
	}
	log := node.outputs.stderrLog()
	leave, err := GetDAGContext(ctx).StepGate.Read(ctx, func() { sandbox.WriteLine(log, sandbox.WaitingAgentLine) })
	if err != nil {
		return nil, err
	}
	if run := node.Step().AgentRun; run != nil && run.Sandbox {
		// The marker of a sandboxed agent step of another process on the
		// private folder stays until that step ends. The check and the code
		// of the node hold the folder shared; sandbox.Begin holds it alone.
		unlock, err := sandbox.ShareFolder(ctx, GetDAGContext(ctx).RunPrivateDir, log)
		if err != nil {
			leave()
			return nil, err
		}
		leaveGate := leave
		leave = func() {
			unlock()
			leaveGate()
		}
	}
	return unlessUnsafeWorkDir(ctx, leave, nil)
}

// unlessUnsafeWorkDir gives back a place of the gate when the work directory
// of the run was not given back safely.
func unlessUnsafeWorkDir(ctx context.Context, leave func(), err error) (func(), error) {
	if err != nil {
		return nil, err
	}
	if err := checkWorkDir(ctx); err != nil {
		leave()
		return nil, err
	}
	return leave, nil
}

// checkWorkDir fails a step of a run with an agent step while the work
// directory of the run is not known to be safe: an agent step got it and no
// restore made it safe again (Spec 103, "Isolation"). A step of an isolated
// run checks once it holds its place in the gate, after the end of the
// sandboxed agent step that held the run.
func checkWorkDir(ctx context.Context) error {
	if !hasAgentStep(ctx) {
		return nil
	}
	return sandbox.CheckWorkDir(GetDAGContext(ctx).RunWorkDir)
}

// OpenStepFile opens a file that Dagu reads or writes for a step, such as a
// redirect of stdout or the file of stdin. Once an agent step of the run
// has started, a path in the work directory of the run cannot pass a symbolic
// link, which the agent step could have made to a file of the worker
// (Spec 103). In a child run that an agent step started, the same holds
// for the work directory of the run of that step.
func OpenStepFile(ctx context.Context, path string, flags int, perm os.FileMode) (*os.File, error) {
	agentRan, release := holdAgentStart(ctx)
	defer release()
	return openStepFile(ctx, agentRan, path, flags, perm)
}

// openStepFile is OpenStepFile for a caller that holds the start of an agent
// CLI of the run, so that no agent starts between the check and the open.
// agentRan is what the hold reported; the record is not read again.
func openStepFile(ctx context.Context, agentRan bool, path string, flags int, perm os.FileMode) (*os.File, error) {
	var workDirs []string
	if workDir, ok := sandbox.ParentWorkDir(ctx); ok {
		workDirs = append(workDirs, workDir)
	}
	if rCtx, ok := LookupDAGContext(ctx); ok && agentRan {
		workDirs = append(workDirs, rCtx.RunWorkDir)
	}
	for _, workDir := range workDirs {
		if inWorkDir(workDir, path) {
			return sandbox.OpenWorkFile(workDir, path, flags, perm)
		}
	}
	return os.OpenFile(path, flags, perm) // #nosec G304 -- the path comes from the workflow.
}

// inWorkDir reports whether path is below workDir, as written or with the
// links of workDir resolved.
func inWorkDir(workDir, path string) bool {
	if workDir == "" {
		return false
	}
	dirs := []string{workDir}
	if real, err := filepath.EvalSymlinks(workDir); err == nil {
		dirs = append(dirs, real)
	}
	for _, dir := range dirs {
		rel, err := filepath.Rel(dir, path)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// holdAgentStart keeps an agent CLI of the run of ctx from starting until the
// returned func is called, and reports whether one had started.
func holdAgentStart(ctx context.Context) (agentRan bool, release func()) {
	rCtx, ok := LookupDAGContext(ctx)
	if !ok {
		return false, func() {}
	}
	return rCtx.HoldAgentStart()
}

// RunSecretMatcher returns the matcher of the values of the secrets of the
// run that scope holds, withheld ones included: the one test of whether a
// text holds a secret at the boundary of an agent step (Spec 103). It returns
// nil when the run has none.
func RunSecretMatcher(scope *cmnvalue.EnvScope) *masking.Masker {
	if scope == nil {
		return nil
	}
	var values []string
	for _, value := range scope.AllSecrets() {
		if value != "" {
			values = append(values, value)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return masking.NewValueMasker(values)
}

// guardedStepFiles reports whether the step files of ctx open through
// OpenStepFile: in a run once an agent step of it has started, and in a
// child run that an agent step started.
func guardedStepFiles(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return stepFilesGuarded(ctx, ok && rCtx.AgentStepRan())
}

// stepFilesGuarded is guardedStepFiles for a caller that already knows
// whether an agent CLI of the run has started.
func stepFilesGuarded(ctx context.Context, agentRan bool) bool {
	_, childOfAgent := sandbox.ParentWorkDir(ctx)
	return agentRan || childOfAgent
}
