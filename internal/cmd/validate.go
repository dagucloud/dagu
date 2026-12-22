// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/spf13/cobra"
)

// validateExitInvalidArgs is the exit status of dagu validate when its
// arguments are invalid. An invalid DAG makes it exit with status 1.
const validateExitInvalidArgs = 2

var validateVerboseFlag = commandLineFlag{
	name:      "verbose",
	shorthand: "v",
	usage:     "Also print notes, such as the dependencies inferred from step output references",
	isBool:    true,
}

// Labels of dagu validate other than labelError, in the label column.
const (
	labelWarn = "WARN"
	labelNote = "NOTE"
)

// Validate creates the 'validate' CLI command that checks DAG specs for errors.
//
// It follows the same validation logic used by the API's UpdateDAGSpec handler:
// - Load the YAML without evaluation
// - Run DAG.Validate()
//
// The command prints validation results and any errors found.
// Unlike other commands, this does NOT use NewCommand wrapper to allow proper
// error handling in tests without requiring subprocess patterns.
func Validate() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "validate [flags] <DAG file, DAG name, or directory>...",
		Short:        "Validate DAG specifications",
		SilenceUsage: true,
		Long: `Validate DAG YAML files without executing them.

Prints a human-readable result instead of structured logs.
Checks structural correctness and references (e.g., step dependencies)
similar to the server-side spec validation.

A directory argument validates the DAG files that DAG discovery finds in
it, with the dag_discovery settings the server uses: the .yaml and .yml
files at its top, except test files (*.test.yaml and *.test.yml), and with
dag_discovery.recursive the ones below it too, and the child DAG files
that those call, wherever they lie. It may be a symbolic link to a
directory. A directory in which no DAG file is found is an error. An
argument that is not an existing path is a DAG name, resolved in the DAGs
directory. A test file argument is invalid, since a test file is not a
DAG; dagu test runs it.

An argument that is paths.a2a_dir, or a file directly in it, validates A2A
publishing files rather than DAGs (RFC 023): the file is strict YAML with
the fields dag, name, description, tags, text_param, text_output, retired,
and stream_progress, its base name is a valid agent ID, its DAG exists and
is valid, text_param names one of that DAG's parameters, text_output names
that DAG's only output, which is a string, and no other file in the
directory publishes the same DAG. A directory argument checks every .yaml
file in the directory, and reports a .yml file as invalid. A file there
that is not a .yaml publishing file, such as notes.txt, is an argument
error: exit 2, and nothing is validated or reported. A publishing file
never runs a workflow. With namespaces on, a namespace's publishing folder,
the a2a folder of its DAG directory, and the files directly in it are
checked the same way against that namespace's DAGs, whatever namespace the
command addresses. A file whose DAG is a library DAG is invalid, since a
library DAG's runs cannot be queued.

Files are validated in lexicographic order, then the child DAG files in
the order found, and every file is validated even after one is invalid.
Each finding prints one line with its file: ERROR for each error of an
invalid file, and WARN for each warning. -v also prints NOTE lines, such
as the dependencies inferred from step output references. With more than
one file, a last line counts them by outcome.

References whose value only exists during a run, such as ${context.paths.*}
or an environment variable supplied by the operator, are not reported by
default. Pass --show-unresolved to list them as well.

Exit status: 0 when every file is valid, 1 when a file is invalid, and 2
when the arguments are invalid.

Example:
  dagu validate workflows/
  dagu validate workflows/release.yaml workflows/etl.yaml
  dagu validate <dags_dir>/a2a                    # the publishing directory (default)
  dagu validate <dags_dir>/a2a/incident-diagnostics.yaml  # one file
  dagu validate <namespaces_dir>/billing/a2a        # the publishing folder of namespace billing`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.MinimumNArgs(1)(cmd, args); err != nil {
				return &exitStatusError{code: validateExitInvalidArgs, err: err}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, err := NewContext(cmd, nil)
			if err != nil {
				return fmt.Errorf("initialization error: %w", err)
			}
			showUnresolved, err := cmd.Flags().GetBool(showUnresolvedFlag.name)
			if err != nil {
				return fmt.Errorf("initialization error: %w", err)
			}
			verbose, err := cmd.Flags().GetBool(validateVerboseFlag.name)
			if err != nil {
				return fmt.Errorf("initialization error: %w", err)
			}
			return runValidate(ctx, args, showUnresolved, verbose)
		},
	}

	// Initialize flags required by NewContext
	initFlags(cmd, showUnresolvedFlag, validateVerboseFlag)
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &exitStatusError{code: validateExitInvalidArgs, err: err}
	})

	return cmd
}

