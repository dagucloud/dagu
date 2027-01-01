// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/ir"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// caseSources holds the merged fields of a case that validate checks against
// the tested DAG.
type caseSources struct {
	file        fileSpec
	params      []entry
	mocks       []keyedMock
	real        []*stepTarget
	defaultMock *mockSpec
}

// validate reports the case fields the tested DAG rejects, applies the
// default mock, and returns the sources the case leaves unhandled under the
// fail-closed rule.
func (b *caseBuilder) validate(c *Case, src caseSources) []Finding {
	for _, e := range src.file.secrets {
		known := slices.ContainsFunc(b.dag.Secrets, func(s secretref.Ref) bool { return s.Name == e.name }) ||
			slices.ContainsFunc(b.dag.CredentialRefs, func(s secretref.Ref) bool { return s.Ref == e.name })
		if !known {
			b.failField("secrets."+e.name, "names no DAG secret or credential ref")
		}
	}
	if c.Precondition != nil && !slices.ContainsFunc(b.dag.Preconditions, (*ir.Condition).RunsCommand) {
		b.failField("precondition", "is set, but the DAG has no precondition that runs a command")
	}

	handling := Handling{
		Mocks:        make(map[string]MockFields, len(src.mocks)),
		Precondition: c.Precondition != nil,
		Secrets:      slices.Collect(maps.Keys(c.Secrets)),
	}
	for _, e := range src.params {
		handling.Params = append(handling.Params, e.name)
	}
	for _, t := range src.real {
		handling.Real = append(handling.Real, t.label)
	}
	for _, m := range src.mocks {
		handling.Mocks[m.target.label] = mockFields(m.mock)
	}
	if src.defaultMock != nil {
		fields := mockFields(*src.defaultMock)
		handling.DefaultMock = &fields
		b.applyDefaultMock(c, *src.defaultMock, src)
	}
	check := checkFailClosed(b.dag, handling, b.defaultOutputRejects)
	b.buildFix(c, check.sources, src.mocks)
	return check.findings
}

// checkReal reports a step that real cannot take.
func (b *caseBuilder) checkReal(label, key string, t *stepTarget) {
	if t.step.Foreach != nil {
		b.failField(label, "names %q, a foreach step, which cannot run for real; mock it", key)
	}
}

// checkShape reports a mock that mixes results with inline result fields,
// or sets an empty results.
func (b *caseBuilder) checkShape(label string, m mockSpec) {
	if m.inline != nil && m.results != nil {
		b.failField(label, "sets results together with inline result fields")
	}
	if m.results != nil && len(m.results) == 0 {
		b.failField(label+".results", "must hold at least one result")
	}
}

// checkMock reports the fields of a mock under mocks that the step it names
// rejects (Spec 101, Invalid Mocks).
func (b *caseBuilder) checkMock(label string, step *ir.Step, m mockSpec, results []labeledResult, real bool) {
	b.checkShape(label, m)
	switch {
	case len(results) > 0 && real:
		b.failField(label, "sets a result field on a step that runs for real; set only precondition and review")
	case len(results) > 0 && step.HumanTask != nil:
		b.failField(label, "sets a result field on a human.task step, which has no action to replace")
	}
	if m.precondition != nil && !slices.ContainsFunc(step.Preconditions, (*ir.Condition).RunsCommand) {
		b.failField(label+".precondition", "is set, but the step has no precondition that runs a command")
	}
	for _, r := range results {
		if r.spec.condition != nil && !step.RepeatPolicy.Condition.RunsCommand() {
			b.failField(r.label+".condition", "is set, but the step has no repeat condition that runs a command")
		}
	}
	if m.review != nil && step.HumanTask == nil && step.Approval == nil {
		b.failField(label+".review", "is set, but the step does not wait for a person")
	}
	if !real && step.HumanTask == nil && mockReplaces(step, len(results) > 0, real) {
		b.checkOutputs(label, *step, results)
	}
}

