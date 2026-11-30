// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepmock"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
)

// Exit statuses of dagu test other than 0 (Spec 101).
const (
	testExitFailed  = 1
	testExitInvalid = 2
)

var (
	testRunFlag = commandLineFlag{
		name:  "run",
		usage: "Run only the cases whose name this RE2 regular expression matches",
	}
	testTimeoutFlag = commandLineFlag{
		name:         "timeout",
		defaultValue: "5m",
		usage:        "Longest a case may run, such as 30s or 5m",
	}
	testFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "text",
		usage:        "Report format: text (default), json, or junit",
	}
	testKeepFlag = commandLineFlag{
		name:   "keep",
		usage:  "Keep each case directory and report its path",
		isBool: true,
	}
	testInitFlag = commandLineFlag{
		name:   "init",
		usage:  "Write a test file for the DAG file given as the one argument",
		isBool: true,
	}
	testUpdateFlag = commandLineFlag{
		name:   "update",
		usage:  "Rewrite the expect of each case from its run",
		isBool: true,
	}
)

var testFlags = []commandLineFlag{testRunFlag, testTimeoutFlag, testFormatFlag, testKeepFlag, testInitFlag, testUpdateFlag}

// Test returns the cobra command that runs workflow tests.
func Test() *cobra.Command {
	command := NewCommand(
		&cobra.Command{
			Use:   "test [flags] [<test file, DAG file, DAG name, or directory>...]",
			Short: "Run the test cases of DAGs with their step actions mocked",
			Long: `Run workflow tests (Spec 101). A test file sits beside the DAG it tests and
ends in .test.yaml or .test.yml. Each case runs the DAG through the same
runner as dagu start, in its own temporary directory, with step actions
replaced by scripted results. An action with side effects that the case
neither mocks nor lists under real makes the case invalid, and nothing runs.

A directory argument runs every test file under it. With no argument, every
test file under the DAGs directory runs. A DAG file argument runs the test
files beside it: release.yaml runs release.test.yaml and release.test.yml,
whichever exist. An argument that is not an existing path is a DAG name,
resolved as dagu start resolves it, and runs that DAG's test files.

--format json writes one JSON object to stdout once every case has ended.
--format junit writes one JUnit XML document instead, which CI systems such
as GitHub Actions and GitLab show as per-case results.
--keep keeps each case directory and reports its path.

--init writes the test file of the DAG file given as the one argument, with
default_mock: {}, a mock for each step that the default mock cannot handle,
and one case that expects the result of a run with those mocks, and prints
its path. It never replaces a test file.

--update runs the selected cases and rewrites the expect of each from its
run, so a change in behavior shows as a diff to review. It never removes an
assertion, keeps stdout and stderr assertions as written, and leaves
invalid cases and runs that do not finish as they are.

Exit status: 0 when every case passed, 1 when a case failed, and 2 when a
test file or case is invalid or the arguments are.

Example:
  dagu test workflows/
  dagu test workflows/release.yaml
  dagu test --run 'failed build' --timeout 30s workflows/release.test.yaml
  dagu test --format json --keep workflows/
  dagu test --format junit workflows/ > report.xml
  dagu test --init workflows/release.yaml
  dagu test --update workflows/release.test.yaml
`,
		}, testFlags, runTest,
	)
	command.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &exitStatusError{code: testExitInvalid, err: err}
	})
	return command
}

// testOptions holds the flags of dagu test.
type testOptions struct {
	// run selects the cases by name, or is nil to select every case.
	run *regexp.Regexp
	// timeout is the longest a case may run.
	timeout time.Duration
	// json writes the report as one JSON object.
	json bool
	// junit writes the report as one JUnit XML document.
	junit bool
	// keep keeps each case directory.
	keep bool
	// init writes the test file of the one DAG file argument.
	init bool
	// update rewrites the expect of each case from its run.
	update bool
}

