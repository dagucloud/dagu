// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Errors for condition evaluation
var (
	ErrConditionNotMet = fmt.Errorf("condition was not met")

	// errConditionInterrupted marks an evaluation cut short by workflow abort
	// or timeout. The owning DAG or step follows that outcome instead of
	// treating the result as not met or failed.
	errConditionInterrupted = errors.New("condition check interrupted")
)

// Back-fill messages for conditions that passed while a sibling decided the
// outcome. The wording mirrors how the owner is reported: a not-met condition
// skips it, while an evaluation error fails it.
const (
	ErrMsgOtherConditionNotMet = "other condition was not met"
	ErrMsgOtherConditionFailed = "other condition failed to evaluate"
)

// errScriptedNotMet is the outcome of a condition that a ConditionOverride
// scripts as not met.
var errScriptedNotMet = fmt.Errorf("%w: scripted as not met", ErrConditionNotMet)

// ConditionOverride scripts, for a workflow test, the conditions that would
// run a command (see ir.Condition.RunsCommand), and bounds the steps that
// repeat without a limit. Each scripted outcome holds after negate applies.
// Every other condition evaluates as written.
type ConditionOverride interface {
	// DAGPrecondition returns whether the DAG-level preconditions that run a
	// command are met, or nil when they run as written.
	DAGPrecondition() *bool
	// Precondition returns whether the step's preconditions that run a
	// command are met, or nil when they run as written. LifecycleHandler
	// reports from ctx whether the step is a lifecycle handler.
	Precondition(ctx context.Context, step ir.Step) *bool
	// RepeatCondition returns whether the step's repeat condition, when it
	// runs a command, is met after the step's latest execution, or nil when
	// it runs as written.
	RepeatCondition(step ir.Step) *bool
	// ContinuousLimit returns how many executions a step that repeats
	// without a limit runs before it stops, or false when it repeats as
	// written. A limit of 0 stops the run with an UnboundedRepeatError
	// before the step starts.
	ContinuousLimit(step ir.Step) (limit int, ok bool)
}

// EvaluateConditions evaluates conditions and returns their runtime results.
func EvaluateConditions(ctx context.Context, shell []string, conditions []*ir.Condition) ([]ir.ConditionResult, error) {
	return evaluateConditions(ctx, shell, conditions, nil)
}

// evaluateConditions is EvaluateConditions with every condition that runs a
// command taking the outcome scripted holds, when it is not nil.
func evaluateConditions(ctx context.Context, shell []string, conditions []*ir.Condition, scripted *bool) ([]ir.ConditionResult, error) {
	results := conditionResults(conditions)
	var lastErr, evalErr error

	for i := range conditions {
		if err := evalScriptedCondition(ctx, shell, conditions[i], scripted); err != nil {
			results[i].Error = err.Error()
			lastErr = err
			if evalErr == nil && !errors.Is(err, ErrConditionNotMet) {
				evalErr = err
			}
			logConditionFailure(ctx, conditions[i], err)
		}
	}

	if lastErr != nil {
		siblingErr := ErrMsgOtherConditionNotMet
		if evalErr != nil {
			siblingErr = ErrMsgOtherConditionFailed
		}
		for i := range results {
			if results[i].Error != "" {
				continue
			}
			results[i].Error = siblingErr
		}
	}

	// An evaluation error outranks a not-met condition regardless of the order
	// they appear in, so that a broken gate fails the owning DAG or step
	// instead of being downgraded to a skip by a later mismatch.
	err := lastErr
	if evalErr != nil {
		err = evalErr
	}

	// A context that ended during evaluation means abort or timeout cut the
	// checks short, whatever each condition reported.
	if err != nil && ctx.Err() != nil && !errors.Is(err, errConditionInterrupted) {
		err = fmt.Errorf("%w: %w", errConditionInterrupted, ctx.Err())
	}

	return results, err
}

