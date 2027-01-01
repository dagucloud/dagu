// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/output"
)

func toCoreDAG(name string) *ir.DAG {
	return &ir.DAG{Name: name}
}

func toExecStatus(detail *api.DAGRunDetails) (*ir.DAGRunStatus, error) {
	if detail == nil {
		return nil, fmt.Errorf("remote DAG run details are empty")
	}
	status := &ir.DAGRunStatus{
		Name:         detail.Name,
		DAGRunID:     detail.DagRunId,
		Status:       ir.Status(detail.Status),
		QueuedAt:     derefString(detail.QueuedAt),
		ScheduleTime: derefString(detail.ScheduleTime),
		StartedAt:    detail.StartedAt,
		FinishedAt:   detail.FinishedAt,
		Log:          detail.Log,
		Params:       derefString(detail.Params),
		WorkerID:     derefString(detail.WorkerId),
		NoReuse:      derefBool(detail.NoReuse),
		Labels:       labelsFromAPI(detail.Labels, detail.Tags),
		Nodes:        make([]*ir.Node, 0, len(detail.Nodes)),
	}
	status.Root = ir.NewDAGRunRef(detail.RootDAGRunName, detail.RootDAGRunId)
	if detail.ParentDAGRunName != nil && detail.ParentDAGRunId != nil {
		status.Parent = ir.NewDAGRunRef(*detail.ParentDAGRunName, *detail.ParentDAGRunId)
	}
	for _, node := range detail.Nodes {
		status.Nodes = append(status.Nodes, mapAPINode(node))
	}
	status.OnInit = mapAPINodePtr(detail.OnInit)
	status.OnExit = mapAPINodePtr(detail.OnExit)
	status.OnSuccess = mapAPINodePtr(detail.OnSuccess)
	status.OnFailure = mapAPINodePtr(detail.OnFailure)
	status.OnAbort = mapAPINodePtr(detail.OnAbort)
	status.OnWait = mapAPINodePtr(detail.OnWait)
	return status, nil
}

func mapAPINodePtr(node *api.Node) *ir.Node {
	if node == nil {
		return nil
	}
	return mapAPINode(*node)
}

func mapAPINode(node api.Node) *ir.Node {
	mapped := &ir.Node{
		Step:       mapAPIStep(node.Step),
		Stdout:     node.Stdout,
		Stderr:     node.Stderr,
		StartedAt:  node.StartedAt,
		FinishedAt: node.FinishedAt,
		Status:     ir.NodeStatus(node.Status),
		RetryCount: node.RetryCount,
		DoneCount:  node.DoneCount,
		Error:      derefString(node.Error),
		SubRuns:    mapAPISubRuns(node.SubRuns),
	}
	if wait := node.WaitingFor; wait != nil {
		mapped.WaitingFor = &ir.StepWait{
			Kind:   ir.WaitKind(wait.Kind),
			Target: derefString(wait.Target),
			Reason: wait.Reason,
			Since:  wait.Since,
		}
	}
	if hold := node.Hold; hold != nil {
		mapped.Hold = &ir.StepHold{
			By: derefString(hold.By),
			At: hold.At,
		}
	}
	if node.Build != nil {
		mapped.Build = &ir.BuildExecution{
			Decision:           ir.BuildDecision(node.Build.Decision),
			Phase:              ir.BuildPhase(node.Build.Phase),
			Reason:             ir.BuildReason(node.Build.Reason),
			Detail:             derefString(node.Build.Detail),
			Fingerprint:        derefString(node.Build.Fingerprint),
			MaterializationKey: derefString(node.Build.MaterializationKey),
			ProducerAttemptID:  derefString(node.Build.ProducerAttemptId),
		}
		if node.Build.ProducerRun != nil {
			mapped.Build.ProducerRun = ir.NewDAGRunRef(
				derefString(node.Build.ProducerRun.Name),
				derefString(node.Build.ProducerRun.Id),
			)
		}
	}
	return mapped
}

func mapAPISubRuns(subRuns *[]api.SubDAGRun) []ir.SubDAGRun {
	if subRuns == nil {
		return nil
	}
	out := make([]ir.SubDAGRun, 0, len(*subRuns))
	for _, sub := range *subRuns {
		out = append(out, ir.SubDAGRun{
			DAGRunID: sub.DagRunId,
			Params:   derefString(sub.Params),
			DAGName:  derefString(sub.DagName),
		})
	}
	return out
}

