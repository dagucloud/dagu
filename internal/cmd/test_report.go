// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/dagtest"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
)

// caseResult is the outcome of one case: invalid when it has errors, failed
// when it has failures, and passed otherwise.
type caseResult struct {
	// file names the case's test file in the report.
	file string
	name string
	// duration is the wall-clock time of a case that ran.
	duration time.Duration
	// errors lists what makes the case invalid. An invalid case runs
	// nothing.
	errors []dagtest.Finding
	// fix and fileFix hold the YAML that handles the unhandled sources of
	// an invalid case: case fields, and the test file's secrets.
	fix     string
	fileFix string
	// expect holds the assertions that the run was checked against, set
	// when the run ended without a timeout or an error.
	expect dagtest.Expect
	// failures lists every failed assertion, or what kept the run from its
	// assertions.
	failures []caseFailure
	// defaultMocked lists the labels of the steps and handlers the default
	// mock applies to in the case, whether or not the run reached them:
	// steps in DAG order, then handlers.
	defaultMocked []string
	// autoApproved lists the labels of the steps whose waits the case
	// approved automatically, in DAG order.
	autoApproved []string
	// notifications lists the notifications the run would have sent, in
	// the order it would have sent them.
	notifications []testNotification
	// caseDir is the absolute path of the case directory that --keep kept.
	caseDir string
	// update is what --update did with the case's expect, or nil without
	// it.
	update *caseUpdate
	// coverage is the coverage of a case that ran to its assertions, and
	// dag is the report path of its DAG file.
	coverage []stepCoverage
	dag      string
}

// Fields of a case failure (Spec 101, JSON Report).
const (
	failureStatus        = "status"
	failureAttempts      = "attempts"
	failureNotifications = "notifications"
	failureTimeout       = "timeout"
	failureLimit         = "limit"
	// failureError is a run that could not complete, such as one with a
	// wait the case cannot settle.
	failureError = "error"
	// failureOutputPrefix starts the field of an output assertion, which
	// ends with the output's name.
	failureOutputPrefix = "outputs."
	// failureContains and failureMatches end the field of a stream
	// assertion, which starts with the stream's name.
	failureContains = ".contains"
	failureMatches  = ".matches"
	// failureCall is a called_with assertion on a step with no execution.
	// The fields of its parts start with it: the run text, which a contains
	// or matches part extends, and a with input or a variable, whose name
	// ends its field.
	failureCall            = "called_with"
	failureCallRun         = failureCall + ".run"
	failureCallInputPrefix = failureCall + ".with."
	failureCallEnvPrefix   = failureCall + ".env."
)

// caseFailure is one failed assertion of a case, or what kept its run from
// its assertions.
type caseFailure struct {
	// step is the step key as expect.steps writes it, or the step label of
	// a limit failure. Empty for a run-level failure.
	step string
	// field is one of the failure fields above.
	field string
	// expected and actual are the asserted and the actual value: a token or
	// number, the compact JSON of an output or of a called_with part, the
	// text or expression of a stream assertion, the lists of notifications,
	// the --timeout limit of a timeout, the resolved limit of a limit
	// failure, or the reason of an error. A stream failure, an output the
	// step did not publish, and a called_with part the call lacks have no
	// actual, and a step with no call has neither.
	expected any
	actual   any
	// message is the reason of a limit failure, as the step's error states
	// it.
	message string
}

