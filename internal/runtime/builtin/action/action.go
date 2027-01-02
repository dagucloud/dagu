// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package action

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	executorType = ir.ExecutorTypeAction
)

var _ runtimeexec.Executor = (*Executor)(nil)
var _ runtimeexec.DAGExecutor = (*Executor)(nil)
var _ runtimeexec.SubRunProvider = (*Executor)(nil)
var _ runtimeexec.DeclaredOutputsProvider = (*Executor)(nil)

type config struct {
	Ref   string
	Input map[string]any
}

type Executor struct {
	cfg    config
	stdout io.Writer
	stderr io.Writer

	mu      sync.Mutex
	run     runtimeexec.RunParams
	dag     *runtimeexec.SubDAGExecutor
	outputs map[string]any

	subRuns []ir.SubDAGRun
}

func newAction(_ context.Context, step ir.Step) (runtimeexec.Executor, error) {
	cfg, err := parseConfig(step.ExecutorConfig.Config)
	if err != nil {
		return nil, err
	}
	return &Executor{
		cfg:    cfg,
		stdout: os.Stdout,
		stderr: os.Stderr,
	}, nil
}

func parseConfig(raw map[string]any) (config, error) {
	if raw == nil {
		return config{}, fmt.Errorf("action: ref is required")
	}
	for key := range raw {
		if key != "ref" && key != "input" {
			return config{}, fmt.Errorf("action: field %q is not supported", key)
		}
	}
	ref, ok := raw["ref"].(string)
	if !ok || strings.TrimSpace(ref) == "" {
		return config{}, fmt.Errorf("action: ref must be a non-empty string")
	}
	ref = strings.TrimSpace(ref)
	if err := validateConfigRef(ref); err != nil {
		return config{}, err
	}
	input := map[string]any{}
	if rawInput, ok := raw["input"]; ok && rawInput != nil {
		mapped, ok := rawInput.(map[string]any)
		if !ok {
			return config{}, fmt.Errorf("action: input must be an object")
		}
		input = mapped
	}
	return config{Ref: ref, Input: input}, nil
}

func validateConfigRef(ref string) error {
	if after, ok := strings.CutPrefix(ref, actionPrefixSource); ok {
		target, version, err := splitVersionedRef(after)
		if err != nil || target == "" {
			return fmt.Errorf("action: source ref must be source:target@version")
		}
		if strings.HasPrefix(target, "-") {
			return fmt.Errorf(`action: source target %q must be a directory or Git URL that does not start with "-"`, target)
		}
		if err := validateGitRef(version); err != nil {
			return fmt.Errorf("action: %w", err)
		}
		return nil
	}
	if strings.HasPrefix(ref, "pkg:") {
		return fmt.Errorf("action: package references must use GitHub owner/repo@version")
	}
	target, version, err := splitVersionedRef(ref)
	if err != nil {
		return fmt.Errorf("action: %w", err)
	}
	if _, err := githubRepoURL(target); err != nil {
		return fmt.Errorf("action: %w", err)
	}
	if err := validateGitRef(version); err != nil {
		return fmt.Errorf("action: %w", err)
	}
	return nil
}

func (e *Executor) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *Executor) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *Executor) Kill(sig os.Signal) error {
	e.mu.Lock()
	child := e.dag
	e.mu.Unlock()

	if child != nil {
		return child.Kill(sig)
	}
	return nil
}

func (e *Executor) Run(ctx context.Context) error {
	env := runtime.GetEnv(ctx)
	envMap := env.UserEnvsMap()
	bundle, err := resolveBundle(ctx, e.cfg.Ref, resolveOptions{
		ToolsDir: actionToolsDir(ctx, envMap),
		WorkDir:  env.WorkingDir,
	})
	if err != nil {
		return err
	}
	if bundle.Offline && e.stderr != nil {
		_, _ = fmt.Fprintf(e.stderr, "action: cannot read the version from the repository of the action; running commit %s, which it resolved to last time\n", bundle.ResolvedRef)
	}
	m, err := loadManifest(bundle.RootDir)
	if err != nil {
		return err
	}
	if err := m.validateInput(e.cfg.Input); err != nil {
		return err
	}
	return e.runActionDAG(ctx, bundle, m)
}

