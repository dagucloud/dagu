// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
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
	sandboxSizePattern = regexp.MustCompile(`^([1-9][0-9]*)(MiB|GiB)$`)
)

// sandboxFields are the keys that describe a sandbox.
var sandboxFields = []string{"image", "name", "exclude", "network", "cpus", "memory", "disk"}

// A step holds the value of its key in Step.Sandbox until resolveSandboxes
// runs: a sandbox without an image names one that the DAG describes, and the
// empty sandbox stands for false.

func refersToSandbox(s *ir.Sandbox) bool { return s.Image == "" && s.Name != "" }

func optsOutOfSandbox(s *ir.Sandbox) bool { return s.Image == "" && s.Name == "" }

// checkSandboxEnabled returns an error for the key sandbox of the DAG or step
// that location names when the configuration leaves sandboxes off. The key then
// reads as one that does not exist.
func checkSandboxEnabled(ctx buildContext, location string) error {
	if ctx.ctx != nil && config.GetConfig(ctx.ctx).SandboxEnabled {
		return nil
	}
	return &ir.ValidationError{Field: sandboxKey, Err: fmt.Errorf("%s: unknown field %q", location, sandboxKey), Located: true}
}

// buildSandbox reads the key sandbox of the DAG, or returns nil without it.
func buildSandbox(ctx buildContext, d *dag) (*ir.Sandbox, error) {
	if !d.sandboxSet {
		return nil, nil
	}
	if err := checkSandboxEnabled(ctx, dagLocation("")); err != nil {
		return nil, err
	}
	if ctx.opts.Has(buildFlagBaseDefinition) {
		return nil, baseSandboxError(sandboxKey)
	}
	if d.Sandbox == false {
		return nil, ir.NewValidationError(sandboxKey, nil,
			errors.New("false is valid only on a step, which it runs on the host"))
	}
	return parseSandbox(d.Sandbox)
}

// buildStepSandbox reads the key sandbox of the step.
func buildStepSandbox(ctx stepBuildContext, s *step, result *ir.Step) error {
	if !s.sandboxSet {
		return nil
	}
	location := "Step"
	if name := cmp.Or(s.ID, s.Name); name != "" {
		location = fmt.Sprintf("Step %q", name)
	}
	if err := checkSandboxEnabled(ctx.buildContext, location); err != nil {
		return err
	}
	if s.Sandbox == false {
		result.Sandbox = &ir.Sandbox{}
		return nil
	}
	parsed, err := parseSandbox(s.Sandbox)
	result.Sandbox = parsed
	return err
}

func baseSandboxError(path string) error {
	return ir.NewValidationError(path, nil,
		errors.New("a base config cannot have a sandbox; set it in the DAG that needs it"))
}