// String returns the failure as a sentence of the text report.
func (f caseFailure) String() string {
	subject := "Run"
	if f.step != "" {
		subject = fmt.Sprintf("Step %q", f.step)
	}
	switch {
	case f.field == failureError:
		return sentence(fmt.Sprint(f.actual))
	case f.field == failureTimeout:
		return fmt.Sprintf("Did not finish within %s.", shortDuration(f.expected))
	case f.field == failureLimit:
		return fmt.Sprintf("%s: %s", subject, endSentence(f.message))
	case f.field == failureNotifications:
		return fmt.Sprintf("Notifications: expected %s, got %s.",
			notificationList(f.expected.([]testNotification)), notificationList(f.actual.([]testNotification)))
	case f.field == failureStatus:
		return fmt.Sprintf("%s: expected status %v, got %v.", subject, f.expected, f.actual)
	case f.field == failureAttempts:
		return fmt.Sprintf("%s: expected %v %s, got %v.", subject, f.expected, plural(f.expected.(int), "attempt", "attempts"), f.actual)
	case strings.HasPrefix(f.field, failureOutputPrefix):
		return valueFailure(subject, fmt.Sprintf("output %q", strings.TrimPrefix(f.field, failureOutputPrefix)), f.expected, f.actual)
	case f.field == failureCall:
		return fmt.Sprintf("%s: expected a call, got none.", subject)
	case f.field == failureCallRun:
		return fmt.Sprintf("%s: called with %s, expected %s.", subject, plainText(f.actual), plainText(f.expected))
	case f.field == failureCallRun+failureContains:
		return fmt.Sprintf("%s: called with %s, expected it to contain %s.", subject, plainText(f.actual), f.expected)
	case f.field == failureCallRun+failureMatches:
		return fmt.Sprintf("%s: called with %s, expected it to match %s.", subject, plainText(f.actual), f.expected)
	case strings.HasPrefix(f.field, failureCallInputPrefix):
		return valueFailure(subject, fmt.Sprintf("input %q", strings.TrimPrefix(f.field, failureCallInputPrefix)), f.expected, f.actual)
	case strings.HasPrefix(f.field, failureCallEnvPrefix):
		return valueFailure(subject, fmt.Sprintf("variable %q", strings.TrimPrefix(f.field, failureCallEnvPrefix)), f.expected, f.actual)
	case strings.HasSuffix(f.field, failureContains):
		return fmt.Sprintf("%s: %s does not contain %s.", subject, strings.TrimSuffix(f.field, failureContains), quoteJSON(f.expected))
	case strings.HasSuffix(f.field, failureMatches):
		return fmt.Sprintf("%s: %s does not match %s.", subject, strings.TrimSuffix(f.field, failureMatches), quoteJSON(f.expected))
	default:
		return fmt.Sprintf("%s: %s expected %v, got %v.", subject, f.field, f.expected, f.actual)
	}
}

// valueFailure writes the failure of a value the step published or was
// called with. An actual of nil is a value the step does not have.
func valueFailure(subject, what string, expected, actual any) string {
	if actual == nil {
		return fmt.Sprintf("%s: %s is not set, expected %s.", subject, what, expected)
	}
	return fmt.Sprintf("%s: %s is %s, expected %s.", subject, what, actual, expected)
}

// plainText returns a value that is a JSON string as its text, so a command
// reads as written, and any other value as it is.
func plainText(v any) string {
	var text string
	if raw, ok := v.(json.RawMessage); ok && json.Unmarshal(raw, &text) == nil {
		return text
	}
	return fmt.Sprint(v)
}

// shortDuration writes a duration without its trailing zero units, such as
// 5m for five minutes.
func shortDuration(v any) string {
	d, ok := v.(time.Duration)
	if !ok {
		return fmt.Sprint(v)
	}
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// sentence returns text as a sentence: its first word capitalized when it
// is a plain word, not a path or a name such as steps[0], and a period at
// its end unless it ends a sentence already.
func sentence(text string) string {
	word, _, _ := strings.Cut(text, " ")
	if word == "" || strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return endSentence(text)
	}
	r, size := utf8.DecodeRuneInString(text)
	return endSentence(string(unicode.ToUpper(r)) + text[size:])
}

// endSentence returns text with a period at its end unless it ends a
// sentence already.
func endSentence(text string) string {
	text = strings.TrimRight(text, " \n")
	if text == "" || strings.HasSuffix(text, ".") || strings.HasSuffix(text, "?") || strings.HasSuffix(text, "!") {
		return text
	}
	return text + "."
}

// Results of a case.
const (
	resultPass    = "pass"
	resultFail    = "fail"
	resultInvalid = "invalid"
)

func (c caseResult) result() string {
	switch {
	case len(c.errors) > 0:
		return resultInvalid
	case len(c.failures) > 0:
		return resultFail
	default:
		return resultPass
	}
}

// Layout of the text report: a label column of labelWidth, then the file
// and what the line is about. The lines under it align with the file.
const (
	labelWidth   = 7
	detailIndent = "       "
)

// Labels of the text report.
const (
	labelPass  = "PASS"
	labelFail  = "FAIL"
	labelError = "ERROR"
)

// testReport writes the report of dagu test and counts the cases. The text
// report is written as each case ends.
type testReport struct {
	out io.Writer
	// color styles the text report.
	color palette
	// verbose also writes the default mock, the automatic approvals, and
	// the notifications of each case.
	verbose bool
	// json and junit collect the report for --format json and --format
	// junit, which is written once every case has ended. Both nil writes
	// text.
	json    *jsonTestReport
	junit   *junitTestReport
	passed  int
	failed  int
	invalid int
	// invalidTestFiles counts the test files that are invalid, and
	// unloadedDAGs the DAG files without tests that fail to load.
	invalidTestFiles int
	unloadedDAGs     int
	// untestedDAGs counts the DAG files that load and that no selected
	// test file tests.
	untestedDAGs int
	// coverage is set to report the coverage gaps, and gaps collects them.
	coverage bool
	gaps     coverageGaps
	// wrote is set once the text report has a line.
	wrote bool
}

