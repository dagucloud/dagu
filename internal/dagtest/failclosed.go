// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// Handling is what one test case supplies for the sources the fail-closed
// rule checks.
type Handling struct {
	// Mocks maps a step key, a step's name or id or handler_on.<event> for a
	// lifecycle handler, to the fields its mock sets.
	Mocks map[string]MockFields
	// DefaultMock is the case's default mock, or nil when it has none. It
	// counts as the mock of every step and handler with a source that Mocks
	// and Real do not name.
	DefaultMock *MockFields
	// Real lists the step keys of the steps that run their real action.
	Real []string
	// Precondition reports whether the case sets precondition, the result of
	// the DAG-level preconditions that run a command.
	Precondition bool
	// Params lists the names of the params the case gives a value.
	Params []string
	// Secrets lists the DAG secret names and credential refs the case
	// gives a value. A case with a real step needs a value for each.
	Secrets []string
}

// MockFields reports which fields a step's mock sets.
type MockFields struct {
	// Results holds one entry for each result the mock scripts. An inline
	// mock has one, and a mock that sets no result field, such as {}, has
	// none.
	Results []ResultFields
	// Precondition reports whether the mock sets precondition.
	Precondition bool
	// Review reports whether the mock sets review.
	Review bool
}

// ResultFields reports which fields one result of a mock sets.
type ResultFields struct {
	// Condition reports whether the result sets condition.
	Condition bool
}

// Finding is one source that makes a case invalid.
type Finding struct {
	// Source is the label Spec 101 gives the source, such as
	// "param build_date", "precondition", "step deploy",
	// "step fanout, body step upload", or "handler_on.failure".
	Source string
	// Message states what the source does and how the case handles it.
	Message string
}

// String returns the finding as the text report writes it: its message,
// which names its source.
func (f Finding) String() string {
	return f.Message
}

// CheckFailClosed returns every source of dag that would run a command, read
// a file, wait for values from a person, or repeat without end, and that
// handling leaves unhandled, as the fail-closed rule of Spec 101 defines. It
// covers every step and lifecycle handler, whether or not a run reaches it.
// Findings come in the order Spec 101 lists them: params, secrets in a case
// with a real step, the DAG-level preconditions, steps in DAG order, then
// handlers, and the sources of one step in the order of the rule's table. A
// case with no finding may run.
func CheckFailClosed(dag *ir.DAG, handling Handling) []Finding {
	return checkFailClosed(dag, handling).findings
}

// checkFailClosed checks dag as CheckFailClosed does, and returns the
// checker with its findings and their sources. defaultOutputRejects lists, by
// step or handler label, the known outputs whose default mock placeholder
// does not match the output's schema.
func checkFailClosed(dag *ir.DAG, handling Handling) *checker {
	return checkFailClosedWith(dag, handling, nil)
}

func checkFailClosedWith(dag *ir.DAG, handling Handling, defaultOutputRejects map[string][]string) *checker {
	c := &checker{
		mocks:                handling.Mocks,
		defaultMock:          handling.DefaultMock,
		real:                 toSet(handling.Real),
		params:               toSet(handling.Params),
		defaultOutputRejects: defaultOutputRejects,
	}
	c.checkDAG(dag, handling, len(handling.Real) > 0)
	return c
}

// checkDAG adds the sources of dag that handling leaves unhandled. In a case
// with a real step, every secret needs a value.
func (c *checker) checkDAG(dag *ir.DAG, handling Handling, hasRealSteps bool) {
	c.checkParams(dag.ParamDefs)
	if hasRealSteps {
		c.checkSecrets(dag, toSet(handling.Secrets))
	}
	if !handling.Precondition && slices.ContainsFunc(dag.Preconditions, (*ir.Condition).RunsCommand) {
		c.add(source{kind: sourceDAGPrecondition}, "precondition", "The DAG", "has a precondition that runs a command", "")
	}
	for _, step := range dag.Steps {
		c.checkStep("step "+stepLabel(step), stepLabel(step), step, stepKeys(step)...)
	}
	for _, h := range lifecycleHandlers(dag.HandlerOn) {
		c.checkStep(h.key, h.key, h.step, h.key)
	}
}