// checkReview reports a review that the wait it settles rejects.
func (b *caseBuilder) checkReview(label string, step *ir.Step, r *reviewSpec, review *Review) {
	values := label + ".values"
	switch {
	case step.HumanTask != nil && review.Reject:
		b.failField(label+".decision", "rejects a human.task, which cannot be rejected; approve it with values")
	case step.HumanTask != nil:
		if _, err := spec.ValidateHumanTaskInputs(step.HumanTask.Form, review.Values, false); err != nil {
			b.failField(values, "holds values the task's form rejects: %v", err)
		}
	case step.Approval != nil:
		for _, v := range r.values {
			if !v.scalar {
				b.failField(values+"."+v.name, "must be a scalar")
			}
		}
		if review.Reject {
			return
		}
		var undeclared []string
		for _, v := range r.values {
			if !slices.Contains(step.Approval.Input, v.name) {
				undeclared = append(undeclared, v.name)
			}
		}
		if len(undeclared) > 0 {
			b.failField(values, "holds values that approval.input does not declare: %s", strings.Join(undeclared, ", "))
		}
		var missing []string
		for _, name := range step.Approval.Required {
			if text, _ := review.Values[name].(string); strings.TrimSpace(text) == "" {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			b.failField(values, "leaves out required inputs %s", strings.Join(missing, ", "))
		}
	}
}

// applyDefaultMock validates the default mock and sets it as the script of
// each step and handler that needs handling and that mocks and real do not
// name.
func (b *caseBuilder) applyDefaultMock(c *Case, m mockSpec, src caseSources) {
	b.checkShape("default_mock", m)
	results := b.results("default_mock", m)
	for _, r := range results {
		if r.spec.outputs != nil {
			b.failField(r.label+".outputs", "is set, but the default mock sets no outputs; mock the step under mocks to set them")
		}
	}
	// Its values are checked once here, and its review again against each
	// waiting step it settles.
	b.met("default_mock.precondition", m.precondition)
	b.review("default_mock.review", &ir.Step{}, m.review)
	for _, t := range b.steps.all {
		mocked := slices.ContainsFunc(src.mocks, func(m keyedMock) bool { return m.target == t })
		if mocked || slices.Contains(src.real, t) {
			continue
		}
		if s, ok := b.defaultScript(t, m, results); ok {
			if rejected := rejectedDefaultOutputs(*t.step, s); len(rejected) > 0 {
				if b.defaultOutputRejects == nil {
					b.defaultOutputRejects = make(map[string][]string)
				}
				b.defaultOutputRejects[t.label] = rejected
			}
			c.setScript(t, s)
			c.DefaultMocked = append(c.DefaultMocked, t.label)
		}
	}
}

// rejectedDefaultOutputs returns the sorted names of the known outputs whose
// default mock placeholder does not match the output's schema.
func rejectedDefaultOutputs(step ir.Step, s Script) []string {
	known, _ := stepOutputs(step)
	rejected := make(map[string]struct{})
	for _, r := range s.Results {
		for name, value := range r.Outputs {
			decl, ok := known[name]
			if !ok || decl.Schema == nil {
				continue
			}
			if !spec.DeclaredOutputMatches(decl, value) {
				rejected[name] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(rejected))
}

// defaultScript returns how the default mock handles a step that needs
// handling, with only the fields that handle one of its sources. It reports
// false for a step with no source, which runs as it would without a mock.
func (b *caseBuilder) defaultScript(t *stepTarget, m mockSpec, results []labeledResult) (Script, bool) {
	step := *t.step
	if len(stepOffenses(step, MockFields{}, false, false)) == 0 {
		return Script{}, false
	}
	s := Script{DefaultMock: true}
	repeatCommand := step.RepeatPolicy.Condition.RunsCommand()
	// On a side-effect-free action, results replace it only where a replaced
	// action handles a source.
	resultSource := isContinuous(step) || readsOutputFile(step) || repeatCommand
	if step.HumanTask == nil && (!sideEffectFree(step) || len(results) > 0 && resultSource) {
		s.ReplacesAction = true
		s.Results = defaultOutputs(step, resultsOf(results))
		if !repeatCommand {
			for i := range s.Results {
				s.Results[i].Condition = nil
			}
		}
	}
	if slices.ContainsFunc(step.Preconditions, (*ir.Condition).RunsCommand) {
		s.Precondition = b.met("default_mock.precondition", m.precondition)
	}
	if waitNeedingValues(step) {
		s.Review = b.review("default_mock.review", &step, m.review)
	}
	return s, true
}

// defaultOutputs makes each successful result of the default mock publish
// every known output of the step, as an empty string or as null for a json
// output, also when a run of the step can publish more names.
func defaultOutputs(step ir.Step, results []Result) []Result {
	known, _ := stepOutputs(step)
	if len(known) == 0 {
		return results
	}
	if len(results) == 0 {
		results = []Result{{}}
	}
	for i := range results {
		if results[i].ExitCode != 0 {
			continue
		}
		results[i].Outputs = make(map[string]any, len(known))
		for name, decl := range known {
			results[i].Outputs[name] = ""
			if decl.Type == ir.StepDeclaredOutputTypeJSON {
				results[i].Outputs[name] = nil
			}
		}
	}
	return results
}

// outputNamePattern is the form of an output name on a step with runtime
// outputs.
var outputNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// checkOutputs checks the outputs of the results of a mock that replaces a
// step's action. With no results, the step takes one successful result with
// no output.
func (b *caseBuilder) checkOutputs(label string, step ir.Step, results []labeledResult) {
	if len(results) == 0 {
		results = []labeledResult{{label: label}}
	}
	known, runtime := stepOutputs(step)
	for _, r := range results {
		path, outputs := r.label+".outputs", r.spec.outputs
		switch {
		case outputs != nil && step.ID == "":
			b.failField(path, "is set, but the step has no id, so no reference can read its outputs; give the step an id")
		case runtime:
			for name, value := range outputs {
				decl, ok := known[name]
				switch {
				case !outputNamePattern.MatchString(name):
					b.failField(path+"."+name, "is not a valid output name")
				case ok && !spec.DeclaredOutputMatches(decl, value):
					b.failField(path+"."+name, "does not match its schema")
				}
			}
		case step.ID != "":
			// A step without an id cannot set outputs, so it is not asked
			// for its known ones either.
			b.checkKnownOutputs(path, known, outputs, r.spec.exitCode == 0)
		}
	}
}

// checkKnownOutputs checks the outputs a result sets on a step with known
// outputs. Each declared one takes a value its type takes, and a successful
// result sets every known output and no other name.
func (b *caseBuilder) checkKnownOutputs(path string, known map[string]ir.StepOutputDeclaration, outputs map[string]any, succeeds bool) {
	var missing []string
	for name := range known {
		if _, ok := outputs[name]; !ok && succeeds {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		b.failField(path, "leaves out declared outputs %s", strings.Join(missing, ", "))
	}
	for name, value := range outputs {
		decl, ok := known[name]
		_, isString := value.(string)
		typeOK := true
		switch {
		case !ok && succeeds:
			b.failField(path+"."+name, "is not an output the step declares")
		case ok && decl.Source == "" && decl.Type != ir.StepDeclaredOutputTypeJSON && !isString:
			b.failField(path+"."+name, "must be a string, as the step declares it with type string")
			typeOK = false
		}
		if ok && typeOK && decl.Schema != nil && !spec.DeclaredOutputMatches(decl, value) {
			b.failField(path+"."+name, "does not match its schema")
		}
	}
}

// outputExpects returns the output assertions on a step, each marked when
// the step declares its output with type: json. An assertion on a name that
// a step with known outputs does not declare makes the case invalid.
func (b *caseBuilder) outputExpects(label string, step ir.Step, outputs []OutputExpect) []OutputExpect {
	known, runtime := stepOutputs(step)
	outputs = slices.Clone(outputs)
	for i, o := range outputs {
		decl, ok := known[o.Name]
		switch {
		case ok:
			outputs[i].JSON = decl.Type == ir.StepDeclaredOutputTypeJSON
		case !runtime && len(known) > 0:
			b.failField(label+".outputs."+o.Name, "is not an output the step declares")
		}
	}
	return outputs
}

// stepOutputs returns a step's known outputs by name, and reports whether it
// has runtime outputs, whose names only a run reveals (Spec 101).
func stepOutputs(step ir.Step) (map[string]ir.StepOutputDeclaration, bool) {
	decls, runtime := spec.StepOutputs(step)
	if step.ExecutorConfig.Type == ir.ExecutorTypeDAGEnqueue || step.Parallel != nil || step.Nodes != nil {
		// A real run publishes the outputs of these children as a list, not
		// by name.
		runtime = true
	}
	known := make(map[string]ir.StepOutputDeclaration, len(decls))
	for _, decl := range decls {
		if _, ok := known[decl.Name]; !ok {
			known[decl.Name] = decl
		}
	}
	return known, runtime
}

// mockFields reports the fields of a mock to the fail-closed checker.
func mockFields(m mockSpec) MockFields {
	fields := MockFields{Precondition: m.precondition != nil, Review: m.review != nil}
	if m.inline != nil {
		fields.Results = append(fields.Results, ResultFields{Condition: m.inline.condition != nil})
	}
	for _, r := range m.results {
		fields.Results = append(fields.Results, ResultFields{Condition: r.condition != nil})
	}
	return fields
}