// writeInvalidTestFile reports a test file that is invalid, so none of
// its cases runs.
func (r *testReport) writeInvalidTestFile(file string, errs []dagtest.Finding) {
	r.invalidTestFiles++
	r.writeInvalidFile(file, "test file is invalid", errs)
}

// writeUnloadedDAG reports a DAG file without tests that fails to load.
func (r *testReport) writeUnloadedDAG(file string, errs []dagtest.Finding) {
	r.unloadedDAGs++
	r.writeInvalidFile(file, "DAG does not load", errs)
}

func (r *testReport) writeInvalidFile(file, what string, errs []dagtest.Finding) {
	if r.json != nil {
		r.json.InvalidFiles = append(r.json.InvalidFiles, jsonInvalidFile{File: file, Errors: jsonErrors(errs)})
		return
	}
	if r.junit != nil {
		r.junit.addInvalidFile(file, errs)
		return
	}
	r.writeHeadline(labelError, styleBoldRed, file+": "+what)
	r.writeFindings(errs)
}

// addUntestedDAG counts the DAG file that file names, which loads and which
// no selected test file tests. Only the JSON report lists it.
func (r *testReport) addUntestedDAG(file string) {
	r.untestedDAGs++
	if r.json != nil {
		r.json.UntestedDAGs = append(r.json.UntestedDAGs, file)
	}
}

func (r *testReport) writeCase(c caseResult) {
	switch c.result() {
	case resultInvalid:
		r.invalid++
	case resultFail:
		r.failed++
	default:
		r.passed++
	}
	if r.coverage {
		r.gaps.add(c.dag, c.coverage)
	}
	if r.json != nil {
		r.json.Cases = append(r.json.Cases, jsonCaseOf(c))
		return
	}
	if r.junit != nil {
		r.junit.addCase(c)
		return
	}
	duration := "  " + r.color.paint(styleDim, fmt.Sprintf("%.2fs", c.duration.Seconds()))
	switch c.result() {
	case resultInvalid:
		r.writeHeadline(labelError, styleBoldRed, c.file+": "+c.name)
	case resultFail:
		r.writeHeadline(labelFail, styleBoldRed, c.file+": "+c.name+duration)
	default:
		r.writeHeadline(labelPass, styleBoldGreen, c.file+": "+c.name+duration)
	}
	r.writeCaseDetails(c)
}

// writeHeadline writes the line of a case or file: its label in style, in
// the label column, then text.
func (r *testReport) writeHeadline(label string, style textStyle, text string) {
	r.wrote = true
	r.printf("%s%s%s\n", r.color.paint(style, label), strings.Repeat(" ", labelWidth-len(label)), text)
}

// writeFindings writes the errors of an invalid case or file.
func (r *testReport) writeFindings(errs []dagtest.Finding) {
	for _, err := range errs {
		r.writeDetail(stylePlain, err.String())
	}
}

// writeCaseDetails writes the lines that follow the case's line in the text
// report.
func (r *testReport) writeCaseDetails(c caseResult) {
	switch c.result() {
	case resultInvalid:
		r.writeFindings(c.errors)
		r.writeFix("Add this to the case:", c.fix)
		r.writeFix("Add this to the test file:", c.fileFix)
	case resultFail:
		for _, failure := range c.failures {
			r.writeDetail(styleRed, failure.String())
		}
	}
	if r.verbose {
		if len(c.defaultMocked) > 0 {
			r.writeDetail(styleDim, "Default mock: "+strings.Join(c.defaultMocked, ", ")+".")
		}
		if len(c.autoApproved) > 0 {
			r.writeDetail(styleDim, "Approved automatically: "+strings.Join(c.autoApproved, ", ")+".")
		}
		for _, n := range c.notifications {
			r.writeDetail(styleDim, n.line())
		}
	}
	if c.caseDir != "" {
		r.writeDetail(styleDim, `Kept the case directory "`+c.caseDir+`".`)
	}
	if c.update != nil {
		for _, k := range c.update.kept {
			r.writeDetail(stylePlain, k.String())
		}
		r.writeDetail(styleDim, c.update.line())
	}
}

// writeDetail writes text in style under the line of its case or file,
// aligned with its file. Every line of a text that spans lines gets the same
// indent, and blank lines are left out, so no line of it reads as the line
// of a case or file.
func (r *testReport) writeDetail(style textStyle, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" {
			r.printf("%s%s\n", detailIndent, r.color.paint(style, line))
		}
	}
}

// writeFix writes a fix under its title, indented by two more spaces.
func (r *testReport) writeFix(title, fix string) {
	if strings.TrimSpace(fix) == "" {
		return
	}
	r.writeDetail(styleCyan, title)
	for line := range strings.Lines(fix) {
		r.printf("%s  %s", detailIndent, r.color.paint(styleCyan, line))
	}
}