// logConditionFailure logs a failed condition under the field it was authored
// in, so the run log names each failing condition. Checks cut short by abort or
// timeout are not logged, as the interruption decides the outcome.
func logConditionFailure(ctx context.Context, c *ir.Condition, err error) {
	if ctx.Err() != nil {
		return
	}
	field := tag.String("condition", c.Condition)
	if c.Eval != "" {
		field = tag.String("eval", c.Eval)
	}
	msg := "Condition failed to evaluate"
	if errors.Is(err, ErrConditionNotMet) {
		msg = "Condition was not met"
	}
	logger.Info(ctx, msg, field, tag.Error(err))
}

func conditionResults(conditions []*ir.Condition) []ir.ConditionResult {
	if len(conditions) == 0 {
		return nil
	}
	results := make([]ir.ConditionResult, len(conditions))
	for i, condition := range conditions {
		if condition != nil {
			results[i].Condition = *condition
		}
	}
	return results
}

// EvalCondition evaluates the condition and returns the actual value.
// It returns an error if the evaluation failed or the condition is invalid.
// If c.Negate is true, the result is inverted: the condition passes when it
// would normally fail, and vice versa. The run's secrets are masked in the
// returned error.
func EvalCondition(ctx context.Context, shell []string, c *ir.Condition) error {
	return maskConditionError(ctx, evalCondition(ctx, shell, c))
}

// evalScriptedCondition returns the outcome scripted holds for a condition
// that runs a command, without running it, and evaluates any other
// condition.
func evalScriptedCondition(ctx context.Context, shell []string, c *ir.Condition, scripted *bool) error {
	if scripted == nil || !c.RunsCommand() {
		return EvalCondition(ctx, shell, c)
	}
	if *scripted {
		return nil
	}
	return errScriptedNotMet
}

func evalCondition(ctx context.Context, shell []string, c *ir.Condition) error {
	var err error
	switch {
	case len(c.ExpectedPatterns()) > 0 && (c.Condition != "" || c.Eval != ""):
		err = matchCondition(ctx, shell, c)
	case c.Eval != "":
		err = fmt.Errorf("expected is required when eval is set")

	default:
		err = evalCommand(ctx, shell, c)
	}

	// Apply negation if needed
	if c.Negate {
		if err == nil {
			return fmt.Errorf("%w: condition matched but negate is true", ErrConditionNotMet)
		}
		// Only invert logical "not met" failures; keep evaluation/runtime errors.
		if errors.Is(err, ErrConditionNotMet) {
			return nil
		}
		// Evaluation or runtime error - don't swallow it
		return err
	}

	return err
}

// maskedConditionError is a condition error whose message has the run's
// secrets masked. The original error stays reachable for errors.Is.
type maskedConditionError struct {
	msg string
	err error
}

func (e *maskedConditionError) Error() string { return e.msg }

func (e *maskedConditionError) Unwrap() error { return e.err }

// maskConditionError masks the run's secrets in err, as condition errors quote
// resolved values and are logged and persisted with the run. Values are quoted
// with %q, so the escaped form of each secret is masked too.
func maskConditionError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	rCtx, ok := LookupDAGContext(ctx)
	if !ok {
		return err
	}
	var secrets []string
	for name, value := range rCtx.EnvScope.AllSecrets() {
		secrets = append(secrets, name+"="+value)
		if quoted := strconv.Quote(value); quoted[1:len(quoted)-1] != value {
			secrets = append(secrets, name+"="+quoted[1:len(quoted)-1])
		}
	}
	msg := masking.NewMasker(masking.SourcedEnvVars{Secrets: secrets}).MaskString(err.Error())
	if msg == err.Error() {
		return err
	}
	return &maskedConditionError{msg: msg, err: err}
}

