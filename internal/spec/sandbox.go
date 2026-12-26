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
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// Spec 117, "The Field sandbox". The parsers read its value; resolveSandboxes
// applies the rules that need the whole DAG.

const sandboxKey = "sandbox"

// sandboxFields are the keys that describe a sandbox.
var sandboxFields = []string{"image", "name", "setup", "exclude", "network", "cpus", "memory", "disk"}

// The values that the key sandbox takes on a DAG and on a step.
const (
	dagSandboxForms  = "an object, true, or the name of a sandbox"
	stepSandboxForms = "an object, true, false, or the name of a sandbox"
)

// buildSandbox reads the key sandbox of the DAG: the description of a sandbox,
// or the name of one that the document describes. Both are empty without the
// key.
func buildSandbox(d *dag) (*ir.Sandbox, string, error) {
	if !d.sandboxSet {
		return nil, "", nil
	}
	if d.Sandbox == false {
		return nil, "", ir.NewValidationError(sandboxKey, nil,
			errors.New("false is valid only on a step, which it runs on the host"))
	}
	return parseSandbox(d.Sandbox, dagSandboxForms)
}

// buildStepSandbox reads the key sandbox of the step.
func buildStepSandbox(_ stepBuildContext, s *step, result *ir.Step) error {
	// A handler under a key in another letter case has no raw map, so only
	// the decoded value tells that it has the key.
	if s.Sandbox == nil && !s.sandboxSet {
		return nil
	}
	if s.Sandbox == false {
		result.SandboxOff = true
		return nil
	}
	described, name, err := parseSandbox(s.Sandbox, stepSandboxForms)
	result.Sandbox, result.SandboxRef = described, name
	return err
}

// parseSandbox reads value, other than false: the description of a sandbox,
// true for one without keys, or the name of one that the document describes,
// which is literal. forms names the values of the key, for an error.
func parseSandbox(value any, forms string) (*ir.Sandbox, string, error) {
	switch v := value.(type) {
	case string:
		if err := sandbox.CheckName(v); err != nil {
			return nil, "", ir.NewValidationError(sandboxKey, nil, err)
		}
		return nil, v, nil
	case map[string]any:
		described, err := parseSandboxObject(v)
		return described, "", err
	case bool:
		if v {
			described, err := parseSandboxObject(nil)
			return described, "", err
		}
	}
	return nil, "", ir.NewValidationError(sandboxKey, nil, fmt.Errorf("must be %s, got %T", forms, value))
}

func parseSandboxObject(raw map[string]any) (*ir.Sandbox, error) {
	result := &ir.Sandbox{}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if err := setSandboxField(result, key, raw[key]); err != nil {
			return nil, ir.NewValidationError(sandboxKey+"."+key, nil, err)
		}
	}
	return result, nil
}

func setSandboxField(result *ir.Sandbox, key string, value any) (err error) {
	switch key {
	case "image":
		result.Image, err = sandboxText(value)
	case "name":
		// A name with a reference is checked once it resolves.
		if result.Name, err = sandboxText(value); err == nil && !cmnvalue.HasAnyReference(result.Name) {
			err = sandbox.CheckName(result.Name)
		}
	case "setup":
		result.Setup, err = sandboxSetup(value)
	case "exclude":
		result.Exclude, err = sandboxList(value, validateSandboxExclude)
	case "network":
		result.Network, err = sandboxList(value, validateSandboxNetwork)
	case "cpus":
		result.CPUs, err = sandboxCPUs(value)
	case "memory":
		if result.Memory, err = sandboxSize(value); err == nil {
			err = sandbox.CheckMemory(result.Memory)
		}
	case "disk":
		result.Disk, err = sandboxSize(value)
	default:
		err = fmt.Errorf("unknown key; the keys are %s", listNames(sandboxFields))
	}
	return err
}