// writeSummary ends the report: the text report's last line, which counts
// the cases by outcome, the JSON object, or the JUnit XML document.
func (r *testReport) writeSummary() error {
	if r.json != nil {
		if r.coverage {
			r.json.Coverage = r.gaps.gaps()
		}
		return json.NewEncoder(r.out).Encode(r.json)
	}
	if r.junit != nil {
		return r.junit.write(r.out)
	}
	if r.coverage {
		r.writeCoverage()
	}
	if r.wrote {
		r.printf("\n")
	}
	// Each count is colored by its outcome, so a line reads part by part.
	c := r.color
	cases := fmt.Sprintf("Cases: %s passed", c.count(r.passed, styleBoldGreen))
	if r.failed > 0 {
		cases += fmt.Sprintf(", %s failed", c.count(r.failed, styleBoldRed))
	}
	if r.invalid > 0 {
		cases += fmt.Sprintf(", %s %s", c.count(r.invalid, styleBoldRed), plural(r.invalid, "error", "errors"))
	}
	r.printf("%s\n", cases)
	if r.invalidTestFiles > 0 {
		r.printf("Test files: %s %s\n", c.count(r.invalidTestFiles, styleBoldRed), plural(r.invalidTestFiles, "is invalid", "are invalid"))
	}
	var dags []string
	if r.unloadedDAGs > 0 {
		dags = append(dags, fmt.Sprintf("%s %s", c.count(r.unloadedDAGs, styleBoldRed), plural(r.unloadedDAGs, "does not load", "do not load")))
	}
	if r.untestedDAGs > 0 {
		dags = append(dags, fmt.Sprintf("%s %s", c.count(r.untestedDAGs, styleBold), plural(r.untestedDAGs, "has no tests", "have no tests")))
	}
	if len(dags) > 0 {
		r.printf("DAGs: %s\n", strings.Join(dags, ", "))
	}
	return nil
}

// exitStatus returns the exit status of the reported cases: the highest
// that applies.
func (r *testReport) exitStatus() int {
	switch {
	case r.invalid > 0 || r.invalidTestFiles > 0 || r.unloadedDAGs > 0:
		return testExitInvalid
	case r.failed > 0:
		return testExitFailed
	default:
		return 0
	}
}

func (r *testReport) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.out, format, args...)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// testNotification is a notification as the report writes it.
type testNotification struct {
	Kind string `json:"kind"`
	// Step is the label of the step whose mail_on_error sends it.
	Step string `json:"step,omitempty"`
	// To lists the recipients. An expected notification without to
	// matches any.
	To []string `json:"to,omitempty"`
}

// String writes the notification as an item of a notifications failure.
func (n testNotification) String() string {
	text := n.Kind
	if n.Step != "" {
		text += fmt.Sprintf(" of step %q", n.Step)
	}
	if n.To != nil {
		text += " to " + strings.Join(n.To, ", ")
	}
	return text
}

// line writes the notification as a line of a case that ran.
func (n testNotification) line() string {
	return "Would send " + n.String() + "."
}

// notificationList writes the notifications of a notifications failure,
// or none.
func notificationList(list []testNotification) string {
	if len(list) == 0 {
		return "none"
	}
	items := make([]string, 0, len(list))
	for _, n := range list {
		items = append(items, n.String())
	}
	return strings.Join(items, "; ")
}

// sentNotifications returns the notifications a run would have sent, as
// the report writes them, with mask applied to each recipient.
func sentNotifications(dag *ir.DAG, sent []agent.Notification, mask func(string) string) []testNotification {
	out := make([]testNotification, 0, len(sent))
	for _, n := range sent {
		out = append(out, newTestNotification(dag, string(n.Kind), n.Step, n.To, mask))
	}
	return out
}

// expectedNotifications returns the notifications a case expects, as the
// report writes them, with mask applied to each recipient.
func expectedNotifications(dag *ir.DAG, expected []dagtest.Notification, mask func(string) string) []testNotification {
	out := make([]testNotification, 0, len(expected))
	for _, n := range expected {
		out = append(out, newTestNotification(dag, n.Kind, n.Step, n.To, mask))
	}
	return out
}

// newTestNotification names the sending step, given by name, by its label.
func newTestNotification(dag *ir.DAG, kind, step string, to []string, mask func(string) string) testNotification {
	n := testNotification{Kind: kind, To: slices.Clone(to)}
	for i := range n.To {
		n.To[i] = mask(n.To[i])
	}
	if step != "" {
		n.Step = stepLabelOf(dag, step)
	}
	return n
}

// quoteJSON writes text as a JSON string.
func quoteJSON(text any) string {
	data, _ := jsonutil.MarshalUnescaped(text)
	return string(data)
}