// matchCondition evaluates the condition and checks if it matches any of the
// expected patterns. It returns an error if the condition was not met.
func matchCondition(ctx context.Context, shell []string, c *ir.Condition) error {
	raw := c.Condition
	field := cmnvalue.ConditionRuntimeValueField("condition")
	if c.Eval != "" {
		raw = c.Eval
		field = cmnvalue.ConditionEvalField("eval")
		ctx = conditionEvalContext(ctx, shell)
	}

	evaluatedVal, err := resolveRuntimeString(ctx, raw, field)
	if err != nil {
		return fmt.Errorf("failed to evaluate the value: Error=%w", err)
	}

	patterns := c.ExpectedPatterns()
	var textPatterns []string
	numericMatched := false
	for _, pattern := range patterns {
		if !stringutil.HasNumericPrefix(pattern) {
			textPatterns = append(textPatterns, pattern)
			continue
		}
		// Every numeric pattern is evaluated even after one matches, so a
		// pattern that cannot be evaluated fails the check regardless of order.
		err := matchNumericCondition(ctx, pattern, evaluatedVal)
		switch {
		case err == nil:
			numericMatched = true
		case !errors.Is(err, ErrConditionNotMet):
			return err
		}
	}
	if numericMatched {
		return nil
	}

	if len(textPatterns) > 0 {
		// Get maxOutputSize from DAG configuration
		var maxOutputSize = defaultMaxOutputSizeBytes
		if rCtx := GetDAGContext(ctx); rCtx.DAG != nil && rCtx.DAG.MaxOutputSize > 0 {
			maxOutputSize = rCtx.DAG.MaxOutputSize
		}

		matchOpts := []stringutil.MatchOption{
			stringutil.WithExactMatch(),
			stringutil.WithMaxBufferSize(maxOutputSize),
		}

		if stringutil.MatchPattern(ctx, evaluatedVal, textPatterns, matchOpts...) {
			return nil
		}
	}

	// Return an helpful error message if the condition is not met
	if len(patterns) == 1 {
		return fmt.Errorf("%w: expected %q, got %q", ErrConditionNotMet, patterns[0], evaluatedVal)
	}
	return fmt.Errorf("%w: expected one of %q, got %q", ErrConditionNotMet, patterns, evaluatedVal)
}

// matchNumericCondition compares an actual value against a numeric-comparison
// pattern. A value that is not a number is an evaluation error rather than a
// not-met condition, so that a numeric gate cannot silently stop gating.
//
// Every message reports the pattern as authored, never as resolved: a threshold
// can come from a secret, and these strings are persisted with the run.
func matchNumericCondition(ctx context.Context, expected, actual string) error {
	comparison, err := ResolveNumericComparison(ctx, expected, "expected")
	if err != nil {
		return fmt.Errorf("invalid numeric comparison %q: %w", expected, err)
	}
	matched, err := comparison.Match(actual)
	if err != nil {
		return fmt.Errorf("numeric comparison %q: %w", expected, err)
	}
	if matched {
		return nil
	}
	return fmt.Errorf("%w: expected %q, got %q", ErrConditionNotMet, expected, actual)
}

// ResolveNumericComparison parses a numeric-comparison pattern, resolving a value
// reference in its threshold first. fieldPath names the field for notices.
//
// The whole pattern is resolved rather than just the threshold, which is
// equivalent because the numeric prefix and the ordering operators contain no
// dollar sign. A reference that cannot be resolved is preserved as its own text,
// so it reaches the parser as a non-number and fails there.
//
// No returned error quotes a resolved threshold, which may hold a secret, so a
// caller can wrap the error while reporting the pattern as authored. Every
// surface that compares a numeric pattern must go through here, so that gating
// and routing cannot disagree about what a threshold means.
func ResolveNumericComparison(ctx context.Context, pattern, fieldPath string) (stringutil.NumericComparison, error) {
	if !strings.ContainsRune(pattern, '$') {
		return stringutil.ParseNumericPattern(pattern)
	}
	resolved, err := resolveRuntimeString(ctx, pattern, cmnvalue.ConditionRuntimeValueField(fieldPath))
	if err != nil {
		return stringutil.NumericComparison{}, err
	}
	comparison, err := stringutil.ParseNumericPattern(resolved)
	if err != nil {
		if resolved == pattern {
			// Nothing was substituted, so the reference has no value. Say so
			// rather than calling the reference text a bad number: the caller
			// already quotes the pattern, which names the reference.
			return stringutil.NumericComparison{}, fmt.Errorf("threshold reference did not resolve")
		}
		return stringutil.NumericComparison{}, fmt.Errorf("threshold did not resolve to a number")
	}
	return comparison, nil
}