// runValidate validates every file that args select, and the child DAG
// files that the files of directory arguments call, and writes the error of
// each invalid one to stderr as it is found, then a summary when it
// validates more than one file.
func runValidate(ctx *Context, args []string, showUnresolved, verbose bool) error {
	a2aArgs, args, err := splitA2AArgs(ctx, args)
	if err != nil {
		return &exitStatusError{code: validateExitInvalidArgs, err: err}
	}
	files, selected, err := selectValidateFiles(ctx, args)
	if err != nil {
		return &exitStatusError{code: validateExitInvalidArgs, err: err}
	}
	// Arguments are checked before any file is validated, so a bad one exits
	// 2 with nothing reported.
	var publishing []publishingFile
	if len(a2aArgs) > 0 {
		if publishing, err = selectPublishing(ctx, a2aArgs); err != nil {
			return &exitStatusError{code: validateExitInvalidArgs, err: err}
		}
	}
	stderr := ctx.Command.ErrOrStderr()
	report := &validateReport{out: stderr, color: paletteFor(stderr), quiet: ctx.Quiet, verbose: verbose, warned: map[string]struct{}{}}
	var errs []error
	// The child DAG files join the list as they are found.
	for i := 0; i < len(files); i++ {
		children, err := validateDAGFile(ctx, report, files[i], showUnresolved)
		for _, child := range children {
			if selected.add(child.resolved) {
				files = append(files, validateFile{foundFile: child, scanned: true})
			}
		}
		if err == nil {
			continue
		}
		report.writeError(files[i].path, err)
		errs = append(errs, err)
	}
	total := len(files) + len(publishing)
	errs = append(errs, reportPublishing(report, publishing)...)
	if total > 1 {
		report.writeSummary(total, len(errs))
	}
	if len(errs) == 0 {
		return nil
	}
	// Each error is already written.
	ctx.Command.SilenceErrors = true
	return errors.Join(errs...)
}

// validateFile is a file that dagu validate checks.
type validateFile struct {
	foundFile
	// scanned is set for a file that a directory argument selects, or that
	// such a file calls as a child DAG. The child DAG files that a scanned
	// file calls are validated too.
	scanned bool
}

// validateFileIndex returns the index of the file of files whose resolved
// path names the file at resolved, or -1.
func validateFileIndex(files []validateFile, resolved string) int {
	return slices.IndexFunc(files, func(f validateFile) bool { return sameFilePath(f.resolved, resolved) })
}

// selectValidateFiles returns the files that args select, in lexicographic
// order of their paths: each argument that is not a directory, as given,
// and the DAG files that DAG discovery finds in each directory argument,
// with the record of every file it lists. A file that several arguments
// select is listed once. A test file argument, and a directory argument in
// which no DAG file is found, are errors.
func selectValidateFiles(ctx *Context, args []string) ([]validateFile, selectedFiles, error) {
	var files []validateFile
	selected := selectedFiles{}
	add := func(file foundFile, scanned bool) {
		switch {
		case selected.add(file.resolved):
			files = append(files, validateFile{foundFile: file, scanned: scanned})
		case scanned:
			// A file that a file argument and a directory argument both
			// select is a file of the directory.
			files[validateFileIndex(files, file.resolved)].scanned = true
		}
	}
	for _, arg := range args {
		if info, err := os.Stat(arg); err == nil && info.IsDir() {
			dags, err := ctx.dagFilesIn(arg)
			if err == nil && len(dags) == 0 {
				err = fmt.Errorf("%s has no DAG file", arg)
			}
			if err != nil {
				return nil, nil, err
			}
			for _, dag := range dags {
				add(dag, true)
			}
			continue
		}
		if spec.IsTestFile(arg) {
			return nil, nil, fmt.Errorf("%s: %w", arg, spec.ErrTestFile)
		}
		// A file argument, or a DAG name, is validated as given. The name of
		// a file that runs in place is validated by that file.
		target, err := ctx.dagTarget(arg)
		if err != nil {
			return nil, nil, err
		}
		file, err := fileAt(target)
		if err != nil {
			return nil, nil, err
		}
		add(file, false)
	}
	slices.SortFunc(files, func(a, b validateFile) int {
		return cmp.Compare(filepath.ToSlash(a.path), filepath.ToSlash(b.path))
	})
	return files, selected, nil
}