const (
	// noMock ends the sentence of a source that a mock of its step handles.
	noMock = " but has no mock"
	// needsTestValue says what a secret without a value does.
	needsTestValue = "needs a test value because a step runs for real"
	// handlerKeyPrefix starts every key that names a lifecycle handler.
	handlerKeyPrefix = "handler_on."
)

type checker struct {
	mocks                map[string]MockFields
	defaultMock          *MockFields
	defaultOutputRejects map[string][]string
	real                 map[string]struct{}
	params               map[string]struct{}
	// child, when set, starts the sentence of every finding, for the
	// sources of a child DAG that a real step runs, which no field of the
	// case handles.
	child    string
	findings []Finding
	// sources holds the source of each finding, in the same order.
	sources []source
}

// source is one unhandled source, as the fix of a case handles it.
type source struct {
	kind sourceKind
	// name is the param, or the DAG secret or credential ref.
	name string
	// target is the label of the step or handler the source is on.
	target string
}

// add records an unhandled source under its label, with the sentence that
// says what subject does. unhandled ends the sentence when the case could
// handle the source; the fix of the case says how.
func (c *checker) add(src source, label, subject, does, unhandled string) {
	message := subject + " " + does + unhandled + "."
	if c.child != "" {
		message = c.child + lowerFirst(subject) + " " + does + "."
	}
	c.findings = append(c.findings, Finding{Source: label, Message: message})
	c.sources = append(c.sources, src)
}

// lowerFirst returns text with its first letter in lower case, so a
// subject such as "Step" can continue a sentence.
func lowerFirst(text string) string {
	r, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToLower(r)) + text[size:]
}

func (c *checker) checkParams(defs []ir.ParamDef) {
	for _, def := range defs {
		if !hasCommandSubstitution(def.Eval) {
			continue
		}
		if _, ok := c.params[def.Name]; ok {
			continue
		}
		c.add(source{kind: sourceParam, name: def.Name}, "param "+def.Name, fmt.Sprintf("Param %q", def.Name), "is computed by a command", "")
	}
}

// checkSecrets reports each DAG secret and credential ref without a
// value, since a real step may read any of them. Refs come in lexicographic
// order.
func (c *checker) checkSecrets(dag *ir.DAG, values map[string]struct{}) {
	for _, secret := range dag.Secrets {
		if _, ok := values[secret.Name]; !ok {
			c.add(source{kind: sourceSecret, name: secret.Name}, "secret "+secret.Name, fmt.Sprintf("Secret %q", secret.Name), needsTestValue, "")
		}
	}
	refs := make([]string, 0, len(dag.CredentialRefs))
	for _, ref := range dag.CredentialRefs {
		refs = append(refs, ref.Ref)
	}
	slices.Sort(refs)
	for _, ref := range slices.Compact(refs) {
		if _, ok := values[ref]; !ok {
			c.add(source{kind: sourceSecret, name: ref}, "secret "+ref, fmt.Sprintf("Credential %q", ref), needsTestValue, "")
		}
	}
}

// checkStep reports the sources of a step or handler that its mock and real,
// looked up by keys, leave unhandled. target labels the step or handler in
// the sources it records.
func (c *checker) checkStep(label, target string, step ir.Step, keys ...string) {
	mock, mocked := c.lookupMock(keys)
	real := c.isReal(keys)
	// Spec 101 narrows which steps take the default mock and when its
	// results replace a side-effect-free action. No narrowing changes a
	// finding, so it applies to every step and handler the case does not
	// name.
	defaulted := false
	if !mocked && !real && c.defaultMock != nil {
		mock, mocked = *c.defaultMock, true
		defaulted = true
	}
	replaced := replacesAction(step, mocked, mock, real)
	offenses := stepOffenses(step, mock, replaced, real)
	if defaulted {
		for _, name := range c.defaultOutputRejects[target] {
			offenses = append(offenses, offense{
				kind:      sourceDefaultOutput,
				does:      fmt.Sprintf("needs a mock with output %q", name),
				unhandled: "; the default mock value does not match its schema",
			})
		}
		slices.SortStableFunc(offenses, func(a, b offense) int { return cmp.Compare(a.kind, b.kind) })
	}
	// A test settles no wait of a child run, so a child step that waits for
	// a person is a source even when the wait needs no values.
	if c.child != "" && (step.HumanTask != nil || step.Approval != nil) && !waitNeedingValues(step) {
		offenses = append(offenses, offense{kind: sourceWait, does: "waits for a person"})
	}
	for _, o := range offenses {
		subject := fmt.Sprintf("Step %q", target)
		if o.body != "" {
			subject = fmt.Sprintf("Body step %q of step %q", o.body, target)
		}
		c.add(source{kind: o.kind, target: target}, label+o.label, subject, o.does, o.unhandled)
	}
}