func mapAPIStep(step api.Step) ir.Step {
	mapped := ir.Step{
		Name:        step.Name,
		Description: derefString(step.Description),
		Dir:         derefString(step.Dir),
		Script:      derefString(step.Script),
		Stdout:      derefString(step.Stdout),
		Stderr:      derefString(step.Stderr),
		Output:      derefString(step.Output),
		Depends:     derefStringSlice(step.Depends),
		MailOnError: derefBool(step.MailOnError),
		Inputs:      mapAPIStepInputs(step.Inputs),
		Outputs:     mapAPIStepOutputs(step.Outputs),
	}
	for _, dep := range derefStringSlice(step.InferredDepends) {
		mapped.InferredDepends = append(mapped.InferredDepends, ir.InferredDependency{Step: dep})
	}
	if step.Id != nil {
		mapped.ID = *step.Id
	}
	if step.ExecutorConfig != nil {
		mapped.ExecutorConfig = ir.ExecutorConfig{
			Type:   derefString(step.ExecutorConfig.Type),
			Config: derefMap(step.ExecutorConfig.Config),
		}
	}
	if step.Call != nil {
		mapped.SubDAG = &ir.SubDAG{
			Name: *step.Call,
		}
	}
	if step.Params != nil {
		mapped.Params = ir.NewRawParams([]byte(*step.Params))
	}
	if step.Commands != nil {
		mapped.Commands = make([]ir.CommandEntry, 0, len(*step.Commands))
		for _, cmd := range *step.Commands {
			entry := ir.CommandEntry{Command: cmd.Command}
			if cmd.Args != nil {
				entry.Args = append([]string{}, (*cmd.Args)...)
			}
			mapped.Commands = append(mapped.Commands, entry)
		}
	}
	return mapped
}

func mapAPIStepOutputs(outputs *[]api.StepOutputDeclaration) []ir.StepOutputDeclaration {
	if outputs == nil || len(*outputs) == 0 {
		return nil
	}
	mapped := make([]ir.StepOutputDeclaration, 0, len(*outputs))
	for _, output := range *outputs {
		outputType := ""
		if output.Type != nil {
			outputType = string(*output.Type)
		} else if output.Path == nil {
			outputType = ir.StepDeclaredOutputTypeString
		}
		mapped = append(mapped, ir.StepOutputDeclaration{
			Name: output.Name,
			Type: outputType,
			Path: derefString(output.Path),
		})
	}
	return mapped
}

func mapAPIStepInputs(inputs *[]api.StepInputDeclaration) []ir.StepInputDeclaration {
	if inputs == nil || len(*inputs) == 0 {
		return nil
	}
	mapped := make([]ir.StepInputDeclaration, 0, len(*inputs))
	for _, input := range *inputs {
		mapped = append(mapped, ir.StepInputDeclaration{Name: input.Name, Path: input.Path})
	}
	return mapped
}

func validateRemoteStartLikeFlags(ctx *Context) error {
	disallowed := []string{"parent", "root", "worker-id", "attempt-id", "schedule-time", "profile", "trigger-actor", recursiveOutputFlag.name}
	for _, flag := range disallowed {
		if ctx.Command.Flags().Changed(flag) {
			return fmt.Errorf("--%s is only supported in the local context", flag)
		}
	}
	if ctx.Command.Flags().Changed("trigger-type") {
		triggerType, err := ctx.StringParam("trigger-type")
		if err != nil {
			return err
		}
		if triggerType != "" && triggerType != "manual" {
			return fmt.Errorf("--trigger-type=%s is only supported in the local context", triggerType)
		}
	}
	return nil
}

func remoteResolveDAG(ctx *Context, arg string) (*api.DAGFile, error) {
	return ctx.Remote.resolveDAG(ctx, arg)
}

// remoteRunParams resolves run parameters for remote commands: "--" arguments
// first, then --params, then stdin when --params-stdin is enabled.
func remoteRunParams(ctx *Context, args []string) (string, error) {
	if argsLenAtDash := ctx.Command.ArgsLenAtDash(); argsLenAtDash >= 0 {
		return strings.Join(quoteStartDashArgs(args[argsLenAtDash:]), " "), nil
	}
	if ctx.Command.Flags().Changed("params") {
		return ctx.StringParam("params")
	}
	hasInput, err := stdinHasParamsInput(ctx)
	if err != nil || !hasInput {
		return "", err
	}
	return readStdinParams()
}