// validateDAGFile validates the DAG that file names, a path or a DAG name,
// in the namespace whose DAG directory holds it, and writes its warnings and
// notices to report. For a scanned target it returns the child DAG files
// that the DAG calls, and a child that does not load is one of its errors.
func validateDAGFile(ctx *Context, report *validateReport, target validateFile, showUnresolved bool) ([]foundFile, error) {
	file := target.path
	validatedInput, err := validateWorkflowFile(file)
	if err != nil {
		return nil, newValidationFailure(file, err)
	}

	// A file in another namespace's DAG directory loads with that namespace's
	// base config, as it runs.
	fileCtx, err := ctx.inNamespaceOf(file)
	if err != nil {
		return nil, newValidationFailure(file, err)
	}
	if err := fileCtx.refuseBlocked(file); err != nil {
		return nil, newValidationFailure(file, err)
	}
	// Try loading the DAG without evaluation, resolving relative names against DAGsDir
	loadOpts := append(fileCtx.namespaceLoadOptions(),
		spec.WithoutEval(),
		spec.WithCalendarsDir(ctx.Config.Paths.CalendarsDir),
	)

	loadResult, err := spec.LoadWithResult(ctx, file, loadOpts...)
	if err != nil {
		if missing := fileCtx.dagNotFound(file); missing != nil {
			err = fileCtx.withHint(missing)
		}
		return nil, newValidationFailure(file, err)
	}
	dag := loadResult.DAG

	var (
		children []foundFile
		problems ir.ErrorList
	)
	if target.scanned {
		children, problems = fileCtx.calledDAGFiles(target.foundFile, dag)
	} else {
		// A file given alone is checked only for the children its run
		// would refuse as another namespace's.
		problems = fileCtx.childrenElsewhere(dag)
	}

	if !validatedInput && dag.Location != "" {
		if _, err := validateWorkflowFile(dag.Location); err != nil {
			return children, newValidationFailure(dag.Location, err)
		}
	}

	// Run additional DAG-level validation (e.g., dependency references)
	if vErr := dag.Validate(); vErr != nil {
		if list, ok := errors.AsType[ir.ErrorList](vErr); ok {
			problems = append(list, problems...)
		} else {
			problems = append(ir.ErrorList{vErr}, problems...)
		}
	}
	// ai.require_connections refuses a model step with no model
	// connection (Spec 093 "Policy").
	if ctx.Config.AI.RequireConnections {
		problems = append(problems, spec.MissingModelConnections(dag)...)
	}
	if len(problems) > 0 {
		return children, newValidationFailure(file, problems)
	}

	warnings := append(dag.BuildWarnings, collectDeprecatedSyntaxWarnings(dag)...)
	libraryWarning, err := libraryScheduleWarning(ctx, dag)
	if err != nil {
		return children, err
	}
	report.writeWarnings(file, append(warnings, libraryWarning))
	report.writeValueReferenceNotices(file, loadResult.ValueReferenceNotices, showUnresolved)
	report.writeInferredDependencies(file, dag)

	return children, nil
}

// libraryScheduleWarning returns the warning for a library DAG that sets a
// schedule, which no namespace runs, or "" for any other DAG.
func libraryScheduleWarning(ctx *Context, dag *ir.DAG) (string, error) {
	if !ctx.Config.NamespacesEnabled || len(dag.Schedule) == 0 || dag.Location == "" {
		return "", nil
	}
	owner, err := ctx.serverStores.DAGOwners().Of(ctx, dag.Location)
	if err != nil || !owner.Library {
		return "", err
	}
	return "library DAGs are not scheduled, so the schedule of this DAG never starts a run", nil
}

// validateReport writes what dagu validate finds to stderr, one line for
// each finding with the file it is about: the errors of each invalid file,
// the warnings and notes of each valid one, and a summary.
type validateReport struct {
	out   io.Writer
	color palette
	// quiet leaves out warnings, notes, and the summary.
	quiet bool
	// verbose also writes the notes that need no action, such as the
	// inferred dependencies.
	verbose bool
	// warned holds the files with a warning, for the summary.
	warned map[string]struct{}
	// wrote is set once a line is written.
	wrote bool
}

// writeError writes an ERROR line for each error of the invalid file.
func (r *validateReport) writeError(file string, err error) {
	messages := []string{err.Error()}
	if failure, ok := errors.AsType[*validationFailure](err); ok {
		file, messages = failure.file, failure.messages
	}
	for _, message := range messages {
		r.writeFinding(labelError, styleBoldRed, file, message)
	}
}