func runTest(ctx *Context, args []string) error {
	opts, err := testOptionsFromFlags(ctx)
	if err == nil && opts.init {
		err = checkInitArgs(opts, args)
	}
	if err != nil {
		return &exitStatusError{code: testExitInvalid, err: err}
	}

	// An interrupt stops the running case and starts no further one.
	runCtx, stop := notifyShutdownContext(ctx.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = ctx.WithContext(runCtx)
	if opts.init {
		return runTestInit(ctx, args[0], opts)
	}
	files, err := selectTestFiles(ctx, ctx.projectPaths().DAGsDir, args)
	if err == nil && len(args) == 0 {
		files, err = ctx.ownTestFiles(files)
	}
	if err != nil {
		return &exitStatusError{code: testExitInvalid, err: err}
	}

	report := &testReport{out: ctx.Command.OutOrStdout()}
	switch {
	case opts.json:
		report.json = newJSONTestReport()
	case opts.junit:
		report.junit = newJUnitTestReport()
	}
	// A test file that --update cannot write does not stop the others.
	var updateErrs []error
	for _, file := range files {
		// A test file runs in the project of the DAG it tests.
		fileCtx, err := ctx.inProjectOf(file.path)
		if err != nil {
			return &exitStatusError{code: testExitInvalid, err: err}
		}
		if err := runTestFile(fileCtx, file, opts, report); err != nil {
			if ctx.Err() != nil {
				return err
			}
			updateErrs = append(updateErrs, err)
		}
	}
	if err := report.writeSummary(); err != nil {
		return err
	}
	if err := errors.Join(updateErrs...); err != nil {
		return &exitStatusError{code: max(report.exitStatus(), testExitFailed), err: err}
	}
	if code := report.exitStatus(); code != 0 {
		// The report already names every failed and invalid case.
		ctx.Command.SilenceErrors = true
		return &exitStatusError{code: code, err: errors.New("workflow tests did not pass")}
	}
	return nil
}

func testOptionsFromFlags(ctx *Context) (testOptions, error) {
	var opts testOptions
	value, err := ctx.StringParam(testTimeoutFlag.name)
	if err != nil {
		return opts, err
	}
	if opts.timeout, err = time.ParseDuration(value); err != nil || opts.timeout <= 0 {
		return opts, fmt.Errorf("--timeout %q: use a duration greater than zero, such as 30s or 5m", value)
	}
	if value, err = ctx.StringParam(testRunFlag.name); err != nil {
		return opts, err
	}
	if value != "" {
		if opts.run, err = regexp.Compile(value); err != nil {
			return opts, fmt.Errorf("--run %q: %w", value, err)
		}
	}
	format, err := ctx.StringParam(testFormatFlag.name)
	if err != nil {
		return opts, err
	}
	switch format {
	case "", "text":
	case "json":
		opts.json = true
	case "junit":
		opts.junit = true
	default:
		return opts, fmt.Errorf("--format %q: use text, json, or junit", format)
	}
	if opts.keep, err = ctx.Command.Flags().GetBool(testKeepFlag.name); err != nil {
		return opts, err
	}
	if opts.init, err = ctx.Command.Flags().GetBool(testInitFlag.name); err != nil {
		return opts, err
	}
	opts.update, err = ctx.Command.Flags().GetBool(testUpdateFlag.name)
	return opts, err
}

// testFileRef is a selected test file.
type testFileRef struct {
	// path is the file's absolute path.
	path string
	// report names the file in the report.
	report string
}

// selectTestFiles returns the test files that args select, in the order
// they run: each test file argument, the test files beside each DAG file
// argument and beside the DAG file of each DAG name, and every test file
// under each directory argument, or under root when there is no argument.
// An argument that is no existing path is a DAG name, resolved under root
// as dagu start resolves it. A file that several arguments select is
// listed once.
func selectTestFiles(ctx context.Context, root string, args []string) ([]testFileRef, error) {
	if len(args) == 0 {
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		args = []string{root}
	}
	var files []testFileRef
	selected := selectedFiles{}
	add := func(path string) error {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if selected.add(abs) {
			files = append(files, testFileRef{path: abs, report: testReportPath(abs)})
		}
		return nil
	}
	for _, arg := range args {
		if err := selectArgument(ctx, root, arg, add); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(files, func(a, b testFileRef) int { return cmp.Compare(a.report, b.report) })
	return files, nil
}

// selectedFiles records the files that a command's arguments select, so
// that a file several arguments select is listed once, whether they name it
// through a symbolic link or a case-only alias.
type selectedFiles map[string][]string

// add records the file at abs, an absolute path, and reports whether it was
// not recorded before.
func (s selectedFiles) add(abs string) bool {
	// A path that does not resolve, such as a DAG name, is its own identity.
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		resolved = abs
	}
	// A case-only alias of a recorded file shares its lower case form.
	key := strings.ToLower(resolved)
	if slices.ContainsFunc(s[key], func(f string) bool { return sameFilePath(f, resolved) }) {
		return false
	}
	s[key] = append(s[key], resolved)
	return true
}

// sameFilePath handles case-only aliases while keeping distinct files on
// case-sensitive filesystems separate.
func sameFilePath(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	first, err := os.Lstat(a)
	if err != nil {
		return false
	}
	second, err := os.Lstat(b)
	return err == nil && os.SameFile(first, second)
}

// selectArgument calls add for each test file that arg selects.
func selectArgument(ctx context.Context, root, arg string, add func(string) error) error {
	info, err := os.Stat(arg)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		dagPath, err := namedDAGFile(ctx, root, arg)
		if err != nil {
			return err
		}
		return addDAGTestFiles(arg, dagPath, add)
	case err != nil:
		return err
	case info.IsDir():
		return walkFiles(arg, spec.IsTestFile, add)
	case spec.IsTestFile(arg):
		return add(arg)
	case fileutil.IsYAMLFile(arg):
		return addDAGTestFiles(arg, arg, add)
	default:
		return fmt.Errorf("%s is not a test file; its name must end in .test.yaml or .test.yml", arg)
	}
}

