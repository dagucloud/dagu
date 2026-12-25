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

// minSandboxMemory is the least memory on which a sandbox starts on every
// host. The VM on a Mac needs it for its kernel and init.
const minSandboxMemory int64 = 64 << 20

// sandboxFields are the keys that describe a sandbox.
var sandboxFields = []string{"image", "name", "exclude", "network", "cpus", "memory", "disk"}

// The values that the key sandbox takes on a DAG and on a step.
const (
	dagSandboxForms  = "an object, true, or the name of a sandbox"
	stepSandboxForms = "an object, true, false, or the name of a sandbox"
)

// checkSandboxEnabled returns an error for the key sandbox of the DAG or step
// that location names when the configuration leaves sandboxes off and the load
// does not accept the key. The key then reads as one that does not exist.
func checkSandboxEnabled(ctx buildContext, location string) error {
	if ctx.opts.Has(buildFlagAcceptSandbox) || ctx.ctx != nil && config.GetConfig(ctx.ctx).SandboxEnabled {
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
	return parseSandbox(d.Sandbox, dagSandboxForms)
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
	result := new(ir.DefaultSandbox())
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
	case "exclude":
		result.Exclude, err = sandboxList(value, validateSandboxExclude)
	case "network":
		result.Network, err = sandboxList(value, validateSandboxNetwork)
	case "cpus":
		result.CPUs, err = sandboxCPUs(value)
	case "memory":
		if result.Memory, err = sandboxSize(value); err == nil && result.Memory < minSandboxMemory {
			err = fmt.Errorf("must be at least 64MiB, got %v", value)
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
	switch {
	case cpus < 1:
		return 0, fmt.Errorf("must be at least 1, got %d", cpus)
	case cpus > math.MaxInt32:
		return 0, fmt.Errorf("%v is too large", value)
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
	// inheritConnection reports that a harness.run attempt without a
	// connection takes llm.connection, as under ai.require_connections.
	inheritConnection bool
	errs              ir.ErrorList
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
func baseSandboxErrors(ctx buildContext, d *dag, built *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	refuse := func(path string) {
		errs = append(errs, ir.NewValidationError(path, nil,
			errors.New("a base config cannot have a sandbox; set it in the DAG that needs it")))
	}
	if d.sandboxSet {
		if err := checkSandboxEnabled(ctx, dagLocation("")); err != nil {
			return append(errs, err)
		}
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
// Two descriptions of a name must have the same settings, defaults included,
// with references as written.
func (r *sandboxResolver) describe(path string, s *ir.Sandbox) {
	if s == nil || s.Name == "" {
		return
	}
	known, ok := r.named[s.Name]
	if ok && !reflect.DeepEqual(known, s) {
		r.fail(path, fmt.Errorf("the sandbox %q is described two times with different settings; describe it once and name it elsewhere", s.Name))
		return
	}
	r.named[s.Name] = s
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
	case harnessRunsACPAgent(step.ExecutorConfig.Config, dag.Harnesses):
		return "its provider or a fallback entry is an ACP agent, which does not support it yet"
	case harnessRequiresManagedServer(step.ExecutorConfig.Config, dag.Harnesses):
		return "managed: true runs OpenCode in the managed server of the host"
	case hasHarnessSkills(step):
		return "skills do not support it yet"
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

// hasHarnessSkills reports whether a harness step installs skills in its
// working directory, from GitHub or from the skills directory.
func hasHarnessSkills(step *ir.Step) bool {
	_, fromGitHub := step.ExecutorConfig.Config["skills"]
	return fromGitHub || len(step.HarnessSkills) > 0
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