func remoteRunStart(ctx *Context, args []string) error {
	if err := validateRemoteStartLikeFlags(ctx); err != nil {
		return err
	}
	selection, err := selectedStepsParams(ctx)
	if err != nil {
		return err
	}
	fromRunID, err := ctx.StringParam("from-run-id")
	if err != nil {
		return err
	}
	if fromRunID != "" {
		if err := validateRunID(fromRunID); err != nil {
			return fmt.Errorf("invalid from-run-id: %w", err)
		}
		if len(args) != 1 || ctx.Command.Flags().Changed("params") || ctx.Command.ArgsLenAtDash() != -1 || stdinParamsRequested(ctx) {
			return fmt.Errorf("parameters cannot be provided when using --from-run-id")
		}
		if ctx.Command.Flags().Changed(flagNode) {
			return errNodeWithFromRunID
		}
		scheduledAt, err := ctx.StringParam(scheduledAtFlag.name)
		if err != nil {
			return err
		}
		dag, err := remoteResolveDAG(ctx, args[0])
		if err != nil {
			return err
		}
		nameOverride, _ := ctx.StringParam("name")
		resp, err := ctx.Remote.rescheduleDAGRun(ctx, dag.Dag.Name, fromRunID, api.RescheduleDAGRunJSONBody{
			DagName:      stringPtrOrNil(nameOverride),
			DagRunId:     nil,
			ScheduleTime: stringPtrOrNil(scheduledAt),
		})
		if err != nil {
			return err
		}
		fmt.Println(resp.DagRunId)
		return nil
	}

	if err := validateStartArgumentSeparator(ctx, args); err != nil {
		return err
	}
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	params, err := remoteRunParams(ctx, args)
	if err != nil {
		return err
	}
	nameOverride, _ := ctx.StringParam("name")
	runID, _ := ctx.StringParam("run-id")
	if runID != "" {
		if err := validateRunID(runID); err != nil {
			return fmt.Errorf("invalid run-id: %w", err)
		}
	}
	labels, err := remoteLabelsFromFlag(ctx)
	if err != nil {
		return err
	}
	noReuse, err := ctx.Command.Flags().GetBool("no-reuse")
	if err != nil {
		return err
	}
	var steps *[]string
	if len(selection.steps) > 0 {
		steps = &selection.steps
	}
	var outputsFromRuns *map[string]string
	if len(selection.outputFrom) > 0 {
		outputsFromRuns = &selection.outputFrom
	}
	var outputs *map[string]map[string]string
	if len(selection.outputs) > 0 {
		outputs = &selection.outputs
	}
	workerSelector, err := remoteWorkerSelector(ctx)
	if err != nil {
		return err
	}
	targetNodes, err := remoteTargetNodes(ctx)
	if err != nil {
		return err
	}
	scheduledAt, err := ctx.StringParam("scheduled-at")
	if err != nil {
		return err
	}
	body := api.ExecuteDAGJSONBody{
		DagName:          stringPtrOrNil(nameOverride),
		DagRunId:         stringPtrOrNil(runID),
		Params:           stringPtrOrNil(params),
		Labels:           labels,
		NoReuse:          &noReuse,
		Steps:            steps,
		OutputsFromRunId: stringPtrOrNil(selection.outputsFrom),
		OutputsFromRuns:  outputsFromRuns,
		Outputs:          outputs,
		ReuseFrom:        stringPtrOrNil(selection.reuseFrom),
		WorkerSelector:   workerSelector,
		TargetNodes:      targetNodes,
		ScheduleTime:     stringPtrOrNil(scheduledAt),
	}
	resp, err := ctx.Remote.startDAG(ctx, dag.FileName, body)
	if refused, ok := errors.AsType[*remoteError](err); ok && len(refused.Refused) > 0 {
		resp, err = retryRefusedStart(ctx, dag.FileName, body, refused, selection.allowChanged)
	}
	if err != nil {
		return err
	}
	printRemoteWarnings(ctx, resp.Warnings)
	fmt.Println(resp.DagRunId)
	return nil
}

