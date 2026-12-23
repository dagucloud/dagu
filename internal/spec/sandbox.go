// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
)

// Spec 117, "The Field sandbox". The parsers read its value; resolveSandboxes
// applies the rules that need the whole DAG.

const sandboxKey = "sandbox"

const (
	defaultSandboxCPUs         = 2
	defaultSandboxMemory int64 = 4 << 30
	defaultSandboxDisk   int64 = 20 << 30
)

var defaultSandboxExclude = []string{"node_modules", ".venv"}

var (
	sandboxNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// sandboxNameTextPattern matches the text of a name around its references.
	sandboxNameTextPattern = regexp.MustCompile(`^[a-z0-9-]{0,63}$`)
	sandboxSizePattern     = regexp.MustCompile(`^([1-9][0-9]*)(MiB|GiB)$`)
)

// sandboxFields are the keys that describe a sandbox.
var sandboxFields = []string{"image", "name", "exclude", "network", "cpus", "memory", "disk"}

// sandboxVariableExpression matches the expression of a braced reference that
// reads a variable: NAME, env.NAME, or #NAME, followed by a path, such as
// .key, or by a shell operator and its word, such as :-22.
var sandboxVariableExpression = regexp.MustCompile(`^#?(?:env\.)?([A-Za-z_][A-Za-z0-9_]*)(.*)$`)

// undefinedVariable says why a variable of an image or a name has no value.
const undefinedVariable = "is neither a declared param nor in the env of the DAG"

// sandboxReferenceRule ends the error of an image or a name with another
// reference.
const sandboxReferenceRule = "can refer only to params that the DAG declares by name and to the env of the DAG, whose values it takes when the run starts"

// daguRunVariables are variables that Dagu sets for a run or a step and that
// neither runenv.IsNonTransferableRunEnvKey nor the prefix DAGU_ covers.
var daguRunVariables = []string{runenv.EnvKeyWebhookPayloadFile, runenv.EnvKeyTraceParent, runenv.EnvKeyTraceState}

func sandboxEnabled(ctx buildContext) bool {
	return ctx.ctx != nil && config.GetConfig(ctx.ctx).SandboxEnabled
}

// checkSandboxEnabled returns an error for the key sandbox of the DAG or step
// that location names when the configuration leaves sandboxes off. The key then
// reads as one that does not exist.
func checkSandboxEnabled(ctx buildContext, location string) error {
	if sandboxEnabled(ctx) {
		return nil
	}
	return &ir.ValidationError{Field: sandboxKey, Err: fmt.Errorf("%s: unknown field %q", location, sandboxKey), Located: true}
}

// buildSandbox reads the key sandbox of the DAG: the description of a sandbox,
// or the name of one that the document describes. Both are empty without the
// key.
func buildSandbox(ctx buildContext, d *dag) (*ir.Sandbox, string, error) {
	if !d.sandboxSet {
		return nil, "", nil
	}
	if err := checkSandboxEnabled(ctx, dagLocation("")); err != nil {
		return nil, "", err
	}
	if d.Sandbox == false {
		return nil, "", ir.NewValidationError(sandboxKey, nil,
			errors.New("false is valid only on a step, which it runs on the host"))
	}
	return parseSandbox(d.Sandbox)
}

// buildStepSandbox reads the key sandbox of the step.
func buildStepSandbox(ctx stepBuildContext, s *step, result *ir.Step) error {
	// A handler under a key in another letter case has no raw map, so only
	// the decoded value tells that it has the key.
	if s.Sandbox == nil && !s.sandboxSet {
		return nil
	}
	if err := checkSandboxEnabled(ctx.buildContext, ctx.location); err != nil {
		return err
	}
	if s.Sandbox == false {
		result.SandboxOff = true
		return nil
	}
	described, name, err := parseSandbox(s.Sandbox)
	result.Sandbox, result.SandboxRef = described, name
	return err
}

func baseSandboxError(path string) error {
	return ir.NewValidationError(path, nil,
		errors.New("a base config cannot have a sandbox; set it in the DAG that needs it"))
}