// dagTestFileSuffixes replace the extension of a DAG file in the names of
// the test files beside it (Spec 101, Where Test Files Live).
var dagTestFileSuffixes = []string{".test.yaml", ".test.yml"}

// addDAGTestFiles calls add for each test file beside the DAG file at
// dagPath, which arg names. It fails, naming the command that writes one,
// when there is none.
func addDAGTestFiles(arg, dagPath string, add func(string) error) error {
	base := fileutil.TrimYAMLFileExtension(dagPath)
	found := false
	for _, suffix := range dagTestFileSuffixes {
		if path := base + suffix; fileutil.IsFile(path) {
			found = true
			if err := add(path); err != nil {
				return err
			}
		}
	}
	if !found {
		return fmt.Errorf("%s has no test file; write one with: dagu test --init %s", arg, dagPath)
	}
	return nil
}

// namedDAGFile returns the DAG file that dagu start runs for name, with
// dagsDir as the DAGs directory.
func namedDAGFile(ctx context.Context, dagsDir, name string) (string, error) {
	// spec.Load resolves the name as dagu start does. Build errors are
	// allowed, so the path comes back even for a DAG that does not load;
	// its test files report that.
	dag, err := spec.Load(ctx, name, spec.WithDAGsDir(dagsDir), spec.OnlyMetadata(),
		spec.WithoutEval(), spec.SkipSchemaValidation(), spec.WithAllowBuildErrors())
	if err != nil || !fileutil.IsFile(dag.Location) {
		return "", fmt.Errorf("%s does not exist, and the DAGs directory %s has no DAG of that name", name, dagsDir)
	}
	return dag.Location, nil
}

// walkFiles calls add, in lexical order, with the path under dir of each
// regular file below dir that selects accepts. dir may be a symbolic link
// to a directory. Below dir, directories whose names start with . are
// skipped, and symbolic links are not followed.
func walkFiles(dir string, selects func(path string) bool, add func(string) error) error {
	return fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		path := filepath.Join(dir, filepath.FromSlash(name))
		switch {
		case err != nil:
			// The error names the path under dir, not the name below it.
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				return &fs.PathError{Op: pathErr.Op, Path: path, Err: pathErr.Err}
			}
			return err
		case entry.IsDir() && name != "." && strings.HasPrefix(entry.Name(), "."):
			return fs.SkipDir
		case entry.Type().IsRegular() && selects(path):
			return add(path)
		default:
			return nil
		}
	})
}

// testReportPath names a test file in the report: its path relative to the
// current directory when it is under it, else its absolute path, with / as
// the separator.
func testReportPath(abs string) string {
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, abs); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(abs)
}