func conditionEvalContext(ctx context.Context, shell []string) context.Context {
	if len(shell) > 0 {
		ctx = cmnvalue.WithCommandSubstitutionShell(ctx, shell)
	}
	if env, ok := conditionEnv(ctx); ok {
		ctx = cmnvalue.WithCommandSubstitutionWorkingDir(ctx, env.WorkingDir)
	}
	return ctx
}

func evalCommand(ctx context.Context, shell []string, c *ir.Condition) error {
	command := cmnvalue.CommandContext{
		Target:          cmnvalue.CommandTargetLocal,
		Shell:           shell,
		ShellConfigured: len(shell) > 0,
	}
	commandToRun, err := resolveRuntimeString(ctx, c.Condition, cmnvalue.ConditionCommandField("condition", command))
	if err != nil {
		return fmt.Errorf("failed to evaluate command: %w", err)
	}
	workingDir := ""
	if env, ok := conditionEnv(ctx); ok {
		workingDir = env.WorkingDir
	}
	if len(shell) > 0 {
		return runShellCommand(ctx, shell, commandToRun, workingDir)
	}
	return runDirectCommand(ctx, commandToRun, workingDir)
}

// dagConditionContext returns ctx with the environment that DAG-level
// preconditions read. A child run in this process starts with the environment
// of the step that calls it. The env, params and consts that the child declares
// go on top; every other name keeps the value it has for that step.
func dagConditionContext(ctx context.Context) context.Context {
	ctx = withSharedSecretContext(ctx)
	rCtx := GetDAGContext(ctx)
	env, ok := LookupEnv(ctx)
	if !ok || env.DAGRunID == rCtx.DAGRunID {
		return ctx
	}
	caller, child := env.DAG, rCtx.DAG

	var declared []cmnvalue.EnvEntry
	for name := range stringutil.KeyValuesToMap(slices.Concat(child.Params, child.Env)) {
		if entry, ok := rCtx.EnvScope.GetEntry(name); ok {
			declared = append(declared, entry)
		}
	}
	env.Scope = env.Scope.WithEnvEntries(declared)

	merged := *caller
	merged.Consts = make(map[string]any, len(caller.Consts)+len(child.Consts))
	maps.Copy(merged.Consts, caller.Consts)
	maps.Copy(merged.Consts, child.Consts)
	merged.Params = slices.Concat(caller.Params, child.Params)
	if len(child.Params) > 0 {
		merged.ParamsJSON = child.ParamsJSON
	}
	env.DAG = &merged
	return WithEnv(ctx, env)
}

func conditionEnv(ctx context.Context) (Env, bool) {
	if env, ok := LookupEnv(ctx); ok {
		return env, true
	}
	rCtx, ok := LookupDAGContext(ctx)
	if !ok || rCtx.DAG == nil {
		return Env{}, false
	}
	return NewEnv(ctx, ir.Step{}), true
}

func runShellCommand(ctx context.Context, shell []string, commandToRun string, workingDir string) error {
	args := make([]string, len(shell)-1)
	copy(args, shell[1:])
	args = appendShellCommandFlag(shell[0], args)
	args = append(args, withPowerShellCoreModules(shell[0], commandToRun))
	cmd := exec.CommandContext(ctx, shell[0], args...) // nolint:gosec
	prepareConditionCommand(ctx, cmd)
	cmd.Env = append(cmd.Env, AllEnvs(ctx)...)
	if workingDir != "" {
		cmd.Dir = workingDir
	}
	if err := cmd.Run(); err != nil {
		return commandCheckError(ctx, err)
	}
	return nil
}