func (c *checker) lookupMock(keys []string) (MockFields, bool) {
	for _, key := range keys {
		if mock, ok := c.mocks[key]; ok {
			return mock, true
		}
	}
	return MockFields{}, false
}

func (c *checker) isReal(keys []string) bool {
	return slices.ContainsFunc(keys, func(key string) bool {
		_, ok := c.real[key]
		return ok
	})
}

// stepKeys returns the keys a case may name a step by: its name and its id.
// A key that starts with handler_on. always names a handler, so a step name
// of that form is no key.
func stepKeys(step ir.Step) []string {
	var keys []string
	if !strings.HasPrefix(step.Name, handlerKeyPrefix) {
		keys = append(keys, step.Name)
	}
	if step.ID != "" && step.ID != step.Name {
		keys = append(keys, step.ID)
	}
	return keys
}

// stepLabel names a step in a finding: its id, or its name when it has none.
func stepLabel(step ir.Step) string {
	if step.ID != "" {
		return step.ID
	}
	return step.Name
}

// replacesAction reports whether a mock replaces the step's action: it sets a
// result field, or the action is neither side-effect free nor real.
func replacesAction(step ir.Step, mocked bool, mock MockFields, real bool) bool {
	return mocked && (len(mock.Results) > 0 || !real && !sideEffectFree(step))
}

// sourceKind orders the sources of one step as the fail-closed table lists
// them, followed by the sources that are not on a step.
type sourceKind int

const (
	sourceAction sourceKind = iota
	sourcePrecondition
	sourceRepeatCondition
	sourceOutputFile
	sourceContinuous
	sourceDefaultOutput
	sourceForeachBody
	sourceWait
	sourceParam
	sourceSecret
	sourceDAGPrecondition
)

// offense is one unhandled source of a step: what the step does, and the
// end of the sentence when a mock of the step handles it. label extends the
// step's label, and body names the body step, for a source of a foreach
// body.
type offense struct {
	kind      sourceKind
	label     string
	body      string
	does      string
	unhandled string
}

// stepOffenses returns the sources of a step, its foreach body included,
// that its mock and real leave unhandled.
func stepOffenses(step ir.Step, mock MockFields, replaced, real bool) []offense {
	offenses := ownOffenses(step, mock, replaced, real)
	if step.Foreach != nil && !replaced {
		offenses = append(offenses, bodyOffenses(step)...)
	}
	slices.SortStableFunc(offenses, func(a, b offense) int { return cmp.Compare(a.kind, b.kind) })
	return offenses
}

// bodyOffenses returns the sources of a foreach step's body. A body step
// takes no mock and no real, so only a mock of the foreach step handles them.
func bodyOffenses(step ir.Step) []offense {
	var offenses []offense
	for _, body := range flattenBody(step.Foreach.Steps) {
		for _, o := range ownOffenses(body, MockFields{}, false, false) {
			o.kind = sourceForeachBody
			o.label = ", body step " + stepLabel(body)
			o.body = stepLabel(body)
			o.unhandled = fmt.Sprintf(", so step %q needs a mock", stepLabel(step))
			offenses = append(offenses, o)
		}
	}
	return offenses
}