// retryRefusedStart answers a start that the server refused for its carried
// steps. With consent, a refusal of changed steps only is sent again with
// those steps allowed; otherwise a refusal that names a changed step says how
// to reuse it anyway. The refused start created nothing, so sending it again
// is safe.
func retryRefusedStart(ctx *Context, fileName string, body api.ExecuteDAGJSONBody, refused *remoteError, allowChanged bool) (*api.ExecuteDAG200JSONResponse, error) {
	changed := make([]string, 0, len(refused.Refused))
	for _, step := range refused.Refused {
		if step.Status == api.CarriedStepCheckStatusChanged {
			changed = append(changed, step.Step)
		}
	}
	if len(changed) == 0 {
		return nil, refused
	}
	if !allowChanged || len(changed) < len(refused.Refused) {
		return nil, fmt.Errorf("%w; pass --allow-changed to reuse the changed steps anyway", refused)
	}
	body.AllowChangedSteps = &changed
	resp, err := ctx.Remote.startDAG(ctx, fileName, body)
	if err != nil {
		return nil, err
	}
	for _, step := range refused.Refused {
		_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "reusing step %s from run %s although %s\n", step.Step, step.RunId, refusalReason(step))
	}
	return resp, nil
}

// refusalReason is the reason part of the message of a refused step, which
// reads "step X cannot be reused from run Y: <reason>".
func refusalReason(step api.CarriedStepCheck) string {
	message := ""
	if step.Message != nil {
		message = *step.Message
	}
	if _, reason, ok := strings.Cut(message, fmt.Sprintf(" cannot be reused from run %s: ", step.RunId)); ok {
		return reason
	}
	return message
}

func remoteRunEnqueue(ctx *Context, args []string) error {
	if err := validateRemoteStartLikeFlags(ctx); err != nil {
		return err
	}
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	params, err := remoteRunParams(ctx, args)
	if err != nil {
		return err
	}
	nameOverride, _ := ctx.StringParam("name")
	runID, _ := ctx.StringParam("run-id")
	if runID != "" {
		if err := validateRunID(runID); err != nil {
			return fmt.Errorf("invalid run-id: %w", err)
		}
	}
	queueOverride, _ := ctx.StringParam("queue")
	labels, err := remoteLabelsFromFlag(ctx)
	if err != nil {
		return err
	}
	noReuse, err := ctx.Command.Flags().GetBool("no-reuse")
	if err != nil {
		return err
	}
	workerSelector, err := remoteWorkerSelector(ctx)
	if err != nil {
		return err
	}
	targetNodes, err := remoteTargetNodes(ctx)
	if err != nil {
		return err
	}
	scheduledAt, err := ctx.StringParam("scheduled-at")
	if err != nil {
		return err
	}
	resp, err := ctx.Remote.enqueueDAG(ctx, dag.FileName, api.EnqueueDAGDAGRunJSONBody{
		DagName:        stringPtrOrNil(nameOverride),
		DagRunId:       stringPtrOrNil(runID),
		Params:         stringPtrOrNil(params),
		Queue:          stringPtrOrNil(queueOverride),
		Labels:         labels,
		NoReuse:        &noReuse,
		WorkerSelector: workerSelector,
		TargetNodes:    targetNodes,
		ScheduleTime:   stringPtrOrNil(scheduledAt),
	})
	if err != nil {
		return err
	}
	printRemoteWarnings(ctx, resp.Warnings)
	fmt.Println(resp.DagRunId)
	return nil
}

// printRemoteWarnings prints the warnings a server returned to stderr.
func printRemoteWarnings(ctx *Context, warnings *[]string) {
	if warnings == nil {
		return
	}
	for _, warning := range *warnings {
		_, _ = fmt.Fprintf(ctx.Command.ErrOrStderr(), "Warning: %s\n", warning)
	}
}

func remoteRunStatus(ctx *Context, args []string, format string, recursive bool) error {
	subRunID, _ := ctx.StringParam("sub-run-id")
	if subRunID != "" {
		return fmt.Errorf("--sub-run-id is not supported for remote contexts")
	}
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	runID, _ := ctx.StringParam("run-id")
	if runID == "" {
		runID = "latest"
	}
	detail, err := ctx.Remote.getDAGRunDetails(ctx, dag.Dag.Name, runID)
	if err != nil {
		return err
	}
	coreDAG := toCoreDAG(dag.Dag.Name)
	status, err := toExecStatus(detail)
	if err != nil {
		return err
	}
	if format == "json" {
		return renderStatusJSON(ctx.Command.OutOrStdout(), coreDAG, status)
	}
	var subRuns output.SubRunResolver
	if recursive {
		subRuns = subRunStatusResolver(ctx, status, dag.Dag.Name, runID)
	}
	displayTreeStatus(coreDAG, status, subRuns)
	return nil
}

