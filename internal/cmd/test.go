// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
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
	testVerboseFlag = commandLineFlag{
		name:      "verbose",
		shorthand: "v",
		usage:     "Also print the default mock, automatic approvals, and notifications of each case",
		isBool:    true,
	}
)

var testFlags = []commandLineFlag{testRunFlag, testTimeoutFlag, testFormatFlag, testKeepFlag, testInitFlag, testUpdateFlag, testVerboseFlag}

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

A directory argument runs every test file under it, at any depth. It also
loads each DAG file that DAG discovery finds in it with the dag_discovery
settings the server uses, the DAGs the server loads, that no test file
tests, so a DAG that fails to load is reported even without a test file.
The child DAGs that those DAGs call are loaded the same way, wherever they
lie. With no argument, the DAGs directory is used the same way. A directory
argument under which nothing is selected is an error. A DAG file argument
runs the test files beside it: release.yaml runs release.test.yaml and
release.test.yml, whichever exist. An argument that is not an existing path
is a DAG name, resolved as dagu start resolves it, and runs that DAG's test
files.

--format json writes one JSON object to stdout once every case has ended.
--format junit writes one JUnit XML document instead, which CI systems such
as GitHub Actions and GitLab show as per-case results.
--keep keeps each case directory and reports its path. -v also prints the
steps the default mock replaced, the waits approved automatically, and the
notifications each case would have sent.

--init writes the test file of the DAG file given as the one argument, with
default_mock: {}, a mock for each step that the default mock cannot handle,
and one case that expects the result of a run with those mocks, and prints
its path. It never replaces a test file.

--update runs the selected cases and rewrites the expect of each from its
run, so a change in behavior shows as a diff to review. It never removes an
assertion, keeps stdout and stderr assertions as written, and leaves
invalid cases and runs that do not finish as they are.

Exit status: 0 when every case passed, 1 when a case failed, and 2 when a
test file, case, or DAG without tests is invalid, or the arguments are.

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
	// verbose also reports the default mock, the automatic approvals, and
	// the notifications of each case.
	verbose bool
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
	selection, err := selectTestFiles(ctx, ctx.projectPaths().DAGsDir, args)
	if err == nil && len(args) == 0 {
		if selection.files, err = ctx.ownFiles(selection.files); err == nil {
			selection.dags, err = ctx.ownFiles(selection.dags)
		}
	}
	if err != nil {
		return &exitStatusError{code: testExitInvalid, err: err}
	}

	out := ctx.Command.OutOrStdout()
	report := &testReport{out: out, color: paletteFor(out), verbose: opts.verbose}
	switch {
	case opts.json:
		report.json = newJSONTestReport()
	case opts.junit:
		report.junit = newJUnitTestReport()
	}
	// A test file that --update cannot write does not stop the others.
	var updateErrs []error
	for _, file := range selection.files {
		// A test file runs in the project of the DAG it tests.
		projectFile, err := ctx.projectFile(file.path)
		if err != nil {
			return &exitStatusError{code: testExitInvalid, err: err}
		}
		fileCtx, err := ctx.inProjectOf(projectFile)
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
	if err := checkDAGsWithoutTests(ctx, selection, report); err != nil {
		return err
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
	if opts.update, err = ctx.Command.Flags().GetBool(testUpdateFlag.name); err != nil {
		return opts, err
	}
	opts.verbose, err = ctx.Command.Flags().GetBool(testVerboseFlag.name)
	return opts, err
}

// testFileRef is a selected test file or DAG file.
type testFileRef struct {
	// path is the file's absolute path.
	path string
	// report names the file in the report.
	report string
	// resolved is path with symbolic links resolved, which identifies the
	// file.
	resolved string
}

// testSelection holds the files that the arguments of dagu test select,
// each once.
type testSelection struct {
	// files are the test files, in run order.
	files []testFileRef
	// dags are the DAG files that DAG discovery finds in the directory
	// arguments, or in the DAGs directory without an argument, in report
	// order.
	dags []testFileRef
	// selected records every file of files and dags.
	selected selectedFiles
}

// selectTestFiles returns the files that args select. Its test files are
// each test file argument, the test files beside each DAG file argument and
// beside the DAG file of each DAG name, and every test file under each
// directory argument, or under root when there is no argument. Its DAG
// files are the DAG files that DAG discovery finds in those directories.
// With no argument, it also selects each file that runs in place as the
// addressed project's, and the test files beside it. An argument that is no
// existing path is a DAG name, resolved under root as dagu start resolves
// it. A directory argument under which nothing is selected is an error.
func selectTestFiles(ctx *Context, root string, args []string) (testSelection, error) {
	selection := testSelection{selected: selectedFiles{}}
	if len(args) == 0 {
		// A DAGs directory that is missing or holds nothing selects nothing.
		if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
			if _, err := selection.addDir(ctx, root); err != nil {
				return selection, err
			}
		}
		if err := ctx.addFilesInPlace(&selection); err != nil {
			return selection, err
		}
	}
	for _, arg := range args {
		if err := selectArgument(ctx, root, arg, &selection); err != nil {
			return selection, err
		}
	}
	byReport := func(a, b testFileRef) int { return cmp.Compare(a.report, b.report) }
	slices.SortFunc(selection.files, byReport)
	slices.SortFunc(selection.dags, byReport)
	return selection, nil
}