// ownOffenses returns the sources of one step, not counting its foreach
// body, that its mock and real leave unhandled.
func ownOffenses(step ir.Step, mock MockFields, replaced, real bool) []offense {
	// The step's own action runs without the case naming it.
	runsUnnamed := !replaced && !real

	var offenses []offense
	add := func(kind sourceKind, does, unhandled string) {
		offenses = append(offenses, offense{kind: kind, does: does, unhandled: unhandled})
	}
	// A human task runs no action, and a foreach body is checked step by step.
	if step.HumanTask == nil && step.Foreach == nil && !sideEffectFree(step) && runsUnnamed {
		add(sourceAction, "runs "+describeAction(step), noMock)
	}
	if !real && !mock.Precondition && slices.ContainsFunc(step.Preconditions, (*ir.Condition).RunsCommand) {
		add(sourcePrecondition, "has a precondition that runs a command", "")
	}
	if !real && step.RepeatPolicy.Condition.RunsCommand() && !scriptsEveryCondition(mock) {
		add(sourceRepeatCondition, "repeats on a condition that runs a command", "")
	}
	if runsUnnamed && readsOutputFile(step) {
		add(sourceOutputFile, "reads its outputs from a file", noMock)
	}
	if runsUnnamed && isContinuous(step) && sideEffectFree(step) {
		add(sourceContinuous, "repeats without a limit", noMock)
	}
	if waitNeedingValues(step) && !mock.Review {
		add(sourceWait, "waits for values the test does not give", "")
	}
	return offenses
}

// sideEffectFree reports whether the step's action may run for real in a
// test without the case naming it.
func sideEffectFree(step ir.Step) bool {
	switch {
	case step.Nodes != nil:
		// A step with nodes starts a child run on each matched inventory node.
		return false
	case step.Foreach != nil:
		return len(bodyOffenses(step)) == 0
	default:
		return registry.ExecutorCapabilitiesFor(step.ExecutorConfig.Type).SideEffectFree
	}
}

// hasCommandSubstitution reports whether an eval holds backtick or $()
// command substitution, the only part of an eval that runs a command
// (Spec 011). Escaped and unclosed forms count too, so the check errs toward
// asking the test for a value.
func hasCommandSubstitution(eval string) bool {
	return strings.Contains(eval, "`") || strings.Contains(eval, "$(")
}

func scriptsEveryCondition(mock MockFields) bool {
	return len(mock.Results) > 0 && !slices.ContainsFunc(mock.Results, func(r ResultFields) bool {
		return !r.Condition
	})
}

func readsOutputFile(step ir.Step) bool {
	for _, entry := range step.StructuredOutput {
		if entry.From == ir.StepOutputSourceFile {
			return true
		}
	}
	return false
}

// waitNeedingValues reports whether the step waits for values from a
// person, as Spec 101 defines a wait that needs values: one that does not
// complete with no values.
func waitNeedingValues(step ir.Step) bool {
	return step.HumanTask != nil && formNeedsValues(step.HumanTask.Form) ||
		step.Approval != nil && len(step.Approval.Required) > 0
}

// formNeedsValues reports whether completing a human.task with no values
// fails, as the completion path validates its input.
func formNeedsValues(form json.RawMessage) bool {
	_, err := spec.ValidateHumanTaskInputs(form, nil, false)
	return err != nil
}

// isContinuous reports whether the step repeats with no limit (Spec 083). A
// limit that resolves at run time counts as a limit, as Spec 101 defines a
// continuous step.
func isContinuous(step ir.Step) bool {
	rp := step.RepeatPolicy
	return rp.RepeatMode != "" && rp.Limit <= 0 && rp.LimitStr == ""
}

// flattenBody returns the steps of a foreach body, each nested foreach step
// followed by its own body.
func flattenBody(steps []ir.Step) []ir.Step {
	var flat []ir.Step
	for _, step := range steps {
		flat = append(flat, step)
		if step.Foreach != nil {
			flat = append(flat, flattenBody(step.Foreach.Steps)...)
		}
	}
	return flat
}

// lifecycleHandler is a handler the DAG defines, with the key a case names it
// by.
type lifecycleHandler struct {
	key  string
	kind ir.HandlerType
	step ir.Step
}

func lifecycleHandlers(on ir.HandlerOn) []lifecycleHandler {
	events := []struct {
		name string
		kind ir.HandlerType
		step *ir.Step
	}{
		{"init", ir.HandlerOnInit, on.Init},
		{"success", ir.HandlerOnSuccess, on.Success},
		{"failure", ir.HandlerOnFailure, on.Failure},
		{"abort", ir.HandlerOnAbort, on.Abort},
		{"exit", ir.HandlerOnExit, on.Exit},
		{"wait", ir.HandlerOnWait, on.Wait},
	}
	var handlers []lifecycleHandler
	for _, event := range events {
		if event.step != nil {
			handlers = append(handlers, lifecycleHandler{key: handlerKeyPrefix + event.name, kind: event.kind, step: *event.step})
		}
	}
	return handlers
}

func toSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}