func (e *Executor) runActionDAG(ctx context.Context, bundle *actionBundle, m *manifest) error {
	dagPath, err := safeRelativePath(bundle.RootDir, m.DAG)
	if err != nil {
		return err
	}
	dag, err := spec.Load(ctx, dagPath)
	if err != nil {
		return fmt.Errorf("load action DAG: %w", err)
	}
	if err := validateActionDAG(dag); err != nil {
		return err
	}
	// An action has the identities of the DAG that runs it.
	dag.IdentityWorkspace = nil
	if caller := runtime.GetDAGContext(ctx).DAG; caller != nil {
		dag.IdentityWorkspace = caller.IdentityWorkspace
	}
	child, err := runtimeexec.NewSubDAGExecutorForDAG(ctx, dag)
	if err != nil {
		return err
	}
	desc, archive, err := workspacebundle.PackDirectory(bundle.RootDir, workspacebundle.PackOptions{
		DAGPath:     m.DAG,
		OriginalRef: e.cfg.Ref,
		ResolvedRef: bundle.ResolvedRef,
	})
	if err != nil {
		return fmt.Errorf("pack action workspace: %w", err)
	}
	child.SetWorkspaceSeed(runtimeexec.WorkspaceSeed{
		Descriptor: *desc,
		Archive:    archive,
	})
	e.setSubDAGExecutor(child)
	defer e.setSubDAGExecutor(nil)
	defer func() {
		if err := child.Cleanup(ctx); err != nil && e.stderr != nil {
			_, _ = fmt.Fprintf(e.stderr, "failed to cleanup action sub DAG: %v\n", err)
		}
	}()

	params, err := actionInputParams(e.cfg.Input)
	if err != nil {
		return err
	}
	run := e.runParams()
	if run.RunID == "" {
		run.RunID = runtime.GenerateSubDAGRunIDForTarget(ctx, dag.Name, params, false)
	}
	run.Params = params
	run.DAGName = dag.Name
	e.setSubRuns([]ir.SubDAGRun{{
		DAGRunID: run.RunID,
		Params:   params,
		DAGName:  dag.Name,
	}})

	result, execErr := child.Execute(ctx, run, "")
	if result == nil {
		return execErr
	}
	outputs := actionOutputsFromRunStatus(result)
	if err := e.writeJSONOutput(outputs, m); err != nil {
		return runtimeexec.UnsettledFailure(err, result)
	}
	e.setOutputs(outputs)
	// A child run that a person rejected reports no error.
	if execErr == nil && result.Status == ir.Rejected {
		execErr = fmt.Errorf("action run %s was rejected", result.DAGRunID)
	}
	return runtimeexec.UnsettledFailure(execErr, result)
}

func actionOutputsFromRunStatus(result *ir.RunStatus) map[string]any {
	if result == nil {
		return nil
	}
	if len(result.OutputValues) > 0 {
		outputs := make(map[string]any, len(result.OutputValues))
		maps.Copy(outputs, result.OutputValues)
		return outputs
	}
	if len(result.Outputs) == 0 {
		return nil
	}
	outputs := make(map[string]any, len(result.Outputs))
	for key, value := range result.Outputs {
		outputs[key] = value
	}
	return outputs
}

func actionInputParams(input map[string]any) (string, error) {
	if len(input) == 0 {
		return "", nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("marshal action input params: %w", err)
	}
	return string(data), nil
}

func validateActionDAG(dag *ir.DAG) error {
	if dag == nil {
		return fmt.Errorf("action DAG is required")
	}
	if dag.WorkingDirExplicit {
		return fmt.Errorf("action DAG %q must not set working_dir; action DAGs run in the sub-DAG attempt work directory", dag.Name)
	}
	for _, localDAG := range dag.LocalDAGs {
		if err := validateActionDAG(localDAG); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) SetParams(params runtimeexec.RunParams) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.run = params
}

func (e *Executor) runParams() runtimeexec.RunParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.run
}

func (e *Executor) setSubDAGExecutor(child *runtimeexec.SubDAGExecutor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dag = child
}

func (e *Executor) GetSubRuns() []ir.SubDAGRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]ir.SubDAGRun(nil), e.subRuns...)
}

func (e *Executor) setSubRuns(subRuns []ir.SubDAGRun) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subRuns = append([]ir.SubDAGRun(nil), subRuns...)
}

func (e *Executor) setOutputs(outputs map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(outputs) == 0 {
		e.outputs = nil
		return
	}
	e.outputs = make(map[string]any, len(outputs))
	maps.Copy(e.outputs, outputs)
}

// PublishesDeclaredOutputs exposes the action's published outputs to strict step
// output references. The names come from the action manifest, which is resolved
// during the run, so they are known only after the run.
func (e *Executor) PublishesDeclaredOutputs() bool {
	return true
}

func (e *Executor) GetOutputs() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.outputs) == 0 {
		return nil
	}
	outputs := make(map[string]any, len(e.outputs))
	maps.Copy(outputs, e.outputs)
	return outputs
}

func (e *Executor) writeJSONOutput(output any, m *manifest) error {
	if output == nil {
		output = map[string]string{}
	}
	if err := m.validateOutput(output); err != nil {
		return err
	}
	data, err := json.Marshal(output)
	if err != nil {
		return fmt.Errorf("marshal action output: %w", err)
	}
	return e.writeJSONData(data)
}

func (e *Executor) writeJSONData(data []byte) error {
	if _, err := e.stdout.Write(data); err != nil {
		return err
	}
	if !strings.HasSuffix(string(data), "\n") {
		_, err := io.WriteString(e.stdout, "\n")
		return err
	}
	return nil
}

var configSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"ref"},
	Properties: map[string]*jsonschema.Schema{
		"ref": {
			Type:        "string",
			Description: "External action reference. Use owner/repo@version for GitHub actions or source:target@version for explicit source actions.",
		},
		"input": {
			Type:        "object",
			Description: "Action input object produced from the step with field.",
		},
	},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
}

func init() {
	registry.RegisterExecutorConfigSchema(executorType, configSchema)
	runtimeexec.RegisterExecutor(executorType, newAction, validateStep, registry.ExecutorCapabilities{
		SubDAG:                 true,
		ActionPublishesOutputs: func(ir.Step) bool { return true },
	})
}

func validateStep(step ir.Step) error {
	_, err := parseConfig(step.ExecutorConfig.Config)
	return err
}