// parseSandbox reads value: the description of a sandbox, or the name of one
// that the document describes.
func parseSandbox(value any) (*ir.Sandbox, string, error) {
	switch v := value.(type) {
	case string:
		if err := validateSandboxName(v); err != nil {
			return nil, "", ir.NewValidationError(sandboxKey, nil, err)
		}
		return nil, v, nil
	case map[string]any:
		described, err := parseSandboxObject(v)
		return described, "", err
	default:
		return nil, "", ir.NewValidationError(sandboxKey, nil,
			fmt.Errorf("must be an object with an image, or the name of a sandbox, got %T", value))
	}
}

func parseSandboxObject(raw map[string]any) (*ir.Sandbox, error) {
	result := &ir.Sandbox{
		Exclude: slices.Clone(defaultSandboxExclude),
		CPUs:    defaultSandboxCPUs,
		Memory:  defaultSandboxMemory,
		Disk:    defaultSandboxDisk,
	}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if err := setSandboxField(result, key, raw[key]); err != nil {
			return nil, ir.NewValidationError(sandboxKey+"."+key, nil, err)
		}
	}
	if result.Image == "" {
		return nil, ir.NewValidationError(sandboxKey, nil, errors.New("image is required"))
	}
	return result, nil
}

func setSandboxField(result *ir.Sandbox, key string, value any) (err error) {
	switch key {
	case "image":
		result.Image, err = sandboxText(value)
	case "name":
		if result.Name, err = sandboxText(value); err == nil {
			err = validateSandboxName(result.Name)
		}
	case "exclude":
		result.Exclude, err = sandboxList(value, validateSandboxExclude)
	case "network":
		result.Network, err = sandboxList(value, validateSandboxNetwork)
	case "cpus":
		result.CPUs, err = sandboxCPUs(value)
	case "memory":
		result.Memory, err = sandboxSize(value)
	case "disk":
		result.Disk, err = sandboxSize(value)
	default:
		err = fmt.Errorf("unknown key; the keys are %s", listNames(sandboxFields))
	}
	return err
}

// sandboxText reads image or name. resolveSandboxes checks its references,
// which need the whole DAG.
func sandboxText(value any) (string, error) {
	text, ok := value.(string)
	text = strings.TrimSpace(text)
	if !ok || text == "" {
		return "", errors.New("must be a text that is not empty")
	}
	return text, nil
}

// validateSandboxName checks a name. A name with references, whose values the
// load does not know, is refused only when no values can make it valid.
func validateSandboxName(name string) error {
	text := cmnvalue.WithoutReferences(name)
	if sandboxNamePattern.MatchString(name) ||
		text != name && sandboxNameTextPattern.MatchString(text) && !strings.HasPrefix(name, "-") {
		return nil
	}
	return fmt.Errorf("the sandbox name %q must have 1 to 63 lowercase letters, digits, and -, and start with a letter or a digit", name)
}

// sandboxList reads a list of texts, each of which must pass check. An empty
// list is not nil.
func sandboxList(value any, check func(string) error) ([]string, error) {
	raw, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("must be a list of texts, got %T", value)
	}
	list := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("must be a list of texts, got an entry of %T", item)
		}
		if err := check(text); err != nil {
			return nil, fmt.Errorf("%q: %w", text, err)
		}
		list = append(list, text)
	}
	return list, nil
}