func remoteRunHistory(ctx *Context, args []string) error {
	format, err := ctx.StringParam("format")
	if err != nil {
		return err
	}
	if err := validateFormat(format); err != nil {
		return err
	}
	query, limit, err := buildRemoteHistoryQuery(ctx, args)
	if err != nil {
		return err
	}
	runs, err := ctx.Remote.listDAGRuns(ctx, query)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return renderEmptyHistory(format)
	}
	if len(runs) > limit {
		runs = runs[:limit]
	}
	statuses := make([]*ir.DAGRunStatus, 0, len(runs))
	for _, run := range runs {
		status := &ir.DAGRunStatus{
			Name:         run.Name,
			DAGRunID:     run.DagRunId,
			Status:       ir.Status(run.Status),
			StartedAt:    run.StartedAt,
			FinishedAt:   run.FinishedAt,
			QueuedAt:     derefString(run.QueuedAt),
			ScheduleTime: derefString(run.ScheduleTime),
			Params:       derefString(run.Params),
			Labels:       labelsFromAPI(run.Labels, run.Tags),
			WorkerID:     derefString(run.WorkerId),
		}
		if format == "json" {
			detail, err := ctx.Remote.getDAGRunDetails(ctx, run.Name, run.DagRunId)
			if err != nil {
				return err
			}
			if err := enrichRemoteHistoryStatus(status, detail); err != nil {
				return err
			}
		}
		statuses = append(statuses, status)
	}
	return renderHistory(format, statuses)
}

func remoteRunStop(ctx *Context, args []string) error {
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	runID, _ := ctx.StringParam("run-id")
	if runID != "" {
		if err := validateRunID(runID); err != nil {
			return fmt.Errorf("invalid run-id: %w", err)
		}
		return ctx.Remote.stopDAGRun(ctx, dag.Dag.Name, runID)
	}
	return ctx.Remote.stopAllDAGRuns(ctx, dag.FileName)
}

func remoteRunRetry(ctx *Context, args []string) error {
	runID, _ := ctx.StringParam("run-id")
	if err := validateRunID(runID); err != nil {
		return fmt.Errorf("invalid run-id: %w", err)
	}
	stepName, _ := ctx.StringParam("step")
	includeDownstream, err := ctx.Command.Flags().GetBool("downstream")
	if err != nil {
		return fmt.Errorf("failed to get --downstream: %w", err)
	}
	if includeDownstream && stepName == "" {
		return fmt.Errorf("--downstream requires --step")
	}
	subDAGRunID, _ := ctx.StringParam("sub-run-id")
	if subDAGRunID != "" && stepName == "" {
		return fmt.Errorf("--sub-run-id requires --step")
	}
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	body := api.RetryDAGRunJSONBody{
		DagRunId:    runID,
		StepName:    stringPtrOrNil(stepName),
		SubDAGRunId: stringPtrOrNil(subDAGRunID),
	}
	if includeDownstream {
		body.IncludeDownstream = &includeDownstream
	}
	return ctx.Remote.retryDAGRun(ctx, dag.Dag.Name, runID, body)
}