// withPowerShellCoreModules imports the core modules before a PowerShell
// command, as a step script does, so its first cmdlet does not make Windows
// PowerShell analyze every installed module. A using directive must be the
// first statement, so such a command runs unchanged.
func withPowerShellCoreModules(shell, command string) string {
	if !cmdutil.IsPowerShell(shell) {
		return command
	}
	if fields := strings.Fields(command); len(fields) > 0 && strings.EqualFold(fields[0], "using") {
		return command
	}
	return cmdutil.PowerShellImportCoreModules + "; " + command
}

func appendShellCommandFlag(shell string, args []string) []string {
	if hasShellCommandFlag(shell, args) {
		return args
	}
	return append(args, cmdutil.ShellCommandFlag(shell))
}

func hasShellCommandFlag(shell string, args []string) bool {
	for _, arg := range args {
		switch {
		case cmdutil.IsPowerShell(shell):
			if strings.EqualFold(arg, "-Command") || strings.EqualFold(arg, "-C") {
				return true
			}
		case cmdutil.IsCmdShell(shell):
			if strings.EqualFold(arg, "/c") {
				return true
			}
		case cmdutil.IsNixShell(shell):
			if arg == "--run" {
				return true
			}
		default:
			if arg == "-c" {
				return true
			}
		}
	}
	return false
}

func runDirectCommand(ctx context.Context, commandToRun string, workingDir string) error {
	cmd := exec.CommandContext(ctx, commandToRun)
	prepareConditionCommand(ctx, cmd)
	cmd.Env = append(cmd.Env, AllEnvs(ctx)...)
	if workingDir != "" {
		cmd.Dir = workingDir
	}
	if err := cmd.Run(); err != nil {
		return commandCheckError(ctx, err)
	}
	return nil
}

// conditionOutputWaitDelay bounds how long a check whose output is kept waits,
// after it exits, for a process it left running to release that output.
const conditionOutputWaitDelay = time.Second

// conditionOutputKey carries the writer that receives a command check's output.
type conditionOutputKey struct{}

// withConditionOutput makes the command checks run under ctx write their
// stdout and stderr to out.
func withConditionOutput(ctx context.Context, out io.Writer) context.Context {
	return context.WithValue(ctx, conditionOutputKey{}, out)
}

// prepareConditionCommand groups the check's process and points the context
// kill at that group, so abort or timeout also reaps children the check
// spawned. Stdout and stderr stay unset unless ctx carries an output writer:
// the result is the exit status alone, and without output pipes a lingering
// descendant cannot delay it. With a writer, a lingering descendant delays it
// by at most conditionOutputWaitDelay, after which its output is dropped.
func prepareConditionCommand(ctx context.Context, cmd *exec.Cmd) {
	cmdutil.SetupCommand(cmd)
	cmd.Cancel = func() error {
		return cmdutil.TerminateProcessGroup(cmd, cmdutil.ForceTermination())
	}
	if out, ok := ctx.Value(conditionOutputKey{}).(io.Writer); ok && out != nil {
		cmd.Stdout = out
		cmd.Stderr = out
		cmd.WaitDelay = conditionOutputWaitDelay
	}
}

// commandCheckError classifies a failed command-check run. A context that is
// canceled or past its deadline means the check was interrupted by abort or
// timeout rather than answered no, so the error propagates as an evaluation
// error for the owning DAG or step. A check that exited zero while a process
// it left running held its output is met. Any other failure, including a
// non-zero exit and a process that never started, is a not-met result.
func commandCheckError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %w", errConditionInterrupted, ctxErr)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrConditionNotMet, err)
}