// validateSandboxExclude checks an entry of exclude, a path of the sandbox,
// which is a Linux system on every host.
func validateSandboxExclude(entry string) error {
	if strings.TrimSpace(entry) == "" || strings.ContainsAny(entry, `$\`) || path.IsAbs(entry) ||
		slices.Contains(strings.Split(entry, "/"), "..") || path.Clean(entry) == "." {
		return errors.New("must be a literal relative path below the working directory, without a .. element")
	}
	return nil
}

func validateSandboxNetwork(entry string) error {
	if strings.Contains(entry, "$") {
		return errors.New("must be literal; network takes no reference")
	}
	_, err := sandbox.ParseDestination(entry)
	return err
}

// sandboxCPUs reads cpus: a whole number of at least 1 that fits an int on
// every platform.
func sandboxCPUs(value any) (int, error) {
	number := reflect.ValueOf(value)
	var cpus int64
	switch {
	case number.CanInt():
		cpus = number.Int()
	case number.CanUint():
		// A number over the range of int64 stays too large.
		cpus = int64(min(number.Uint(), math.MaxInt64)) //nolint:gosec // min bounds it.
	default:
		// The type tells "2" and 2.0 from the number 2.
		return 0, fmt.Errorf("must be a whole number, got %#v of type %T", value, value)
	}
	switch {
	case cpus < 1:
		return 0, fmt.Errorf("must be at least 1, got %d", cpus)
	case cpus > math.MaxInt32:
		return 0, fmt.Errorf("%v is too large", value)
	}
	return int(cpus), nil
}

func sandboxSize(value any) (int64, error) {
	text, _ := value.(string)
	match := sandboxSizePattern.FindStringSubmatch(text)
	if match == nil {
		return 0, fmt.Errorf("must be a whole number with MiB or GiB, such as 4GiB, got %v", value)
	}
	shift := 20
	if match[2] == "GiB" {
		shift = 30
	}
	number, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || number > (1<<62)>>shift {
		return 0, fmt.Errorf("%s is too large", text)
	}
	return number << shift, nil
}

// sandboxResolver settles the sandbox of each step of a DAG.
type sandboxResolver struct {
	dag   *ir.DAG
	named map[string]*ir.Sandbox
	refs  sandboxReferences
	// inheritConnection reports that a harness.run attempt without a
	// connection takes llm.connection, as under ai.require_connections.
	inheritConnection bool
	errs              ir.ErrorList
}

// sandboxReferences tells what the references of an image or a name read in
// a DAG.
type sandboxReferences struct {
	// steps holds the name and the ID of each step.
	steps map[string]bool
	// params holds the names of the params that the DAG declares by name.
	params map[string]bool
	// consts holds the consts of the DAG, base config included.
	consts map[string]any
	// env maps each variable of the env of the DAG, base config included, to
	// the values of its entries as written.
	env map[string][]string
}

// resolveSandboxes gives the DAG its sandbox and each step the sandbox that it
// names, and marks the steps that run in the sandbox of the DAG.
func (s *dagBuildState) resolveSandboxes() {
	if s.ctx.opts.Has(buildFlagOnlyMetadata) {
		return
	}
	if s.ctx.opts.Has(buildFlagBaseDefinition) {
		s.errs = append(s.errs, baseSandboxErrors(s.ctx, s.spec, s.result)...)
		return
	}
	described, name, err := buildSandbox(s.ctx, s.spec)
	if err != nil {
		s.errs = append(s.errs, err)
		return
	}
	hasDAGSandbox := described != nil || name != ""
	if !hasDAGSandbox && !anyStepHasSandboxKey(s.result) {
		return
	}
	steps := sandboxSteps(s.result)
	r := &sandboxResolver{
		dag:               s.result,
		named:             map[string]*ir.Sandbox{},
		refs:              newSandboxReferences(s.result, slices.Concat(s.ctx.baseEnv.Entries(), s.spec.Env.Entries()), steps),
		inheritConnection: config.GetConfig(s.ctx.ctx).AI.RequireConnections,
	}
	r.describe(sandboxKey, described)
	for _, ts := range steps {
		r.describe(ts.path+"."+sandboxKey, ts.step.Sandbox)
	}
	if hasDAGSandbox {
		if s.result.Container != nil {
			r.fail(sandboxKey, errors.New("a DAG cannot have both sandbox and container"))
		}
		if name != "" {
			described = r.lookUp(sandboxKey, name)
		}
		s.result.Sandbox = described
	}
	for _, ts := range steps {
		r.resolve(ts.path+"."+sandboxKey, ts.step)
	}
	s.errs = append(s.errs, r.errs...)
}

// baseSandboxErrors refuses each place where d, a base config that builds to
// built, has the key sandbox: d itself, and its steps and handlers.
// checkTemplateSandbox covers its templates when steps expand them.
func baseSandboxErrors(ctx buildContext, d *dag, built *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	if d.sandboxSet {
		if err := checkSandboxEnabled(ctx, dagLocation("")); err != nil {
			return append(errs, err)
		}
		errs = append(errs, baseSandboxError(sandboxKey))
	}
	for _, ts := range sandboxSteps(built) {
		if hasSandboxKey(ts.step) {
			errs = append(errs, baseSandboxError(ts.path+"."+sandboxKey))
		}
	}
	return errs
}

// checkTemplateSandbox refuses the key sandbox in rendered, what template
// expands a step to, when the step is part of the expansion of a template of
// the base config. Values there can come from the base config, also through
// the defaults of an input, so no template sets sandbox on such a step. With
// sandboxes off, the key is an unknown field of the step.
func checkTemplateSandbox(ctx stepBuildContext, template *customStepType, rendered map[string]any) error {
	if ctx.baseTemplate == nil || !sandboxEnabled(ctx.buildContext) {
		return nil
	}
	field := sandboxFieldOf(rendered)
	if field == "" {
		return nil
	}
	err := fmt.Errorf("%s of the base config cannot set sandbox, also not from its input; set it in the DAG that needs it",
		customDefinitionErrorContext(template))
	if !template.fromBaseConfig {
		err = fmt.Errorf("%s cannot set sandbox in a step that %s of the base config expands; set it in the DAG, on the step itself",
			customDefinitionErrorContext(template), customDefinitionErrorContext(ctx.baseTemplate))
	}
	return ir.NewValidationError(field, nil, err)
}

// sandboxFieldOf returns the path of a key sandbox in step, a step as
// written, or in a step of its foreach body at any depth, or "". Keys match
// in any letter case, as the step decoder matches them.
func sandboxFieldOf(step map[string]any) string {
	for _, key := range slices.Sorted(maps.Keys(step)) {
		switch {
		case strings.EqualFold(key, sandboxKey):
			return key
		case strings.EqualFold(key, "foreach"):
			foreach, _ := step[key].(map[string]any)
			body, _ := foreach["steps"].([]any)
			for i, item := range body {
				bodyStep, _ := item.(map[string]any)
				if field := sandboxFieldOf(bodyStep); field != "" {
					return fmt.Sprintf("%s.steps[%d].%s", key, i, field)
				}
			}
		}
	}
	return ""
}

// hasSandboxKey reports whether the step was written with the key sandbox.
func hasSandboxKey(step *ir.Step) bool {
	return step.Sandbox != nil || step.SandboxRef != "" || step.SandboxOff
}

func anyStepHasSandboxKey(dag *ir.DAG) bool {
	found := false
	walkSteps(dag, func(step ir.Step, _ string) {
		found = found || hasSandboxKey(&step)
	})
	return found
}

// sandboxSteps returns each step and handler of dag, and each step of a
// foreach body at any depth, with the path of its spec field. It gives dag its
// own copy of the steps and of each foreach body first: a DAG that writes no
// steps shares them with its base config.
func sandboxSteps(dag *ir.DAG) []trustStep {
	var steps []trustStep
	var add func(path string, step *ir.Step)
	add = func(path string, step *ir.Step) {
		steps = append(steps, trustStep{path: path, step: step})
		if step.Foreach == nil {
			return
		}
		foreach := *step.Foreach
		foreach.Steps = slices.Clone(foreach.Steps)
		step.Foreach = &foreach
		for i := range foreach.Steps {
			add(fmt.Sprintf("%s.foreach.steps[%d]", path, i), &foreach.Steps[i])
		}
	}
	dag.Steps = slices.Clone(dag.Steps)
	for _, ts := range trustSteps(dag) {
		add(ts.path, ts.step)
	}
	return steps
}

func (r *sandboxResolver) fail(path string, err error) {
	r.errs = append(r.errs, ir.NewValidationError(path, nil, err))
}

// describe checks s, the value at path, and records it when it describes a
// named sandbox. Two descriptions of a name must have the same settings,
// defaults included.
func (r *sandboxResolver) describe(path string, s *ir.Sandbox) {
	if s == nil {
		return
	}
	for _, field := range []struct{ key, text string }{{"image", s.Image}, {"name", s.Name}} {
		if refusal := r.refs.refusal(field.text); refusal != "" {
			r.fail(path+"."+field.key, fmt.Errorf("%q %s", field.text, refusal))
		}
	}
	if s.Name == "" {
		return
	}
	known, ok := r.named[s.Name]
	if ok && !reflect.DeepEqual(known, s) {
		r.fail(path, fmt.Errorf("the sandbox %q is described two times with different settings; describe it once and name it elsewhere", s.Name))
		return
	}
	r.named[s.Name] = s
}

// newSandboxReferences collects what references can read in dag. env holds
// the entries of its env as written, base config first, and steps its steps,
// handlers, and foreach bodies.
func newSandboxReferences(dag *ir.DAG, env []types.EnvEntry, steps []trustStep) sandboxReferences {
	refs := sandboxReferences{
		steps:  map[string]bool{},
		params: map[string]bool{},
		consts: dag.Consts,
		env:    map[string][]string{},
	}
	for _, def := range dag.ParamDefs {
		// A positional param has a declaration without a name.
		if def.Name != "" {
			refs.params[def.Name] = true
		}
	}
	for _, entry := range env {
		refs.env[entry.Key] = append(refs.env[entry.Key], entry.Value)
	}
	for _, ts := range steps {
		refs.steps[ts.step.Name], refs.steps[ts.step.ID] = true, true
	}
	delete(refs.steps, "")
	return refs
}

// refusal returns why text, an image or a name, may have no value when the
// run starts, or "".
func (refs sandboxReferences) refusal(text string) string {
	if refusal := refs.textRefusal(text, false, map[string]bool{}); refusal != "" {
		return refusal + "; it " + sandboxReferenceRule
	}
	return ""
}

// textRefusal returns why text may have no value when the run starts, or "".
// text is an image or a name, or, when inEnvValue is set, a value of env that
// one of them reads, which can also refer to consts and to variables of the
// host, or a part of one of these. checked holds the variables of env whose
// values are or were checked.
func (refs sandboxReferences) textRefusal(text string, inEnvValue bool, checked map[string]bool) string {
	if containsCommandSubstitution(text) {
		return "runs a command"
	}
	if strings.Contains(cmnvalue.WithoutReferences(text), "$") {
		return "has a $ that starts no reference"
	}
	for _, name := range cmnvalue.PathReferenceNames(text) {
		if refs.steps[name] {
			return "refers to the step " + name
		}
	}
	for _, ref := range cmnvalue.References(text) {
		if refusal := refs.referenceRefusal(ref, inEnvValue, checked); refusal != "" {
			return refusal
		}
	}
	return ""
}

// referenceRefusal returns why ref, a reference in a text that textRefusal
// checks, may have no value when the run starts, or "".
func (refs sandboxReferences) referenceRefusal(ref string, inEnvValue bool, checked map[string]bool) string {
	expr, braced := strings.CutPrefix(ref, "${")
	if !braced {
		// $NAME, or a positional param, such as $1.
		if name := ref[1:]; !isPositionalName(name) {
			return refs.variableRefusal(name, inEnvValue, checked)
		}
		return "refers to " + ref
	}
	expr = strings.TrimSpace(strings.TrimSuffix(expr, "}"))
	var scope string
	if scopes := cmnvalue.ReferenceScopes(ref); len(scopes) == 1 {
		scope = scopes[0]
	}
	switch {
	case scope == "params" && expr != "params":
		if name := strings.TrimPrefix(expr, "params."); !refs.params[name] {
			return fmt.Sprintf("refers to %s, which the DAG does not declare", ref)
		}
		return ""
	case scope == "params" || strings.HasPrefix(expr, "params."):
		return fmt.Sprintf("refers to %s, which is not of the form ${params.NAME}", ref)
	case scope == "consts" && inEnvValue:
		if _, ok := refs.consts[strings.TrimPrefix(expr, "consts.")]; !ok {
			return fmt.Sprintf("refers to %s, which the DAG does not declare", ref)
		}
		return ""
	case scope != "" && scope != "env":
		return "refers to " + ref
	}
	match := sandboxVariableExpression.FindStringSubmatch(expr)
	if match == nil {
		return "refers to " + ref
	}
	name, rest := match[1], match[2]
	if strings.HasPrefix(rest, ".") {
		// A path in the value of the variable name, which textRefusal has
		// checked is not a step. In a value of env too, the variable must be
		// one of the DAG: the load cannot tell a variable of the host from a
		// scope, such as context in ${context.run.id.x}.
		if _, isEnvEntry := refs.env[name]; !isEnvEntry && !refs.params[name] {
			return fmt.Sprintf("refers to %s, a path in a variable that %s", ref, undefinedVariable)
		}
		return refs.variableRefusal(name, inEnvValue, checked)
	}
	if refusal := refs.variableRefusal(name, inEnvValue, checked); refusal != "" {
		return refusal
	}
	// The word of a shell operator, such as 22 in ${TAG:-22}.
	return refs.textRefusal(rest, inEnvValue, checked)
}

// variableRefusal returns why the variable name may have no value when the
// run starts, or "". inEnvValue reports that a value of env refers to it,
// where it can also be a variable of the host.
func (refs sandboxReferences) variableRefusal(name string, inEnvValue bool, checked map[string]bool) string {
	values, isEnvEntry := refs.env[name]
	switch {
	case setByDagu(name) || (isInternalRuntimeParam(name) && !refs.params[name]):
		return fmt.Sprintf("refers to %s, a variable that Dagu sets or reserves", name)
	case !inEnvValue && !isEnvEntry && !refs.params[name]:
		return fmt.Sprintf("refers to %s, which %s", name, undefinedVariable)
	case checked[name]:
		return ""
	}
	checked[name] = true
	for _, value := range values {
		if refusal := refs.textRefusal(value, true, checked); refusal != "" {
			return fmt.Sprintf("refers to %s, whose value in env %s", name, refusal)
		}
	}
	return ""
}

// setByDagu reports whether Dagu sets the variable name for a run or a step,
// also in place of an entry of env, or reserves it: Spec 006 reserves each
// name that starts with DAGU_.
func setByDagu(name string) bool {
	return runenv.IsNonTransferableRunEnvKey(name) || strings.HasPrefix(strings.ToUpper(name), "DAGU_") ||
		slices.ContainsFunc(daguRunVariables, func(variable string) bool { return strings.EqualFold(name, variable) })
}

func (r *sandboxResolver) lookUp(path, name string) *ir.Sandbox {
	described, ok := r.named[name]
	if !ok {
		r.fail(path, fmt.Errorf("no sandbox %q is described in this DAG; give one step or the DAG an object with this name and an image", name))
	}
	return described
}

// resolve settles the sandbox of the step at path. A step that would run in
// the sandbox of the DAG but cannot is an error, so that it does not run on
// the host unnoticed.
func (r *sandboxResolver) resolve(path string, step *ir.Step) {
	own := step.Sandbox != nil || step.SandboxRef != ""
	if step.SandboxOff || !own && (r.dag.Sandbox == nil || !defaultSandboxApplies(r.dag, step)) {
		return
	}
	if refusal := r.refusal(step); refusal != "" {
		if !own {
			refusal += "; set sandbox: false on the step to run it without the sandbox of the DAG"
		}
		r.fail(path, fmt.Errorf("step %q cannot run in a sandbox: %s", step.Name, refusal))
		return
	}
	switch {
	case step.SandboxRef != "":
		step.Sandbox = r.lookUp(path, step.SandboxRef)
	case !own:
		step.InheritsSandbox = true
	}
}

// defaultSandboxApplies reports whether the sandbox of the DAG is meant for the
// step: one that runs a command or an agent on the host that runs the DAG. A
// step with a container and an agent.run step count as such, so that they are
// errors unless they set sandbox: false.
func defaultSandboxApplies(dag *ir.DAG, step *ir.Step) bool {
	switch {
	case step.Nodes != nil, step.HumanTask != nil:
		return false
	case step.Container != nil, step.AgentRun != nil:
		return true
	case step.ExecutorConfig.Type == "harness":
		return !harnessRunsRemotely(step.ExecutorConfig.Config, dag.Harnesses)
	default:
		return isShellStep(step) && !dag.NodeRequired
	}
}

// refusal returns why the step cannot run in a sandbox, or "" when it can.
func (r *sandboxResolver) refusal(step *ir.Step) string {
	dag := r.dag
	// A human.task step has the executor type of a run step.
	harness, command := step.ExecutorConfig.Type == "harness", isShellStep(step) && step.HumanTask == nil
	switch {
	case step.Container != nil:
		return "it has a container"
	case dag.Container != nil:
		return "it runs in the container of the DAG"
	case step.Nodes != nil:
		return "a step with nodes runs on other hosts"
	case step.AgentRun != nil:
		return "agent.run does not support it yet"
	case step.ExecutorConfig.Type == "ssh":
		return "it runs its command over SSH on another host"
	case !harness && !command:
		return fmt.Sprintf("only run and harness.run steps can, not action %q", ActionName(step))
	case command && dag.NodeRequired:
		return "it runs on the node that the run is bound to"
	case command:
		return ""
	case harnessReachesRemoteAgent(step.ExecutorConfig.Config, dag.Harnesses):
		return "its provider or a fallback entry is a remote agent, which runs on another host"
	case step.Chat || step.AskUser || step.Conversation != "":
		return "chat, ask_user, and conversation do not support it yet"
	case len(step.HarnessMCPServers) > 0:
		return "mcp_servers does not support it yet"
	case len(agentcli.ModelConnections(*step, dag.Harnesses, dag.LLM, r.inheritConnection)) > 0:
		return "a model connection does not support it yet"
	default:
		return ""
	}
}

// harnessReachesRemoteAgent reports whether a provider attempt of a harness
// step connects to a remote ACP agent.
func harnessReachesRemoteAgent(config map[string]any, defs ir.HarnessDefinitions) bool {
	return slices.ContainsFunc(ir.HarnessAttempts(config), func(attempt map[string]any) bool {
		def := defs[harnessProviderName(attempt)]
		return def != nil && def.IsRemote()
	})
}

// sandboxWarnings reports, once each, the working directories of sandboxed
// steps that share more of the host than authors expect.
func sandboxWarnings(ctx buildContext, dag *ir.DAG) []string {
	var warnings []string
	var seen []string
	walkSteps(dag, func(step ir.Step, _ string) {
		if !step.Sandboxed() {
			return
		}
		dir := sandboxWorkingDir(ctx, dag, step)
		if dir == "" || slices.Contains(seen, dir) {
			return
		}
		seen = append(seen, dir)
		if what := broadWorkingDir(ctx, dir); what != "" {
			warnings = append(warnings, fmt.Sprintf(
				"DAG %q: the sandbox shares the working directory %s with the host, and it %s; set working_dir to the folder of the project",
				dag.Name, dir, what))
		}
	})
	return warnings
}

// sandboxWorkingDir returns the working directory of a step as the run
// resolves it, or "" when the load cannot know it: when a reference in it has
// no value yet, or when the run chooses it, as for a DAG without working_dir.
func sandboxWorkingDir(ctx buildContext, dag *ir.DAG, step ir.Step) string {
	dir := knownPath(ctx, step.Dir)
	if dir == "" && step.Dir != "" {
		return ""
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	base := knownPath(ctx, dag.WorkingDir)
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, dir)
}

// knownPath returns path with the variables of the environment and a leading ~
// expanded, or "" when it refers to a value that the load does not have.
func knownPath(ctx buildContext, path string) string {
	path = buildParamEvalScope(ctx).ExpandPath(path)
	if strings.Contains(path, "$") {
		return ""
	}
	if strings.HasPrefix(path, "~") {
		resolved, err := fileutil.ResolvePath(path)
		if err != nil {
			return ""
		}
		return resolved
	}
	return path
}

// broadWorkingDir says what is broad about dir, an absolute and clean path, or
// returns "".
func broadWorkingDir(ctx buildContext, dir string) string {
	if dir == filepath.Dir(dir) {
		return "is the root folder"
	}
	if home, err := os.UserHomeDir(); err == nil && dir == filepath.Clean(home) {
		return "is the home folder"
	}
	data := config.GetConfig(ctx.ctx).Paths.DataDir
	if data == "" {
		return ""
	}
	if rel, err := filepath.Rel(dir, data); err == nil && filepath.IsLocal(rel) {
		return "holds the data directory of Dagu"
	}
	return ""
}