func remoteRunRestart(ctx *Context, args []string) error {
	if ctx.Command.Flags().Changed(scheduleTimeFlag.name) {
		return fmt.Errorf("--%s is only supported in the local context", scheduleTimeFlag.name)
	}
	scheduledAt, err := ctx.StringParam(scheduledAtFlag.name)
	if err != nil {
		return err
	}
	dag, err := remoteResolveDAG(ctx, args[0])
	if err != nil {
		return err
	}
	if dag.Dag.RestartPolicy != nil {
		return errRestartServiceDAG(dag.Dag.Name, ir.RestartPolicy(*dag.Dag.RestartPolicy))
	}
	runID, _ := ctx.StringParam("run-id")
	if runID == "" {
		runID = "latest"
	} else if err := validateRunID(runID); err != nil {
		return fmt.Errorf("invalid run-id: %w", err)
	}
	detail, err := ctx.Remote.getDAGRunDetails(ctx, dag.Dag.Name, runID)
	if err != nil {
		return err
	}
	if ir.Status(detail.Status) != ir.Running {
		return fmt.Errorf("DAG %s is not running, current status: %s", dag.Dag.Name, ir.Status(detail.Status))
	}
	// Check the replacement before stopping the run, so a slot the server
	// rejects leaves the run going. The replacement then names the resolved
	// instant, so a value such as latest keeps the meaning it was checked
	// with.
	dryRun := true
	plan, err := ctx.Remote.rescheduleDAGRun(ctx, dag.Dag.Name, detail.DagRunId, api.RescheduleDAGRunJSONBody{
		ScheduleTime: stringPtrOrNil(scheduledAt),
		DryRun:       &dryRun,
	})
	if err != nil {
		return err
	}
	body := api.RescheduleDAGRunJSONBody{ScheduleTime: stringPtrOrNil(scheduledAt)}
	if scheduledAt != "" && plan.ScheduleTime != nil {
		resolved := plan.ScheduleTime.UTC().Format(time.RFC3339)
		body.ScheduleTime = &resolved
	}
	if err := ctx.Remote.stopDAGRun(ctx, dag.Dag.Name, detail.DagRunId); err != nil {
		return err
	}
	if err := waitForRemoteStop(ctx, dag.Dag.Name, detail.DagRunId); err != nil {
		return err
	}
	resp, err := ctx.Remote.rescheduleDAGRun(ctx, dag.Dag.Name, detail.DagRunId, body)
	if err != nil {
		return err
	}
	fmt.Println(resp.DagRunId)
	return nil
}

func remoteRunDequeue(ctx *Context, args []string) error {
	queueName := args[0]
	dagRunRef, _ := ctx.StringParam("dag-run")
	if dagRunRef != "" {
		ref, err := ir.ParseDAGRunRef(dagRunRef)
		if err != nil {
			return err
		}
		return ctx.Remote.dequeueDAGRun(ctx, ref.Name, ref.ID)
	}
	// A queue of config.yaml lists the runs of every namespace that the
	// context's API key can see, and each page makes the server read it from
	// its start. Past a head of another namespace, one more page is read.
	owns := func(run api.DAGRunSummary) bool {
		return run.Namespace == nil || strings.EqualFold(*run.Namespace, ctx.Remote.namespace)
	}
	page, err := ctx.Remote.listQueueItems(ctx, queueName, 1, "")
	if err != nil {
		return err
	}
	runs := page.Items
	if !slices.ContainsFunc(runs, owns) && page.NextCursor != nil {
		if page, err = ctx.Remote.listQueueItems(ctx, queueName, dequeueScanLimit, *page.NextCursor); err != nil {
			return err
		}
		runs = append(runs, page.Items...)
	}
	if i := slices.IndexFunc(runs, owns); i >= 0 {
		return ctx.Remote.dequeueDAGRun(ctx, runs[i].Name, runs[i].DagRunId)
	}
	if page.NextCursor != nil {
		return fmt.Errorf("none of the first %d runs that wait in queue %s is of namespace %s; name the run with --%s",
			len(runs), queueName, ctx.Remote.namespace, dagRunFlagDequeue.name)
	}
	return fmt.Errorf("no dag-run found in queue %s", queueName)
}

// dequeueScanLimit is how many runs after a head of another namespace a
// dequeue without --dag-run looks through for a run of its namespace.
const dequeueScanLimit = 100

func remoteLabelsFromFlag(ctx *Context) (*api.Labels, error) {
	labelsStr, err := labelsParam(ctx)
	if err != nil {
		return nil, err
	}
	if labelsStr == "" {
		return nil, nil
	}
	labels := ir.NewLabels(parseLabels(labelsStr))
	if err := ir.ValidateLabels(labels); err != nil {
		return nil, fmt.Errorf("invalid labels: %w", err)
	}
	labelStrings := labels.Strings()
	converted := make(api.Labels, len(labelStrings))
	copy(converted, labelStrings)
	return &converted, nil
}