// runTestFile runs the cases of one test file and reports each. With
// --update, it then writes the expects the runs updated. It returns an error
// only when dagu test is interrupted, or when the file cannot be updated.
func runTestFile(ctx *Context, file testFileRef, opts testOptions, report *testReport) error {
	loaded, err := dagtest.LoadFile(ctx, file.path, testLoadOptions(ctx)...)
	if err != nil {
		invalid, ok := errors.AsType[*dagtest.InvalidFileError](err)
		if !ok {
			invalid = &dagtest.InvalidFileError{Errors: []dagtest.Finding{{Message: err.Error()}}}
		}
		report.writeInvalidFile(file.report, invalid.Errors)
		return nil
	}
	var update *dagtest.Update
	if opts.update {
		if update, err = dagtest.NewUpdate(loaded); err != nil {
			return err
		}
	}
	for _, c := range loaded.Cases {
		// A case that --run does not select is neither checked nor reported.
		if opts.run != nil && !opts.run.MatchString(c.Name) {
			continue
		}
		expect := caseExpect(asWritten)
		var outcome *caseUpdate
		if update != nil {
			outcome = &caseUpdate{outcome: updateKept, reason: keptUnfinished}
			expect = updateExpect(update, c.Name, outcome)
		}
		result := runTestCase(ctx, loaded, c, opts, expect)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		result.file = file.report
		if outcome != nil && result.result() == resultInvalid {
			outcome.reason = keptInvalid
		}
		result.update = outcome
		report.writeCase(result)
	}
	if update != nil {
		return update.Write()
	}
	return nil
}

// testLoadOptions returns the options a tested DAG loads with, as dagu start
// loads it.
func testLoadOptions(ctx *Context) []spec.LoadOption {
	return ctx.projectLoadOptions()
}

// caseExpect returns the assertions that a case's run is checked against,
// from the case's expect as written, its run, and the status of the run's
// last attempt.
type caseExpect func(written dagtest.Expect, tc *testCase, status *ir.DAGRunStatus) dagtest.Expect

// asWritten checks a case's run against its expect as written.
func asWritten(written dagtest.Expect, _ *testCase, _ *ir.DAGRunStatus) dagtest.Expect {
	return written
}

// runTestCase runs one case in its own case directory and checks the
// assertions that expect returns. An invalid case runs nothing.
func runTestCase(ctx *Context, file *dagtest.File, c dagtest.Case, opts testOptions, expect caseExpect) (result caseResult) {
	result.name = c.Name
	result.errors = append(slices.Clone(c.Errors), dagtest.CheckRealChildren(file.DAG, c, childResolver(ctx, file.DAG))...)
	if len(result.errors) > 0 {
		result.fix, result.fileFix = c.Fix, c.FileFix
		return result
	}

	started := time.Now()
	defer func() { result.duration = time.Since(started) }()
	// The host variables that the DAG's load and the run read are the
	// case's host values.
	ctx = ctx.WithContext(cmnvalue.TrackHostReads(ctx.Context))
	dag, caseOpts, errs := prepareCase(ctx, file, c)
	if len(errs) > 0 {
		result.errors = errs
		return result
	}

	caseCtx, cancel := context.WithTimeout(ctx.Context, opts.timeout)
	defer cancel()
	caseOpts.keep = opts.keep
	tc, err := openCase(ctx.WithContext(caseCtx), caseOpts)
	if err != nil {
		result.failures = []caseFailure{{field: failureError, actual: err.Error()}}
		return result
	}
	if opts.keep {
		result.caseDir, _ = filepath.Abs(tc.dir)
	}
	defer func() {
		if err := tc.close(); err != nil {
			_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "failed to remove case directory %s: %v\n", tc.dir, err)
		}
	}()
	status, err := tc.run(dag)
	result.defaultMocked = c.DefaultMocked
	result.autoApproved = stepLabels(dag, tc.autoApproved)
	result.notifications = sentNotifications(dag, tc.notifications)
	switch {
	case errors.Is(context.Cause(caseCtx), context.DeadlineExceeded):
		result.failures = []caseFailure{{field: failureTimeout, expected: opts.timeout}}
	case err != nil:
		result.failures = []caseFailure{{field: failureError, actual: err.Error()}}
	default:
		result.expect = expect(c.Expect, tc, status)
		result.failures = tc.check(result.expect, status)
	}
	return result
}