// sandboxText reads image or name, whose references resolve when the step
// starts.
func sandboxText(value any) (string, error) {
	text, ok := value.(string)
	text = strings.TrimSpace(text)
	if !ok || text == "" {
		return "", errors.New("must be a text that is not empty")
	}
	return text, nil
}

// sandboxSetup reads setup, a script that is literal: a $ in it is for the
// shell of the sandbox. An empty one runs nothing, so it is refused.
func sandboxSetup(value any) (string, error) {
	text, ok := value.(string)
	switch {
	case value == nil || ok && strings.TrimSpace(text) == "":
		return "", errors.New("is empty; remove the key if the sandbox needs no setup")
	case !ok:
		return "", fmt.Errorf("must be a script, got %T", value)
	}
	return text, nil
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
// which is a Linux system on every host: the name of folders at any depth,
// or a path with a slash, which has no empty or . part but for a leading ./
// (Spec 117, "Excluded Folders").
func validateSandboxExclude(entry string) error {
	if strings.TrimSpace(entry) == "" || strings.ContainsAny(entry, `$\`) || path.IsAbs(entry) ||
		slices.Contains(strings.Split(entry, "/"), "..") || path.Clean(entry) == "." {
		return errors.New("must be a literal relative path below the working directory, without a .. element")
	}
	if parts := strings.Split(strings.TrimPrefix(entry, "./"), "/"); slices.Contains(parts, "") || slices.Contains(parts, ".") {
		return errors.New("must be a name, such as node_modules, or a path, such as ./build or web/node_modules, with no empty or . part and no slash at the end")
	}
	return nil
}

func validateSandboxNetwork(entry string) error {
	if strings.Contains(entry, "$") {
		return errors.New("must be literal; network takes no reference")
	}
	_, err := sandbox.ParseDestination(entry, sandbox.DefaultPort)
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
	if err := sandbox.CheckCPUs(cpus); err != nil {
		return 0, err
	}
	return int(cpus), nil
}

func sandboxSize(value any) (int64, error) {
	text, ok := value.(string)
	if !ok {
		return 0, fmt.Errorf("must be a whole number with MiB or GiB, such as 4GiB, got %v", value)
	}
	return sandbox.ParseSize(text)
}

// sandboxResolver settles the sandbox of each step of a DAG.
type sandboxResolver struct {
	dag   *ir.DAG
	named map[string]*ir.Sandbox
	errs  ir.ErrorList
}

// resolveSandboxes gives the DAG its sandbox and each step the sandbox that it
// names, and marks the steps that run in the sandbox of the DAG.
func (s *dagBuildState) resolveSandboxes() {
	if s.ctx.opts.Has(buildFlagOnlyMetadata) {
		return
	}
	if s.ctx.opts.Has(buildFlagBaseDefinition) {
		s.errs = append(s.errs, baseSandboxErrors(s.spec, s.result)...)
		return
	}
	described, name, err := buildSandbox(s.spec)
	if err != nil {
		s.errs = append(s.errs, err)
		return
	}
	hasDAGSandbox := described != nil || name != ""
	if !hasDAGSandbox && !anyStepHasSandboxKey(s.result) {
		return
	}
	steps := sandboxSteps(s.result)
	r := &sandboxResolver{dag: s.result, named: map[string]*ir.Sandbox{}}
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
		} else {
			described = r.joined(described)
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
func baseSandboxErrors(d *dag, built *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	refuse := func(path string) {
		errs = append(errs, ir.NewValidationError(path, nil,
			errors.New("a base config cannot have a sandbox; set it in the DAG that needs it")))
	}
	if d.sandboxSet {
		refuse(sandboxKey)
	}
	for _, ts := range sandboxSteps(built) {
		if hasSandboxKey(ts.step) {
			refuse(ts.path + "." + sandboxKey)
		}
	}
	return errs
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

// describe records s, the value at path, when it describes a named sandbox.
// The descriptions of a name must agree, as joinSandboxes says, and the name
// has the sizes that any of them writes.
func (r *sandboxResolver) describe(path string, s *ir.Sandbox) {
	if s == nil || s.Name == "" {
		return
	}
	known, ok := r.named[s.Name]
	if !ok {
		r.named[s.Name] = new(*s)
		return
	}
	joined, agree := joinSandboxes(*known, *s)
	if !agree {
		r.fail(path, fmt.Errorf("the sandbox %q is described two times with different settings; describe it once and name it elsewhere", s.Name))
		return
	}
	*known = joined
}

// joinSandboxes returns what a and b, two descriptions of one name, describe
// together, and whether they agree: their keys are equal as written, but a
// size that one leaves out agrees with any, and takes the size of the other.
func joinSandboxes(a, b ir.Sandbox) (ir.Sandbox, bool) {
	cpus, cpusAgree := joinSize(a.CPUs, b.CPUs)
	memory, memoryAgree := joinSize(a.Memory, b.Memory)
	disk, diskAgree := joinSize(a.Disk, b.Disk)
	a.CPUs, a.Memory, a.Disk = cpus, memory, disk
	b.CPUs, b.Memory, b.Disk = cpus, memory, disk
	return a, cpusAgree && memoryAgree && diskAgree && reflect.DeepEqual(a, b)
}

// joinSize returns the size that a and b give together, and whether they
// agree: 0 leaves a size out.
func joinSize[T int | int64](a, b T) (T, bool) {
	switch {
	case a == 0:
		return b, true
	case b == 0, a == b:
		return a, true
	}
	return 0, false
}

// joined returns what the document describes of the sandbox that s
// describes: for a named one, all its descriptions together.
func (r *sandboxResolver) joined(s *ir.Sandbox) *ir.Sandbox {
	if s.Name == "" {
		return s
	}
	return r.named[s.Name]
}

func (r *sandboxResolver) lookUp(path, name string) *ir.Sandbox {
	described, ok := r.named[name]
	if !ok {
		r.fail(path, fmt.Errorf("no sandbox %q is described in this DAG; give one step or the DAG an object with this name", name))
	}
	return described
}

// resolve settles the sandbox of the step at path. A step that would run in
// the sandbox of the DAG but cannot is an error, so that it does not run on
// the host unnoticed.
func (r *sandboxResolver) resolve(path string, step *ir.Step) {
	own := step.Sandbox != nil || step.SandboxRef != ""
	if step.SandboxOff || !own && (r.dag.Sandbox == nil || !DefaultSandboxApplies(r.dag, step)) {
		return
	}
	if refusal := sandboxRefusal(r.dag, step); refusal != "" {
		if !own {
			refusal += "; set sandbox: false on the step to run it without the sandbox of the DAG"
		}
		r.fail(path, fmt.Errorf("step %q cannot run in a sandbox: %s", step.Name, refusal))
		return
	}
	switch {
	case step.SandboxRef != "":
		step.Sandbox = r.lookUp(path, step.SandboxRef)
	case step.Sandbox != nil:
		step.Sandbox = r.joined(step.Sandbox)
	default:
		step.InheritsSandbox = true
	}
}

// DefaultSandboxApplies reports whether a sandbox of the DAG is the default of
// the step, whether the DAG has one or not: one that runs a command or an agent
// on the host that runs the DAG. A step with a container counts as such, so
// that it is an error unless it sets sandbox: false.
func DefaultSandboxApplies(dag *ir.DAG, step *ir.Step) bool {
	switch {
	case step.Nodes != nil, step.HumanTask != nil:
		return false
	case step.Container != nil:
		return true
	case step.ExecutorConfig.Type == "harness":
		return !harnessRunsRemotely(step.ExecutorConfig.Config, dag.Harnesses)
	default:
		return isShellStep(step) && !dag.NodeRequired
	}
}

// sandboxRefusal returns why step of dag cannot run in a sandbox, or "" when
// it can.
func sandboxRefusal(dag *ir.DAG, step *ir.Step) string {
	// A human.task step has the executor type of a run step.
	harness, command := step.ExecutorConfig.Type == "harness", isShellStep(step) && step.HumanTask == nil
	switch {
	case step.Container != nil:
		return "it has a container"
	case dag.Container != nil:
		return "it runs in the container of the DAG"
	case step.Nodes != nil:
		return "a step with nodes runs on other hosts"
	case step.ExecutorConfig.Type == "ssh":
		return "it runs its command over SSH on another host"
	case !harness && !command:
		return fmt.Sprintf("only run, harness.run, and agent.run steps can, not action %q", ActionName(step))
	case command && dag.NodeRequired:
		return "it runs on the node that the run is bound to"
	case command:
		return ""
	case harnessReachesRemoteAgent(step.ExecutorConfig.Config, dag.Harnesses):
		return "its provider or a fallback entry is a remote agent, which runs on another host"
	case harnessRunsACPAgent(step.ExecutorConfig.Config, dag.Harnesses):
		return "its provider or a fallback entry is an ACP agent, which does not support it yet"
	case harnessRequiresManagedServer(step.ExecutorConfig.Config, dag.Harnesses):
		return "managed: true runs OpenCode in the managed server of the host"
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

// harnessRunsACPAgent reports whether a provider attempt of a harness step
// runs a local ACP agent.
func harnessRunsACPAgent(config map[string]any, defs ir.HarnessDefinitions) bool {
	return slices.ContainsFunc(ir.HarnessAttempts(config), func(attempt map[string]any) bool {
		def := defs[harnessProviderName(attempt)]
		return def != nil && def.Protocol == ir.HarnessProtocolACP
	})
}

// harnessRequiresManagedServer reports whether a provider attempt of a
// harness step requires the managed server of its built-in CLI, which a
// definition of the same name in defs replaces.
func harnessRequiresManagedServer(config map[string]any, defs ir.HarnessDefinitions) bool {
	return slices.ContainsFunc(ir.HarnessAttempts(config), func(attempt map[string]any) bool {
		cli := agentcli.Resolve(harnessProviderName(attempt), defs).CLI
		if cli == nil || cli.Harness.Managed == nil {
			return false
		}
		mode, _ := cli.Harness.Managed(attempt)
		return mode.Required
	})
}

// newAgentStepProvider is the provider of the harness.run step that the
// list of steps of the editor adds (Spec 117, "Examples").
const newAgentStepProvider = "claude"

// notSandboxNameChars are the runs of characters that a name of a sandbox
// does not have.
var notSandboxNameChars = regexp.MustCompile(`[^a-z0-9]+`)

// NewStepSandbox is the sandbox of a step that the list of steps of the
// editor adds.
type NewStepSandbox struct {
	// Value is the value of the key sandbox of the step.
	Value any
	// Sandbox is the sandbox that the step takes by Value.
	Sandbox ir.Sandbox
}

// NewStepSandboxes returns, by action, the sandbox of a step that the list
// of steps of the editor adds to dag, for when a host of the runs of dag can
// run it (Spec 117, "UI and REST API"). An action whose new step gets none
// is not in it. Only a harness.run step gets one, and only in a DAG without
// a sandbox whose defaults let the step run in one, where Dagu knows a build
// of the CLI of each attempt of the step. The value names the sandbox after
// dag: an object that describes it, its name where another part of dag
// describes it with other settings, or true, a sandbox of the run, where the
// name of dag gives no name of a sandbox.
func NewStepSandboxes(dag *ir.DAG) map[string]NewStepSandbox {
	if dag.Sandbox != nil {
		return nil
	}
	// The build gives a harness.run step the harness defaults of dag.
	config, _ := mergeHarnessConfig(dag.Harness, dag.Harnesses, map[string]any{"provider": newAgentStepProvider})
	step := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: config}}
	if sandboxRefusal(dag, step) != "" || !harnessCLIsHaveBuilds(config, dag.Harnesses) {
		return nil
	}
	return map[string]NewStepSandbox{ActionName(step): sandboxNamedAfter(dag)}
}

// harnessCLIsHaveBuilds reports whether Dagu knows a build of the CLI of
// each provider attempt of a harness step, which it adds to a sandbox that
// lacks the CLI. A sandbox that a person did not prepare for the step, as
// one of the default image, lacks every CLI.
func harnessCLIsHaveBuilds(config map[string]any, defs ir.HarnessDefinitions) bool {
	return !slices.ContainsFunc(ir.HarnessAttempts(config), func(attempt map[string]any) bool {
		binary := agentcli.Resolve(harnessProviderName(attempt), defs).Invocation().Binary
		return agentcli.ReleaseOf(binary) == nil
	})
}

// sandboxNamedAfter returns the sandbox of a new step named after dag: the
// name of dag in lowercase, with each run of characters other than letters
// and digits as one -, and without - at either end.
func sandboxNamedAfter(dag *ir.DAG) NewStepSandbox {
	name := strings.Trim(notSandboxNameChars.ReplaceAllString(strings.ToLower(dag.Name), "-"), "-")
	if sandbox.CheckName(name) != nil {
		return NewStepSandbox{Value: true}
	}
	described := ir.Sandbox{Name: name}
	if other := describedSandbox(dag, name); other != nil {
		joined, agree := joinSandboxes(*other, described)
		if !agree {
			return NewStepSandbox{Value: name, Sandbox: *other}
		}
		described = joined
	}
	return NewStepSandbox{Value: map[string]any{"name": name}, Sandbox: described}
}

// describedSandbox returns the sandbox called name that a step of dag
// describes or names, or nil.
func describedSandbox(dag *ir.DAG, name string) *ir.Sandbox {
	var found *ir.Sandbox
	walkSteps(dag, func(step ir.Step, _ string) {
		if found == nil && step.Sandbox != nil && step.Sandbox.Name == name {
			found = step.Sandbox
		}
	})
	return found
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

// loadEnvScope returns the environment that the load has: the one of the
// process, and the env a process before it resolved for the run.
func loadEnvScope(ctx buildContext) *cmnvalue.EnvScope {
	if ctx.envScope != nil && ctx.envScope.scope != nil {
		return ctx.envScope.scope
	}

	scope := cmnvalue.NewEnvScope(nil, true)
	if len(ctx.opts.BuildEnv) > 0 {
		scope = scope.WithEntries(ctx.opts.BuildEnv, cmnvalue.EnvSourceDotEnv)
	}
	return scope
}

// knownPath returns path with the variables of the environment and a leading ~
// expanded, or "" when it refers to a value that the load does not have.
func knownPath(ctx buildContext, path string) string {
	path = loadEnvScope(ctx).ExpandPath(path)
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
// returns "". The sandbox gets the folder that dir leads to through symbolic
// links, so the folders compare as their links lead.
func broadWorkingDir(ctx buildContext, dir string) string {
	dir = realPath(dir)
	if dir == filepath.Dir(dir) {
		return "is the root folder"
	}
	if home, err := os.UserHomeDir(); err == nil && dir == realPath(filepath.Clean(home)) {
		return "is the home folder"
	}
	data := config.GetConfig(ctx.ctx).Paths.DataDir
	if data == "" {
		return ""
	}
	if rel, err := filepath.Rel(dir, realPath(data)); err == nil && filepath.IsLocal(rel) {
		return "holds the data directory of Dagu"
	}
	return ""
}

// realPath returns path with the symbolic links of its existing part
// resolved, or path when they cannot be.
func realPath(path string) string {
	if real, err := fileutil.ResolveExistingAncestor(path); err == nil {
		return real
	}
	return path
}