func buildRemoteHistoryQuery(ctx *Context, args []string) (remoteHistoryQuery, int, error) {
	var query remoteHistoryQuery
	limit := 100
	if len(args) > 0 {
		if isLikelyLocalDAGArg(args[0]) {
			return query, 0, fmt.Errorf("remote history requires a deployed DAG name, not a local YAML path")
		}
		query.Name = args[0]
	}
	lastDuration, _ := ctx.StringParam("last")
	fromDate, _ := ctx.StringParam("from")
	toDate, _ := ctx.StringParam("to")
	if lastDuration != "" && (fromDate != "" || toDate != "") {
		return query, 0, fmt.Errorf("cannot use --last with --from or --to (conflicting time range specifications)")
	}
	if lastDuration != "" {
		d, err := parseRelativeDuration(lastDuration)
		if err != nil {
			return query, 0, err
		}
		from := time.Now().UTC().Add(-d).Unix()
		query.From = &from
	}
	if fromDate != "" {
		t, err := parseAbsoluteDateTime(fromDate)
		if err != nil {
			return query, 0, err
		}
		from := t.Unix()
		query.From = &from
	}
	if toDate != "" {
		t, err := parseAbsoluteDateTime(toDate)
		if err != nil {
			return query, 0, err
		}
		to := t.Unix()
		query.To = &to
	}
	statusValue, _ := ctx.StringParam("status")
	if statusValue != "" {
		statuses, err := remoteStatusValues(statusValue)
		if err != nil {
			return query, 0, err
		}
		query.Statuses = statuses
	}
	runID, _ := ctx.StringParam("run-id")
	query.RunID = runID
	labelsStr, err := labelsParam(ctx)
	if err != nil {
		return query, 0, err
	}
	query.Labels = parseLabels(labelsStr)
	limitStr, _ := ctx.StringParam("limit")
	if limitStr != "" {
		parsed, err := strconv.Atoi(limitStr)
		if err != nil {
			return query, 0, fmt.Errorf("invalid --limit value %q: must be an integer", limitStr)
		}
		if parsed <= 0 {
			return query, 0, fmt.Errorf("--limit must be greater than 0")
		}
		limit = parsed
	}
	return query, limit, nil
}

func remoteStatusValue(s string) (int, error) {
	if strings.EqualFold(strings.TrimSpace(s), "none") {
		return 0, fmt.Errorf("status %q is not supported in remote history", s)
	}

	status, err := parseStatus(s)
	if err != nil {
		return 0, err
	}
	return int(status), nil
}

func remoteStatusValues(s string) ([]int, error) {
	parts := strings.Split(s, ",")
	statuses := make([]int, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		status, err := remoteStatusValue(trimmed)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, status)
	}
	if len(statuses) == 0 {
		return nil, fmt.Errorf("invalid status %q", s)
	}
	return statuses, nil
}

func waitForRemoteStop(ctx *Context, name, dagRunID string) error {
	timeout := defaultRemoteTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	} else if ctx.Remote != nil && ctx.Remote.client != nil && ctx.Remote.client.Timeout > 0 {
		timeout = ctx.Remote.client.Timeout
	}
	if timeout <= 0 {
		timeout = defaultRemoteTimeout
	}

	timer := time.NewTimer(timeout)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("timed out waiting for remote DAG run %s to stop", dagRunID)
		case <-ticker.C:
			detail, err := ctx.Remote.getDAGRunDetails(ctx, name, dagRunID)
			if err != nil {
				return err
			}
			if ir.Status(detail.Status) != ir.Running {
				return nil
			}
		}
	}
}

func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func derefBool(v *bool) bool {
	return v != nil && *v
}

func derefMap(v *map[string]any) map[string]any {
	if v == nil {
		return nil
	}
	out := make(map[string]any, len(*v))
	maps.Copy(out, *v)
	return out
}

func derefStringSlice(v *[]string) []string {
	if v == nil {
		return nil
	}
	return append([]string{}, (*v)...)
}

func enrichRemoteHistoryStatus(status *ir.DAGRunStatus, detail *api.DAGRunDetails) error {
	remoteStatus, err := toExecStatus(detail)
	if err != nil {
		return err
	}
	status.Labels = remoteStatus.Labels
	status.WorkerID = remoteStatus.WorkerID
	if errs := remoteStatus.Errors(); len(errs) > 0 {
		status.Error = errs[0].Error()
	}
	return nil
}

func labelsFromAPI(labels, deprecatedTags *[]string) []string {
	if labels != nil {
		return derefStringSlice(labels)
	}
	return derefStringSlice(deprecatedTags)
}