// parseSandbox reads value: the description of a sandbox, or the name of one.
func parseSandbox(value any) (*ir.Sandbox, error) {
	switch v := value.(type) {
	case string:
		if err := validateSandboxName(v); err != nil {
			return nil, ir.NewValidationError(sandboxKey, nil, err)
		}
		return &ir.Sandbox{Name: v}, nil
	case map[string]any:
		return parseSandboxObject(v)
	default:
		return nil, ir.NewValidationError(sandboxKey, nil,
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
		result.Network, err = sandboxList(value, func(entry string) error {
			_, err := sandbox.ParseDestination(entry, sandbox.DefaultPort)
			return err
		})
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

func sandboxText(value any) (string, error) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", errors.New("must be a text that is not empty")
	}
	return strings.TrimSpace(text), nil
}

// validateSandboxName checks a name. One with a reference is checked when the
// run has its value.
func validateSandboxName(name string) error {
	if strings.Contains(name, "$") || sandboxNamePattern.MatchString(name) {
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

func validateSandboxExclude(entry string) error {
	if strings.TrimSpace(entry) == "" || strings.Contains(entry, "$") || strings.Contains(entry, "\\") ||
		strings.HasPrefix(entry, "/") || slices.Contains(strings.Split(entry, "/"), "..") || filepath.ToSlash(filepath.Clean(entry)) == "." {
		return errors.New("must be a literal path below the working directory, without ..")
	}
	return nil
}

func sandboxCPUs(value any) (int, error) {
	number := reflect.ValueOf(value)
	switch {
	case number.CanInt() && number.Int() >= 1 && number.Int() <= 1<<16:
		return int(number.Int()), nil
	case number.CanUint() && number.Uint() >= 1 && number.Uint() <= 1<<16:
		return int(number.Uint()), nil //nolint:gosec // The range is checked.
	default:
		return 0, fmt.Errorf("must be a whole number of at least 1, got %v", value)
	}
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
	dag      *ir.DAG
	fallback *ir.Sandbox
	named    map[string]*ir.Sandbox
	errs     ir.ErrorList
}

// resolveSandboxes gives each step the whole description of the sandbox that it
// runs in, and leaves none on a step that runs on the host.
func (s *dagBuildState) resolveSandboxes() {
	fallback, err := buildSandbox(s.ctx, s.spec)
	if err != nil {
		s.errs = append(s.errs, err)
		return
	}
	r := &sandboxResolver{dag: s.result, fallback: fallback, named: map[string]*ir.Sandbox{}}
	if s.ctx.opts.Has(buildFlagBaseDefinition) {
		walkSteps(s.result, func(step ir.Step, path string) {
			if step.Sandbox != nil {
				r.errs = append(r.errs, baseSandboxError(path+"."+sandboxKey))
			}
		})
		s.errs = append(s.errs, r.errs...)
		return
	}
	used := fallback != nil
	r.describe(sandboxKey, fallback)
	walkSteps(s.result, func(step ir.Step, path string) {
		used = used || step.Sandbox != nil
		r.describe(path+"."+sandboxKey, step.Sandbox)
	})
	if !used {
		return
	}
	if fallback != nil {
		if s.result.Container != nil {
			r.fail(sandboxKey, errors.New("a DAG cannot have both sandbox and container"))
		}
		if refersToSandbox(fallback) {
			r.fallback = r.lookUp(sandboxKey, fallback.Name)
		}
	}
	// The steps of a DAG that writes none are those of its base config, which
	// other DAGs share.
	s.result.Steps = slices.Clone(s.result.Steps)
	for _, ts := range trustSteps(s.result) {
		r.resolve(ts.path, ts.step)
	}
	s.errs = append(s.errs, r.errs...)
}

func (r *sandboxResolver) fail(path string, err error) {
	r.errs = append(r.errs, ir.NewValidationError(path, nil, err))
}

// describe records s, the value at path, when it describes a named sandbox.
func (r *sandboxResolver) describe(path string, s *ir.Sandbox) {
	if s == nil || s.Image == "" || s.Name == "" {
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
		r.fail(path, fmt.Errorf("no sandbox %q is described in this DAG; give one step or the DAG an object with this name and an image", name))
	}
	return described
}

func (r *sandboxResolver) resolve(path string, step *ir.Step) {
	if step.Foreach != nil {
		// The body can be shared with the base config too.
		foreach := *step.Foreach
		foreach.Steps = slices.Clone(foreach.Steps)
		for i := range foreach.Steps {
			r.resolve(fmt.Sprintf("%s.foreach.steps[%d]", path, i), &foreach.Steps[i])
		}
		step.Foreach = &foreach
	}

	own := step.Sandbox
	step.Sandbox = nil
	path += "." + sandboxKey
	if own != nil && optsOutOfSandbox(own) {
		return
	}
	if own == nil && (r.fallback == nil || !defaultSandboxApplies(r.dag, step)) {
		return
	}
	if refusal := sandboxRefusal(r.dag, step); refusal != "" {
		if own == nil {
			refusal += "; set sandbox: false on the step to run it on the host"
		}
		r.fail(path, fmt.Errorf("step %q cannot run in a sandbox: %s", step.Name, refusal))
		return
	}
	switch {
	case own == nil:
		step.Sandbox = r.fallback
	case refersToSandbox(own):
		step.Sandbox = r.lookUp(path, own.Name)
	default:
		step.Sandbox = own
	}
}

// defaultSandboxApplies reports whether the sandbox of the DAG is meant for the
// step. It is for commands and agents that would run on this host. A step that
// it is meant for but that cannot run in one is an error, so that it does not
// run on the host unnoticed.
func defaultSandboxApplies(dag *ir.DAG, step *ir.Step) bool {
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

// sandboxRefusal returns why the step cannot run in a sandbox, or "" when it
// can.
func sandboxRefusal(dag *ir.DAG, step *ir.Step) string {
	harness := step.ExecutorConfig.Type == "harness"
	switch {
	case step.Container != nil || dag.Container != nil:
		return "it has a container"
	case step.Nodes != nil:
		return "a step with nodes runs on other hosts"
	case step.AgentRun != nil:
		return "agent.run does not support it yet"
	case step.HumanTask != nil || !harness && !isShellStep(step):
		return "only run and harness.run steps can"
	case dag.NodeRequired && !harness:
		return "it runs on the node that the run is bound to"
	case !harness:
		return ""
	case harnessRunsRemotely(step.ExecutorConfig.Config, dag.Harnesses):
		return "its agent runs on another host"
	case step.Chat || step.AskUser || step.Conversation != "":
		return "chat, ask_user, and conversation do not support it yet"
	case len(step.HarnessMCPServers) > 0:
		return "mcp_servers does not support it yet"
	case len(agentcli.ModelConnections(*step, dag.Harnesses, dag.LLM, false)) > 0:
		return "a model connection does not support it yet"
	default:
		return ""
	}
}

// sandboxWarnings reports the sandboxed steps whose working directory would
// share more of the host than authors expect.
func sandboxWarnings(ctx buildContext, dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		if step.Sandbox == nil {
			return
		}
		dir := cmp.Or(step.Dir, dag.WorkingDir)
		if what := broadWorkingDir(ctx, dir); what != "" {
			warnings = append(warnings, fmt.Sprintf(
				"DAG %q: the sandboxed step %q shares its working directory, which %s; set working_dir to the folder of the project",
				dag.Name, path, what))
		}
	})
	return warnings
}

// broadWorkingDir says what is broad about dir, or returns "". A path with a
// reference is not known yet.
func broadWorkingDir(ctx buildContext, dir string) string {
	if dir == "" || strings.Contains(dir, "$") {
		return ""
	}
	resolved, err := fileutil.ResolvePath(dir)
	if err != nil || !filepath.IsAbs(resolved) {
		return ""
	}
	if resolved == filepath.Dir(resolved) {
		return "is the root folder"
	}
	if home, err := os.UserHomeDir(); err == nil && resolved == filepath.Clean(home) {
		return "is the home folder"
	}
	if ctx.ctx == nil {
		return ""
	}
	data := config.GetConfig(ctx.ctx).Paths.DataDir
	if data == "" {
		return ""
	}
	if rel, err := filepath.Rel(resolved, data); err == nil && filepath.IsLocal(rel) {
		return "holds the data directory of Dagu"
	}
	return ""
}