// add lists file among the test files, or among the DAG files for a DAG
// file, unless the selection holds it.
func (s *testSelection) add(file foundFile) {
	if !s.selected.add(file.resolved) {
		return
	}
	ref := testFileRef{path: file.abs, report: testReportPath(file.abs), resolved: file.resolved}
	if spec.IsTestFile(file.abs) {
		s.files = append(s.files, ref)
	} else {
		s.dags = append(s.dags, ref)
	}
}

// addTestFile lists the test file at path.
func (s *testSelection) addTestFile(path string) error {
	file, err := fileAt(path)
	if err == nil {
		s.add(file)
	}
	return err
}

// addTestFilesOf lists the test files at the top of dir that test a DAG
// file of dags.
func (s *testSelection) addTestFilesOf(dir string, dags selectedFiles) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() || !spec.IsTestFile(path) {
			continue
		}
		tested, err := fileAt(testedDAGFile(path))
		if err != nil {
			return err
		}
		if dags.has(tested.resolved) {
			if err := s.addTestFile(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// addDir lists every test file under dir and every DAG file that DAG
// discovery finds in dir, and returns how many it found.
func (s *testSelection) addDir(ctx *Context, dir string) (int, error) {
	found := 0
	err := walkFiles(dir, spec.IsTestFile, func(file foundFile) error {
		found++
		s.add(file)
		return nil
	})
	if err != nil {
		return found, err
	}
	dags, err := ctx.dagFilesIn(dir)
	for _, dag := range dags {
		s.add(dag)
	}
	return found + len(dags), err
}

// testedDAGs records the DAG files that the selected test files test.
func (s testSelection) testedDAGs() selectedFiles {
	tested := selectedFiles{}
	for _, f := range s.files {
		if dag, err := fileAt(testedDAGFile(f.path)); err == nil {
			tested.add(dag.resolved)
		}
	}
	return tested
}

// selectArgument lists the files that arg selects in selection.
func selectArgument(ctx *Context, root, arg string, selection *testSelection) error {
	info, err := os.Stat(arg)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		target, err := ctx.dagTarget(arg)
		if err != nil {
			return err
		}
		dagPath, err := namedDAGFile(ctx, root, target)
		if err != nil {
			return err
		}
		return addDAGTestFiles(arg, dagPath, selection.addTestFile)
	case err != nil:
		return err
	case info.IsDir():
		found, err := selection.addDir(ctx, arg)
		if err == nil && found == 0 {
			return fmt.Errorf("%s has no test file or DAG file", arg)
		}
		return err
	case spec.IsTestFile(arg):
		return selection.addTestFile(arg)
	case fileutil.IsYAMLFile(arg):
		return addDAGTestFiles(arg, arg, selection.addTestFile)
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
	files := testFilesBeside(dagPath)
	if len(files) == 0 {
		return fmt.Errorf("%s has no test file; write one with: dagu test --init %s", arg, dagPath)
	}
	for _, path := range files {
		if err := add(path); err != nil {
			return err
		}
	}
	return nil
}

// testFilesBeside returns the test files beside the DAG file at dagPath
// that exist.
func testFilesBeside(dagPath string) []string {
	base := fileutil.TrimYAMLFileExtension(dagPath)
	var files []string
	for _, suffix := range dagTestFileSuffixes {
		if path := base + suffix; fileutil.IsFile(path) {
			files = append(files, path)
		}
	}
	return files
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
		report.writeInvalidTestFile(file.report, invalid.Errors)
		return nil
	}
	if err := ctx.refuseBlocked(loaded.DAGPath); err != nil {
		report.writeInvalidTestFile(file.report, []dagtest.Finding{{Message: "The tested DAG does not load: " + err.Error()}})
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
	if opts.children, err = childScripts(ctx, file.DAG, c); err != nil {
		return invalid("children", err)
	}
	return dag, opts, nil
}

// childScripts returns the scripted child DAG of each calling step that the
// case has a children entry for, by step name.
func childScripts(ctx *Context, parent *ir.DAG, c dagtest.Case) (stepmock.Children, error) {
	if len(c.Children) == 0 {
		return nil, nil
	}
	resolve := childResolver(ctx, parent)
	children := make(stepmock.Children, len(c.Children))
	for key, cc := range c.Children {
		i := slices.IndexFunc(parent.Steps, func(s ir.Step) bool { return s.Name == key || s.ID == key })
		if i < 0 {
			return nil, fmt.Errorf("children.%s names no step", key)
		}
		step := parent.Steps[i]
		child, err := resolve(step.SubDAG.Name)
		if err != nil {
			return nil, err
		}
		if msg := checkChildLocal(ctx, key, child); msg != "" {
			return nil, errors.New(msg)
		}
		scripts, errs := dagtest.BuildChildScripts(child, cc)
		if len(errs) > 0 {
			return nil, errors.New(errs[0].Message)
		}
		entry := stepmock.Child{}
		steps := make(map[string]stepmock.Step, len(scripts.Steps))
		for name, script := range scripts.Steps {
			steps[name] = scriptedStep(script)
			if script.Real {
				entry.KeepWaits = append(entry.KeepWaits, name)
			}
		}
		slices.Sort(entry.KeepWaits)
		handlers := make(map[ir.HandlerType]stepmock.Step, len(scripts.Handlers))
		for kind, script := range scripts.Handlers {
			handlers[kind] = scriptedStep(script)
			entry.HasRealSteps = entry.HasRealSteps || script.Real
		}
		entry.HasRealSteps = entry.HasRealSteps || len(entry.KeepWaits) > 0
		entry.Set = stepmock.New(steps, handlers)
		children[step.Name] = entry
	}
	return children, nil
}

// checkChildLocal rejects a child DAG that the run would hand to a
// coordinator: one that is not forced local and runs under a distributed
// default execution mode, or has no source file and declares file
// dependencies, which the coordinator packages.
func checkChildLocal(ctx *Context, key string, child *ir.DAG) string {
	if child.ForceLocal {
		return ""
	}
	if ctx.Config != nil && ctx.Config.DefaultExecMode == config.ExecutionModeDistributed {
		return fmt.Sprintf("Field children.%s names a step whose child DAG %q would run on a worker under the distributed default execution mode; set worker_selector: local in it.", key, child.Name)
	}
	if strings.TrimSpace(child.SourceFile) == "" && executor.HasDAGFileDependencies(child) {
		return fmt.Sprintf("Field children.%s names a step whose child DAG %q declares file dependencies and has no source file, so it would be packaged for a worker; set worker_selector: local in it.", key, child.Name)
	}
	return ""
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