// prepareCase returns the DAG a valid case runs, with the case's params and
// env applied, and the options of its case directory. A param that dagu
// start would reject, and a schedule slot that does not resolve, make the
// case invalid.
func prepareCase(ctx *Context, file *dagtest.File, c dagtest.Case) (*ir.DAG, caseOptions, []dagtest.Finding) {
	invalid := func(source string, err error) (*ir.DAG, caseOptions, []dagtest.Finding) {
		return nil, caseOptions{}, []dagtest.Finding{{Source: source, Message: err.Error()}}
	}
	// The params apply as dagu start -- name=value applies them, and no
	// params[].eval runs before they do, as in LoadFile. Each action step
	// keeps its with as written, which called_with asserts on.
	loadOpts := append(testLoadOptions(ctx), spec.WithParams(quoteStartDashArgs(c.Params)), spec.DeferAllParamEvals(), spec.KeepActionWith())
	dag, err := spec.Load(ctx, file.DAGPath, loadOpts...)
	if err != nil {
		return invalid("params", err)
	}
	applyCaseEnv(dag, c.Env)

	// A slot no schedule fires at is still a slot, and the report is the
	// command's only output, so its warning is not printed.
	var slot runSlot
	if c.ScheduledAt != "" {
		if slot, _, err = resolveScheduledAt(ctx, dag, "", c.ScheduledAt, true); err != nil {
			return invalid("scheduled_at", err)
		}
	}
	slot = withDefaultSlot(ctx, dag, "", slot)
	dates, err := slotDates(ctx, dag, "", slot)
	if err != nil {
		return invalid("scheduled_at", err)
	}

	opts := caseOptions{
		secrets:         c.Secrets,
		trigger:         c.Trigger,
		mocks:           make(map[string]stepmock.Step, len(c.Steps)),
		handlers:        make(map[ir.HandlerType]stepmock.Step, len(c.Handlers)),
		dagPrecondition: c.Precondition,
		slot:            slot,
		dates:           dates,
	}
	for name, script := range c.Steps {
		opts.mocks[name] = scriptedStep(script)
		if script.Real {
			opts.real = append(opts.real, name)
		}
	}
	slices.Sort(opts.real)
	for kind, script := range c.Handlers {
		opts.handlers[kind] = scriptedStep(script)
	}
	return dag, opts, nil
}

// applyCaseEnv sets each KEY=VALUE entry of a case as a DAG-level env entry,
// in place of the DAG's entries of the same name or after its last entry.
func applyCaseEnv(dag *ir.DAG, env []string) {
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		replaced := false
		for i, e := range dag.Env {
			if strings.HasPrefix(e, key+"=") {
				dag.Env[i], replaced = entry, true
			}
		}
		if !replaced {
			dag.Env = append(dag.Env, entry)
		}
	}
}

// scriptedStep returns how the run scripts a step or handler of a case. A
// step whose action the case does not replace keeps it.
func scriptedStep(s dagtest.Script) stepmock.Step {
	step := stepmock.Step{
		Precondition: s.Precondition,
		KeepAction:   !s.ReplacesAction,
		Real:         s.Real,
	}
	for _, r := range s.Results {
		step.Results = append(step.Results, stepmock.Result{
			ExitCode:  r.ExitCode,
			Stdout:    r.Stdout,
			Stderr:    r.Stderr,
			Outputs:   r.Outputs,
			Condition: r.Condition,
		})
	}
	if s.Review != nil {
		step.Review = &stepmock.Review{Reject: s.Review.Reject, Values: s.Review.Values}
	}
	return step
}

// childResolver returns the child DAGs that the steps of parent start, as
// an in-process child run loads them: a document of the parent's file by
// name, else the DAG the repository finds. A child takes no handler from
// the base config, and none of its params[].eval runs.
func childResolver(ctx *Context, parent *ir.DAG) func(name string) (*ir.DAG, error) {
	return func(name string) (*ir.DAG, error) {
		opts := append(testLoadOptions(ctx), spec.WithSkipBaseHandlers(), spec.DeferAllParamEvals())
		if local, ok := parent.LocalDAGs[name]; ok {
			return spec.LoadYAML(ctx, local.YamlData, append(opts, spec.WithName(name))...)
		}
		repository, err := ctx.dagRepository(dagRepositoryConfig{SearchPaths: []string{filepath.Dir(parent.Location)}})
		if err != nil {
			return nil, err
		}
		found, err := repository.GetDetails(ctx, name, persis.DAGLoadOptions{})
		if err != nil {
			return nil, err
		}
		return spec.Load(ctx, found.Location, opts...)
	}
}
