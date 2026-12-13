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
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// beginUntrustedStep prepares an agent.run step (Spec 103) before the setup of
// its executor, so that the fields of the step resolve with the HOME, the
// TMPDIR and the output file of the process. It returns ctx unchanged and nil
// for another step.
func beginUntrustedStep(ctx context.Context, node *Node) (context.Context, *untrusted.Step, error) {
	step := node.Step()
	if step.AgentRun == nil {
		return ctx, nil, nil
	}
	env, ok := LookupEnv(ctx)
	if !ok {
		env = NewEnv(ctx, step)
	}
	cfg := config.GetConfig(ctx)
	session, err := untrusted.Begin(ctx, untrusted.Request{
		StepName:    step.Name,
		Sandbox:     step.AgentRun.Sandbox,
		Config:      cfg.Sandbox,
		WorkDir:     GetDAGContext(ctx).RunWorkDir,
		PrivateDir:  GetDAGContext(ctx).RunPrivateDir,
		ManagedRoot: cfg.Paths.DAGRunWorkDir,
		WorkingDir:  env.WorkingDir,
		OutputLimit: maxOutputSize(ctx),
		ConfigFile:  cfg.Sandbox.File(),
		LockDir:     cfg.Paths.DataDir,
		Log:         node.outputs.stderrLog(),
		Secrets:     RunSecretMatcher(env.Scope),
		// The protections for later steps start with the agent CLI itself
		// (Spec 103).
		OnStart: GetDAGContext(ctx).MarkAgentStepRan,
	})
	if err != nil {
		return ctx, nil, err
	}
	ctx = untrusted.WithStep(ctx, session)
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

// shareWebhookPayload points WEBHOOK_PAYLOAD_FILE of an isolated step at a
// copy of payloadFile that share returns: the restricted user cannot enter the
// folder of the file of the worker. Only the file that the run made is shared.
// A WEBHOOK_PAYLOAD_FILE that the workflow set to another path stays as it is,
// so that neither the workflow nor the output of an untrusted step can name a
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
func copyWebhookPayload(session *untrusted.Step, payloadFile string) (string, error) {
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

// withTrustedHome gives a trusted step of an isolated run, or of a child run
// that a sandboxed agent step started, a private HOME when the restricted
// user can write or replace the HOME of the worker or an XDG folder (Spec
// 103, "Protections for later steps"). Then a file that an untrusted step
// planted there, such as a git config with hooks, does not reach the trusted
// step. The step log names the private HOME and the reason.
// The caller calls the returned function at the end of the step, which
// removes the private HOME.
func withTrustedHome(ctx context.Context, node *Node) (context.Context, func(), error) {
	cfg := config.GetConfig(ctx).Sandbox
	if !isolatedRun(ctx) && !untrusted.InSandboxedStep(ctx) {
		return ctx, func() {}, nil
	}
	env, ok := LookupEnv(ctx)
	if !ok {
		env = NewEnv(ctx, node.Step())
	}
	home, _ := env.Scope.Get("HOME")
	// The group ID of the restricted user is its user ID.
	private, err := untrusted.TrustedHome(cfg.UID, cfg.UID, GetDAGContext(ctx).RunWorkDir, env.WorkingDir, home, env.Scope.Get)
	if err != nil {
		return ctx, nil, fmt.Errorf("step %q: make a private HOME for a trusted step: %w", node.Step().Name, err)
	}
	if private == nil {
		return ctx, func() {}, nil
	}
	untrusted.WriteLine(node.outputs.stderrLog(), untrusted.PrivateHomeLine(private))
	env.Scope = env.Scope.WithEntries(private.Env, cmnvalue.EnvSourceStepEnv)
	return WithEnv(ctx, env), func() {
		if err := private.Remove(); err != nil {
			logger.Warn(ctx, "Failed to remove the private HOME of a trusted step", tag.Step(node.Name()), tag.Error(err))
		}
	}, nil
}

// untrustedRun reports whether the run of ctx has an untrusted step.
func untrustedRun(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return ok && rCtx.HasUntrustedStep
}

// isolatedRun reports whether the run has an agent.run step with sandbox:
// true and the configuration has a restricted user.
func isolatedRun(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return ok && rCtx.HasSandboxedStep && config.GetConfig(ctx).Sandbox.Mode == config.SandboxModeUser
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
// "Isolation", rule 1). In a run with an isolated untrusted step, an
// untrusted step holds the run alone, and a trusted step waits for its end.
// It returns the function that gives the place back. An error is the end of
// ctx, the stop of the isolation of the process, or a work directory that was
// not given back safely.
func enterStepGate(ctx context.Context, node *Node) (func(), error) {
	if !isolatedRun(ctx) {
		return func() {}, checkWorkDir(ctx)
	}
	if !gatedStep(node.Step()) {
		return func() {}, nil
	}
	if err := untrusted.Poisoned(); err != nil {
		return nil, err
	}
	gate := GetDAGContext(ctx).StepGate
	log := node.outputs.stderrLog()
	var leave func()
	var err error
	if run := node.Step().AgentRun; run != nil && run.Sandbox {
		leave, err = unlessPoisoned(gate.Write(ctx, func() { untrusted.WriteLine(log, untrusted.WaitingRunLine) }))
	} else {
		leave, err = unlessPoisoned(gate.Read(ctx, func() { untrusted.WriteLine(log, untrusted.WaitingTrustedLine) }))
	}
	return unlessUnsafeWorkDir(ctx, leave, err)
}

// enterTrustedGate takes a place of a trusted reader for the trusted code of a
// node, such as its preconditions, also for an untrusted step.
func enterTrustedGate(ctx context.Context, node *Node) (func(), error) {
	if !isolatedRun(ctx) {
		return func() {}, checkWorkDir(ctx)
	}
	if err := untrusted.Poisoned(); err != nil {
		return nil, err
	}
	log := node.outputs.stderrLog()
	leave, err := unlessPoisoned(GetDAGContext(ctx).StepGate.Read(ctx, func() { untrusted.WriteLine(log, untrusted.WaitingTrustedLine) }))
	return unlessUnsafeWorkDir(ctx, leave, err)
}

// unlessPoisoned gives back a place of the gate when the isolation of the
// process stopped while the node waited: the step that held the gate can have
// failed its End.
func unlessPoisoned(leave func(), err error) (func(), error) {
	if err != nil {
		return nil, err
	}
	if err := untrusted.Poisoned(); err != nil {
		leave()
		return nil, err
	}
	return leave, nil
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

// checkWorkDir fails a step of a run with an untrusted step while the work
// directory of the run is not known to be safe: an untrusted step got it and no
// restore made it safe again (Spec 103, "Isolation"). A step of an isolated
// run checks once it holds its place in the gate, after the end of the
// untrusted step that held the run.
func checkWorkDir(ctx context.Context) error {
	if !untrustedRun(ctx) {
		return nil
	}
	return untrusted.CheckWorkDir(GetDAGContext(ctx).RunWorkDir)
}

// OpenStepFile opens a file that Dagu reads or writes for a step, such as a
// redirect of stdout or the file of stdin. Once an untrusted step of the run
// has started, a path in the work directory of the run cannot pass a symbolic
// link, which the untrusted step could have made to a file of the worker
// (Spec 103). In a child run that an untrusted step started, the same holds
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
	if workDir, ok := untrusted.ParentWorkDir(ctx); ok {
		workDirs = append(workDirs, workDir)
	}
	if rCtx, ok := LookupDAGContext(ctx); ok && agentRan {
		workDirs = append(workDirs, rCtx.RunWorkDir)
	}
	for _, workDir := range workDirs {
		if inWorkDir(workDir, path) {
			return untrusted.OpenWorkFile(workDir, path, flags, perm)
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
// OpenStepFile: in a run once an untrusted step of it has started, and in a
// child run that an untrusted step started.
func guardedStepFiles(ctx context.Context) bool {
	rCtx, ok := LookupDAGContext(ctx)
	return stepFilesGuarded(ctx, ok && rCtx.AgentStepRan())
}

// stepFilesGuarded is guardedStepFiles for a caller that already knows
// whether an agent CLI of the run has started.
func stepFilesGuarded(ctx context.Context, agentRan bool) bool {
	_, childOfUntrusted := untrusted.ParentWorkDir(ctx)
	return agentRan || childOfUntrusted
}