// writeWarning writes a WARN line about file. Only its label is colored, so
// the text stays readable on a light terminal theme.
func (r *validateReport) writeWarning(file, text string) {
	r.warned[file] = struct{}{}
	if !r.quiet {
		r.writeFinding(labelWarn, styleBoldYellow, file, sentence(text))
	}
}

// writeNote writes a dim NOTE line about file.
func (r *validateReport) writeNote(file, text string) {
	if !r.quiet {
		r.wrote = true
		r.println(r.color.paint(styleDim, labelNote+strings.Repeat(" ", labelWidth-len(labelNote))+file+": "+text))
	}
}

// writeFinding writes a line about file: label in style, in the label
// column, then the file and message. The lines of a message that spans lines
// align with the file.
func (r *validateReport) writeFinding(label string, style textStyle, file, message string) {
	r.wrote = true
	first, rest, _ := strings.Cut(message, "\n")
	r.println(r.color.paint(style, label) + strings.Repeat(" ", labelWidth-len(label)) + file + ": " + first)
	for line := range strings.SplitSeq(rest, "\n") {
		if strings.TrimSpace(line) != "" {
			r.println(detailIndent + line)
		}
	}
}

// writeSummary writes the last line, after a blank line, which counts the
// validated files by outcome.
func (r *validateReport) writeSummary(files, invalid int) {
	if r.quiet {
		return
	}
	if r.wrote {
		r.println()
	}
	c := r.color
	summary := fmt.Sprintf("DAGs: %s valid", c.count(files-invalid, styleBoldGreen))
	if invalid > 0 {
		summary += fmt.Sprintf(", %s invalid", c.count(invalid, styleBoldRed))
	}
	if n := len(r.warned); n > 0 {
		summary += fmt.Sprintf(", %s with warnings", c.count(n, styleBoldYellow))
	}
	r.println(summary)
}

func (r *validateReport) println(args ...any) {
	_, _ = fmt.Fprintln(r.out, args...)
}

// writeInferredDependencies notes, when verbose, each edge that a
// step-output reference added to the dependency graph, so the schedule is
// visible without reading values.
func (r *validateReport) writeInferredDependencies(file string, dag *ir.DAG) {
	if !r.verbose {
		return
	}
	for _, step := range dag.Steps {
		for _, dep := range step.InferredDepends {
			r.writeNote(file, fmt.Sprintf("%s -> %s is inferred from %s.", dep.Step, step.Name, dep.Field))
		}
	}
}

// writeValueReferenceNotices reports value-reference notices. One that names
// something the spec does not define is a warning. One that only lacks a
// value because validation evaluates the spec outside a run is a note,
// written with showUnresolved.
func (r *validateReport) writeValueReferenceNotices(file string, notices []cmnvalue.ValueReferenceNotice, showUnresolved bool) {
	for _, notice := range notices {
		if notice.Message == "" {
			continue
		}
		class := notice.Class
		if class == "" {
			class = notice.Reason.Class()
		}
		if class == cmnvalue.NoticeClassRuntimeOnly && !showUnresolved {
			continue
		}
		text := notice.Message
		if notice.Reason != "" {
			text = strings.TrimSuffix(text, ".") + " (reason: " + string(notice.Reason) + ")."
		}
		if class == cmnvalue.NoticeClassDefect {
			r.writeWarning(file, text)
			continue
		}
		r.writeNote(file, text)
	}
}

// writeWarnings writes each distinct warning once.
func (r *validateReport) writeWarnings(file string, warnings []string) {
	seen := make(map[string]struct{}, len(warnings))
	for _, warning := range warnings {
		if warning == "" {
			continue
		}
		if _, ok := seen[warning]; ok {
			continue
		}
		seen[warning] = struct{}{}
		r.writeWarning(file, warning)
	}
}

func validateWorkflowFile(path string) (bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // validate reads the CLI-provided workflow file path.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, validateWorkflowData(data)
}

func validateWorkflowData(data []byte) error {
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return err
	}
	if file == nil || len(file.Docs) == 0 {
		return errors.New("yaml stream must contain at least one DAG document")
	}

	var errs workflowValidationErrors
	names := map[string]struct{}{}
	for i, doc := range file.Docs {
		errs.add(validateWorkflowDocument(i, doc, names)...)
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

func validateWorkflowDocument(index int, doc *ast.DocumentNode, names map[string]struct{}) []error {
	var errs workflowValidationErrors
	label := validateDocumentLabel(index)

	root, err := validateDocumentRoot(label, doc)
	if err != nil {
		return []error{err}
	}

	fields := collectValidateRootFields(root)
	errs.add(validateDocumentName(index, label, fields, names)...)
	errs.add(validateDocumentSteps(label, fields)...)
	return errs
}

func validateDocumentRoot(label string, doc *ast.DocumentNode) (*ast.MappingNode, error) {
	if doc == nil || doc.Body == nil {
		return nil, fmt.Errorf("%s must not be empty", label)
	}

	root, ok := doc.Body.(*ast.MappingNode)
	if !ok || root == nil || len(root.Values) == 0 {
		return nil, fmt.Errorf("%s must not be empty", label)
	}

	return root, nil
}

func collectValidateRootFields(root *ast.MappingNode) map[string]*ast.MappingValueNode {
	fields := map[string]*ast.MappingValueNode{}
	for _, item := range root.Values {
		key, ok := validateScalarString(item.Key)
		if ok {
			fields[key] = item
		}
	}
	return fields
}

func validateDocumentName(index int, label string, fields map[string]*ast.MappingValueNode, names map[string]struct{}) []error {
	var errs workflowValidationErrors
	if _, ok := fields["name"]; index == 0 && ok {
		errs.add(fmt.Errorf("%s must not define name", label))
	}
	if index > 0 {
		nameField, ok := fields["name"]
		if !ok {
			errs.add(fmt.Errorf("%s must define name", label))
		} else if name, ok := validateScalarString(nameField.Value); !ok || strings.TrimSpace(name) == "" {
			errs.add(fmt.Errorf("%s name must be a non-empty string", label))
		} else if _, exists := names[name]; exists {
			errs.add(fmt.Errorf("DAG document name %q must be unique", name))
		} else {
			names[name] = struct{}{}
		}
	}
	return errs
}

func validateDocumentSteps(label string, fields map[string]*ast.MappingValueNode) []error {
	stepsField, ok := fields["steps"]
	if !ok {
		return []error{fmt.Errorf("%s must define steps", label)}
	}

	steps, ok := stepsField.Value.(*ast.SequenceNode)
	if !ok || steps == nil || len(steps.Values) == 0 {
		return []error{fmt.Errorf("%s steps must be a non-empty sequence", label)}
	}
	return nil
}

func validateDocumentLabel(index int) string {
	if index == 0 {
		return "entrypoint document"
	}
	return fmt.Sprintf("document %d", index+1)
}

func validateScalarString(node ast.Node) (string, bool) {
	switch n := node.(type) {
	case *ast.StringNode:
		return n.Value, true
	default:
		return "", false
	}
}

type workflowValidationErrors []error

func (e *workflowValidationErrors) add(errs ...error) {
	for _, err := range errs {
		if err != nil {
			*e = append(*e, err)
		}
	}
}

func (e workflowValidationErrors) Error() string {
	var b strings.Builder
	for i, err := range e {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(err.Error())
	}
	return b.String()
}

func collectDeprecatedSyntaxWarnings(dag *ir.DAG) []string {
	if dag == nil {
		return nil
	}

	warnings := spec.DeprecatedSyntaxWarnings(dag.YamlData)
	if len(dag.LocalDAGs) == 0 {
		return warnings
	}

	names := make([]string, 0, len(dag.LocalDAGs))
	for name := range dag.LocalDAGs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		warnings = append(warnings, spec.DeprecatedSyntaxWarnings(dag.LocalDAGs[name].YamlData)...)
	}
	return warnings
}

// validationFailure is the error of an invalid file.
type validationFailure struct {
	file string
	// messages holds one message per error, without blank lines.
	messages []string
}

// newValidationFailure returns the failure of file with the errors of a
// (possibly wrapped) error.
func newValidationFailure(file string, err error) *validationFailure {
	var msgs []string
	if list, ok := errors.AsType[ir.ErrorList](err); ok {
		msgs = list.ToStringList()
	} else {
		msgs = []string{err.Error()}
	}

	failure := &validationFailure{file: file}
	for _, m := range msgs {
		var lines []string
		for line := range strings.SplitSeq(m, "\n") {
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			failure.messages = append(failure.messages, strings.Join(lines, "\n"))
		}
	}
	return failure
}

// Error lists each error on a line that starts with "- ", and indents the
// lines of an error that spans lines.
func (f *validationFailure) Error() string {
	var b strings.Builder
	b.WriteString("Validation failed for " + f.file)
	for _, m := range f.messages {
		for i, line := range strings.Split(m, "\n") {
			if i == 0 {
				b.WriteString("\n- ")
			} else {
				b.WriteString("\n  ")
			}
			b.WriteString(line)
		}
	}
	return b.String()
}
