// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

var v2LegacyExecutionFields = map[string]struct{}{
	"call":           {},
	"command":        {},
	"config":         {},
	"exec":           {},
	"llm":            {},
	"messages":       {},
	"params":         {},
	"routes":         {},
	"script":         {},
	"shell":          {},
	"shell_args":     {},
	"shell_packages": {},
	"type":           {},
	"value":          {},
}

var v2RunWithFields = map[string]struct{}{
	"shell":          {},
	"shell_args":     {},
	"shell_packages": {},
}

type actionNormalizer func(normalized map[string]any, with map[string]any) error

// builtinAction is a builtin action: the normalizer that rewrites it into
// step fields, and the loaded step that ActionName traces back to it. An
// action without executorType loads as a run step, a human task, or another
// action's step, so ActionName does not trace it through this table.
type builtinAction struct {
	// executorType is the executor type of the loaded step.
	executorType string
	// variant reads the part of the action name after executorType from the
	// loaded step, as the operation copy names file.copy. Nil marks the
	// default action of the type.
	variant   stepVariant
	normalize actionNormalizer
}

// Name prefixes of builtin action families.
const (
	artifactActionPrefix = "artifact."
	browserActionPrefix  = "browser."
	computerActionPrefix = "computer."
	redisActionPrefix    = "redis."
	stateActionPrefix    = "state."
)

var builtinActions = map[string]builtinAction{
	"a2a.get_task":        operationAction("a2a", "get_task"),
	"a2a.send":            operationAction("a2a", "send"),
	"artifact.list":       operationAction("artifact", "list"),
	"artifact.read":       operationAction("artifact", "read"),
	"artifact.write":      operationAction("artifact", "write"),
	"archive.create":      operationAction("archive", "create"),
	"archive.extract":     operationAction("archive", "extract"),
	"archive.list":        operationAction("archive", "list"),
	"browser.extract":     {normalize: normalizeBrowserExtractAction},
	"browser.run":         {executorType: ir.ExecutorTypeBrowser, normalize: normalizeBrowserRunAction},
	"agent.run":           {normalize: normalizeAgentRunAction},
	"chat.completion":     {executorType: "chat", normalize: normalizeChatAction},
	"clickhouse.query":    {executorType: "clickhouse", normalize: normalizeClickHouseQueryAction},
	"computer.extract":    {normalize: normalizeComputerExtractAction},
	"computer.run":        {executorType: ir.ExecutorTypeComputer, normalize: normalizeComputerRunAction},
	"container.run":       optionalCommandAction("container", "command"),
	"dag.enqueue":         {executorType: ir.ExecutorTypeDAGEnqueue, normalize: normalizeDagEnqueueAction},
	"dag.run":             {executorType: ir.ExecutorTypeDAG, normalize: normalizeDagRunAction},
	"data.convert":        operationAction("data", "convert"),
	"data.pick":           operationAction("data", "pick"),
	"data.filter":         operationAction("data", "filter"),
	"decision.evaluate":   {executorType: "decision", normalize: normalizeDecisionAction},
	"docker.run":          optionalCommandAction("docker", "command"),
	"exec":                {normalize: normalizeExecAction},
	"file.copy":           operationAction("file", "copy"),
	"file.delete":         operationAction("file", "delete"),
	"file.list":           operationAction("file", "list"),
	"file.mkdir":          operationAction("file", "mkdir"),
	"file.move":           operationAction("file", "move"),
	"file.read":           operationAction("file", "read"),
	"file.stat":           operationAction("file", "stat"),
	"file.write":          operationAction("file", "write"),
	"git.checkout":        operationAction("git", "checkout"),
	"git.worktree.add":    {executorType: "git", variant: operationVariant, normalize: normalizeGitWorktreeAddAction},
	"git.worktree.remove": {executorType: "git", variant: operationVariant, normalize: normalizeGitWorktreeRemoveAction},
	"harness.run":         {executorType: "harness", normalize: normalizeHarnessRunAction},
	"http.request":        {executorType: "http", normalize: normalizeHTTPRequestAction},
	humanTaskAction:       {normalize: normalizeHumanTaskAction},
	"jq.filter":           {executorType: "jq", normalize: normalizeJQFilterAction},
	"js.run":              {executorType: "js", normalize: normalizeJSRunAction},
	"k8s.run":             optionalCommandAction("k8s", "command"),
	"kubernetes.run":      optionalCommandAction("kubernetes", "command"),
	"log.write":           {executorType: "log", normalize: normalizeLogAction},
	"mail.organize":       {executorType: "mail", variant: operationVariant, normalize: normalizeMailOrganizeAction},
	"mail.search":         {executorType: "mail", variant: operationVariant, normalize: normalizeMailSearchAction},
	"mail.send":           typedAction("mail"),
	"mcp.call":            typedAction("mcp"),
	"noop":                {executorType: "noop", normalize: normalizeNoopAction},
	"outputs.write":       operationAction("outputs", "write"),
	"postgres.query":      commandAction("postgres", "query"),
	"postgres.import":     importAction("postgres"),
	"router.route":        {executorType: ir.ExecutorTypeRouter, normalize: normalizeRouterAction},
	"s3.delete":           operationAction("s3", "delete"),
	"s3.download":         operationAction("s3", "download"),
	"s3.list":             operationAction("s3", "list"),
	"s3.upload":           operationAction("s3", "upload"),
	"sftp.download":       directionAction("sftp", "download"),
	"sftp.upload":         directionAction("sftp", "upload"),
	"sqlite.query":        commandAction("sqlite", "query"),
	"sqlite.import":       importAction("sqlite"),
	"ssh.run":             commandAction("ssh", "command"),
	"state.delete":        operationAction("state", "delete"),
	"state.diff":          operationAction("state", "diff"),
	"state.get":           operationAction("state", "get"),
	"state.list":          operationAction("state", "list"),
	"state.set":           operationAction("state", "set"),
	"template.render":     {executorType: "template", normalize: normalizeTemplateAction},
	"wait.duration":       operationAction("wait", "duration"),
	"wait.file":           operationAction("wait", "file"),
	"wait.http":           operationAction("wait", "http"),
	"wait.until":          operationAction("wait", "until"),
	"xlsx.append":         xlsxAction("append", true),
	"xlsx.convert":        xlsxAction("convert", true),
	"xlsx.extract":        xlsxExtractAction(),
	"xlsx.info":           xlsxAction("info", true),
	"xlsx.list_sheets":    xlsxAction("list_sheets", true),
	"xlsx.read":           xlsxAction("read", true),
	"xlsx.sheet":          xlsxAction("sheet", true),
	"xlsx.update_rows":    xlsxAction("update_rows", true),
	"xlsx.validate":       xlsxAction("validate", true),
	"xlsx.write":          xlsxAction("write", true),
	"xlsx.write_cells":    xlsxAction("write_cells", true),
}

// normalizeStepExecutionRaw rewrites the run or action of raw, a step as
// written, into step fields. location names the step in the error of a
// mistyped name.
func normalizeStepExecutionRaw(raw map[string]any, registry *customStepTypeRegistry, location string) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}

	_, hasRun := raw["run"]
	_, hasAction := raw["action"]
	if !hasRun && !hasAction {
		return raw, nil
	}
	if hasRun && hasAction {
		return nil, ir.NewValidationError("action", raw["action"], fmt.Errorf("run cannot be used together with action"))
	}

	normalized := cloneMap(raw)
	if hasRun {
		if err := normalizeRunStep(normalized, raw); err != nil {
			return nil, locateWithKey(err, location, raw)
		}
		return normalized, nil
	}

	if err := normalizeActionStep(normalized, raw, registry, location); err != nil {
		return nil, err
	}
	return normalized, nil
}

func normalizeRunStep(normalized, raw map[string]any) error {
	for field := range v2LegacyExecutionFields {
		if _, exists := raw[field]; exists {
			return ir.NewValidationError("run", raw["run"], fmt.Errorf("run cannot be used together with %s", field))
		}
	}

	runValue := raw["run"]
	switch runValue.(type) {
	case string, []any:
	default:
		return ir.NewValidationError("run", runValue, fmt.Errorf("run must be a string or array"))
	}

	if withRaw, exists := raw["with"]; exists {
		with, ok := withRaw.(map[string]any)
		if !ok {
			return ir.NewValidationError("with", withRaw, fmt.Errorf("with must be an object"))
		}
		for key, val := range with {
			if _, ok := v2RunWithFields[key]; !ok {
				return unsupportedWithKey(with, fmt.Sprintf("run only supports shell, shell_args, and shell_packages in with; got %q", key), key, sortedKeys(v2RunWithFields)...)
			}
			normalized[key] = cloneAny(val)
		}
		delete(normalized, "with")
	}

	normalized["command"] = cloneAny(runValue)
	delete(normalized, "run")
	return nil
}

func normalizeActionStep(normalized, raw map[string]any, registry *customStepTypeRegistry, location string) error {
	for field := range v2LegacyExecutionFields {
		if _, exists := raw[field]; exists {
			return ir.NewValidationError("action", raw["action"], fmt.Errorf("action cannot be used together with %s", field))
		}
	}

	action, ok := raw["action"].(string)
	if !ok {
		return ir.NewValidationError("action", raw["action"], fmt.Errorf("action must be a string"))
	}
	action = strings.TrimSpace(action)
	if action == "" {
		return ir.NewValidationError("action", raw["action"], fmt.Errorf("action is required"))
	}
	if isRemoteActionReference(action) {
		with, err := actionWith(raw)
		if err != nil {
			return err
		}
		if err := validateRemoteActionReference(action); err != nil {
			return ir.NewValidationError("action", raw["action"], err)
		}
		return normalizeRemoteAction(normalized, action, with)
	}
	if strings.Contains(action, "@") {
		return ir.NewValidationError("action", raw["action"], fmt.Errorf("versioned action references must use official action@version or GitHub owner/repo@version"))
	}

	if registry != nil {
		if customType, ok := registry.Lookup(action); ok && customType.Kind == customStepKindAction {
			normalized["type"] = action
			delete(normalized, "action")
			return nil
		}
	}

	with, err := actionWith(raw)
	if err != nil {
		return err
	}

	if isRegisteredExecutorTypeName(action) {
		return finishAction(normalized, action, with)
	}

	if builtin, ok := builtinActions[action]; ok {
		return locateWithKey(builtin.normalize(normalized, with), location, raw)
	}
	if after, ok0 := strings.CutPrefix(action, redisActionPrefix); ok0 {
		return normalizeRedisAction(normalized, with, after)
	}
	return atLocation(location, "action", raw, unknownAction(action, registry))
}

// unknownAction returns the error of action, which names no action, with the
// builtin or custom action it may mean.
func unknownAction(action string, registry *customStepTypeRegistry) error {
	known := slices.Collect(maps.Keys(builtinActions))
	if registry != nil {
		for name, customType := range registry.entries {
			if customType.Kind == customStepKindAction {
				known = append(known, name)
			}
		}
	}
	// A Redis action is redis. followed by any operation.
	if _, operation, ok := strings.Cut(action, "."); ok && operation != "" {
		known = append(known, redisActionPrefix+operation)
	}
	return suggest(fmt.Errorf("unknown action %q", action), action, known)
}

// unknownType returns the error of typeName, which a step has as type and
// which names no step type. It is often the name of an action.
func unknownType(typeName string, registry *customStepTypeRegistry) error {
	_, isAction := builtinActions[typeName]
	if isAction || strings.HasPrefix(typeName, redisActionPrefix) {
		return fmt.Errorf("unknown type %q. Use action: %s", typeName, typeName)
	}
	return unknownAction(typeName, registry)
}

func isRemoteActionReference(action string) bool {
	return strings.HasPrefix(action, "source:") || isOfficialActionReference(action) || isGitHubActionReference(action)
}

func validateRemoteActionReference(action string) error {
	if after, ok := strings.CutPrefix(action, "source:"); ok {
		target, version, err := splitActionRef(after)
		if err != nil || target == "" {
			return fmt.Errorf("source action references must use source:target@version")
		}
		if !isSafeActionVersion(version) {
			return fmt.Errorf("invalid action version %q", version)
		}
		return nil
	}
	if isOfficialActionReference(action) || isGitHubActionReference(action) {
		return nil
	}
	return fmt.Errorf("versioned action references must use official action@version or GitHub owner/repo@version")
}

func isOfficialActionReference(action string) bool {
	target, version, err := splitActionRef(action)
	return err == nil && isOfficialActionTarget(target) && isSafeActionVersion(version)
}

func isGitHubActionReference(action string) bool {
	target, version, err := splitActionRef(action)
	return err == nil && isGitHubActionTarget(target) && isSafeActionVersion(version)
}

func isOfficialActionTarget(target string) bool {
	target = strings.TrimSpace(target)
	if target == "" || strings.Contains(target, "/") {
		return false
	}
	if target == "." || target == ".." || strings.HasPrefix(target, ".") || strings.HasPrefix(target, "-") || strings.HasSuffix(target, ".git") {
		return false
	}
	for _, r := range target {
		if !isGitHubRepoRune(r) {
			return false
		}
	}
	return true
}

func splitActionRef(action string) (string, string, error) {
	idx := strings.LastIndex(action, "@")
	if idx <= 0 || idx == len(action)-1 {
		return "", "", fmt.Errorf("action ref must be target@version")
	}
	return strings.TrimSpace(action[:idx]), strings.TrimSpace(action[idx+1:]), nil
}

func isGitHubActionTarget(target string) bool {
	parts := strings.Split(target, "/")
	if len(parts) != 2 {
		return false
	}
	owner, repo := parts[0], parts[1]
	if owner == "" || repo == "" || strings.HasPrefix(owner, "-") || strings.HasSuffix(owner, "-") {
		return false
	}
	if len(owner) > 39 || repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
		return false
	}
	for _, r := range owner {
		if !isGitHubOwnerRune(r) {
			return false
		}
	}
	for _, r := range repo {
		if !isGitHubRepoRune(r) {
			return false
		}
	}
	return true
}

func isGitHubOwnerRune(r rune) bool {
	return r >= 'A' && r <= 'Z' ||
		r >= 'a' && r <= 'z' ||
		r >= '0' && r <= '9' ||
		r == '-'
}

func isGitHubRepoRune(r rune) bool {
	return isGitHubOwnerRune(r) || r == '_' || r == '.'
}

func isSafeActionVersion(version string) bool {
	version = strings.TrimSpace(version)
	if version == "" ||
		strings.HasPrefix(version, "-") ||
		strings.ContainsAny(version, " \t\r\n\\~^:?*[]") ||
		strings.Contains(version, "..") ||
		strings.Contains(version, "@{") ||
		strings.Contains(version, "//") ||
		strings.HasSuffix(version, "/") ||
		strings.HasSuffix(version, ".") ||
		strings.HasSuffix(version, ".lock") {
		return false
	}
	for part := range strings.SplitSeq(version, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func normalizeRemoteAction(normalized map[string]any, action string, with map[string]any) error {
	cfg := map[string]any{
		"ref":   action,
		"input": map[string]any{},
	}
	if len(with) > 0 {
		cfg["input"] = with
	}
	normalized["type"] = ir.ExecutorTypeAction
	normalized["with"] = cfg
	delete(normalized, "action")
	return nil
}

func actionWith(raw map[string]any) (map[string]any, error) {
	withRaw, exists := raw["with"]
	if !exists {
		return nil, nil
	}
	with, ok := withRaw.(map[string]any)
	if !ok {
		return nil, ir.NewValidationError("with", nil, fmt.Errorf("with must be an object"))
	}
	return cloneMap(with), nil
}

func requireActionField(with map[string]any, field string) (any, error) {
	value, exists := with[field]
	if !exists {
		return nil, missingWithKey(with, fmt.Sprintf("with.%s is required", field), field)
	}
	return value, nil
}

func requireActionStringField(with map[string]any, field string) (string, error) {
	value, err := requireActionField(with, field)
	if err != nil {
		return "", err
	}
	str, ok := value.(string)
	if !ok || strings.TrimSpace(str) == "" {
		return "", ir.NewValidationError("with", with, fmt.Errorf("with.%s must be a non-empty string", field))
	}
	return strings.TrimSpace(str), nil
}

func finishAction(normalized map[string]any, executorType string, with map[string]any) error {
	normalized["type"] = executorType
	if len(with) == 0 {
		delete(normalized, "with")
	} else {
		normalized["with"] = with
	}
	delete(normalized, "action")
	return nil
}

func normalizeTypedAction(normalized map[string]any, executorType string, with map[string]any) error {
	return finishAction(normalized, executorType, with)
}

func typedAction(executorType string) builtinAction {
	return builtinAction{
		executorType: executorType,
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeTypedAction(normalized, executorType, with)
		},
	}
}

func normalizeDecisionAction(normalized map[string]any, with map[string]any) error {
	_, hasOutput := normalized["output"]
	_, hasSchema := normalized["output_schema"]
	stdout, _ := normalized["stdout"].(map[string]any)
	_, hasStdoutOutputs := stdout["outputs"]
	if !hasOutput && !hasSchema && !hasStdoutOutputs {
		normalized["output_schema"] = map[string]any{
			"type":     "object",
			"required": []any{"answers", "model", "usage"},
			"properties": map[string]any{
				"answers": map[string]any{"type": "object"},
				"model":   map[string]any{"type": "string"},
				"usage":   map[string]any{"type": "object"},
			},
		}
	}
	return finishAction(normalized, "decision", with)
}

// normalizeBrowserRunAction moves with.llm to the step llm field, where it
// replaces the DAG-level llm block as it does for chat.completion.
func normalizeBrowserRunAction(normalized map[string]any, with map[string]any) error {
	if _, ok := with["do"]; !ok {
		return missingWithKey(with, "browser.run requires with.do", "do")
	}
	moveActionLLM(normalized, with)
	return finishAction(normalized, ir.ExecutorTypeBrowser, with)
}

// moveActionLLM moves with.llm to the step llm field.
func moveActionLLM(normalized map[string]any, with map[string]any) {
	if llm, ok := with["llm"]; ok {
		normalized["llm"] = llm
		delete(with, "llm")
	}
}

// normalizeComputerRunAction moves with.llm to the step llm field, as
// browser.run does.
func normalizeComputerRunAction(normalized map[string]any, with map[string]any) error {
	if _, ok := with["do"]; !ok {
		return missingWithKey(with, "computer.run requires with.do", "do")
	}
	moveActionLLM(normalized, with)
	return finishAction(normalized, ir.ExecutorTypeComputer, with)
}

// normalizeComputerExtractAction rewrites computer.extract into computer.run
// with a single extract operation.
func normalizeComputerExtractAction(normalized map[string]any, with map[string]any) error {
	if err := singleExtractOperation(with); err != nil {
		return err
	}
	return normalizeComputerRunAction(normalized, with)
}

// normalizeBrowserExtractAction rewrites browser.extract into browser.run
// with a single extract operation.
func normalizeBrowserExtractAction(normalized map[string]any, with map[string]any) error {
	if _, err := requireActionStringField(with, "url"); err != nil {
		return err
	}
	if err := singleExtractOperation(with); err != nil {
		return err
	}
	return normalizeBrowserRunAction(normalized, with)
}

// singleExtractOperation replaces with.instruction, with.schema, and
// with.timeout by a with.do holding one extract operation.
func singleExtractOperation(with map[string]any) error {
	instruction, err := requireActionStringField(with, "instruction")
	if err != nil {
		return err
	}
	schema, ok := with["schema"].(map[string]any)
	if !ok {
		return ir.NewValidationError("with", with, fmt.Errorf("with.schema must be an object schema"))
	}
	extract := map[string]any{
		"extract": map[string]any{"instruction": instruction, "schema": schema},
	}
	if timeout, ok := with["timeout"]; ok {
		extract["timeout"] = timeout
		delete(with, "timeout")
	}
	delete(with, "instruction")
	delete(with, "schema")
	with["do"] = []any{extract}
	return nil
}

func normalizeHTTPRequestAction(normalized map[string]any, with map[string]any) error {
	if _, err := requireActionStringField(with, "method"); err != nil {
		return err
	}
	if _, err := requireActionStringField(with, "url"); err != nil {
		return err
	}
	return finishAction(normalized, "http", with)
}

func normalizeDagRunAction(normalized map[string]any, with map[string]any) error {
	dagName, err := requireActionStringField(with, "dag")
	if err != nil {
		return err
	}
	for key := range with {
		if key != "dag" && key != "params" {
			return unsupportedWithKey(with, fmt.Sprintf("dag.run does not support with.%s", key), key, "dag", "params")
		}
	}
	normalized["call"] = dagName
	if params, ok := with["params"]; ok {
		normalized["params"] = cloneAny(params)
	}
	delete(normalized, "with")
	delete(normalized, "action")
	return nil
}

func normalizeDagEnqueueAction(normalized map[string]any, with map[string]any) error {
	dagName, err := requireActionStringField(with, "dag")
	if err != nil {
		return err
	}
	for key := range with {
		if key != "dag" && key != "params" && key != "queue" {
			return unsupportedWithKey(with, fmt.Sprintf("dag.enqueue does not support with.%s", key), key, "dag", "params", "queue")
		}
	}
	normalized["type"] = ir.ExecutorTypeDAGEnqueue
	normalized["call"] = dagName
	if params, ok := with["params"]; ok {
		normalized["params"] = cloneAny(params)
	}
	config := make(map[string]any)
	if queue, ok := with["queue"]; ok {
		config["queue"] = cloneAny(queue)
	}
	if len(config) > 0 {
		normalized["with"] = config
	} else {
		delete(normalized, "with")
	}
	delete(normalized, "action")
	return nil
}

func normalizeExecAction(normalized map[string]any, with map[string]any) error {
	command, err := requireActionStringField(with, "command")
	if err != nil {
		return err
	}
	exec := map[string]any{"command": command}
	if args, ok := with["args"]; ok {
		exec["args"] = cloneAny(args)
	}
	for key := range with {
		if key != "command" && key != "args" {
			return unsupportedWithKey(with, fmt.Sprintf("exec does not support with.%s", key), key, "command", "args")
		}
	}
	normalized["exec"] = exec
	delete(normalized, "with")
	delete(normalized, "action")
	return nil
}

func normalizeCommandAction(normalized map[string]any, executorType string, with map[string]any, field string) error {
	value, err := requireActionField(with, field)
	if err != nil {
		return err
	}
	delete(with, field)
	normalized["command"] = cloneAny(value)
	return finishAction(normalized, executorType, with)
}

func commandAction(executorType, field string) builtinAction {
	return builtinAction{
		executorType: executorType,
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeCommandAction(normalized, executorType, with, field)
		},
	}
}

// normalizeClickHouseQueryAction takes the SQL from with.query, which becomes
// the step command, or from with.file, which the executor reads.
func normalizeClickHouseQueryAction(normalized map[string]any, with map[string]any) error {
	_, hasQuery := with["query"]
	_, hasFile := with["file"]
	switch {
	case hasQuery && hasFile:
		return ir.NewValidationError("with", nil, fmt.Errorf("with.query and with.file are mutually exclusive"))
	case hasFile:
		return finishAction(normalized, "clickhouse", with)
	case hasQuery:
		return normalizeCommandAction(normalized, "clickhouse", with, "query")
	default:
		return missingWithKey(with, "with.query or with.file is required", "query", "file")
	}
}

func normalizeOptionalCommandAction(normalized map[string]any, executorType string, with map[string]any, field string) error {
	if value, ok := with[field]; ok {
		delete(with, field)
		normalized["command"] = cloneAny(value)
	}
	return finishAction(normalized, executorType, with)
}

func optionalCommandAction(executorType, field string) builtinAction {
	return builtinAction{
		executorType: executorType,
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeOptionalCommandAction(normalized, executorType, with, field)
		},
	}
}

func normalizeHarnessRunAction(normalized map[string]any, with map[string]any) error {
	if raw, ok := with["skills"]; ok {
		// An explicit empty list must survive normalization so a child
		// handler can clear inherited skills.
		if _, err := ir.ParseHarnessSkills(raw); err != nil && !ir.IsHarnessSkillsRef(raw) {
			return ir.NewValidationError("with.skills", nil, err)
		}
	}
	if files, ok := with["prompt_files"]; ok {
		if _, hasPrompt := with["prompt"]; hasPrompt {
			return ir.NewValidationError("with.prompt_files", files, fmt.Errorf("with.prompt and with.prompt_files are mutually exclusive"))
		}
		if err := finishAction(normalized, "harness", with); err != nil {
			return err
		}
	} else {
		if _, ok := with["prompt"]; !ok {
			return missingWithKey(with, "with.prompt is required when with.prompt_files is not supplied", "prompt", "prompt_files")
		}
		if err := normalizeCommandAction(normalized, "harness", with, "prompt"); err != nil {
			return err
		}
	}
	cfg, _ := normalized["with"].(map[string]any)
	if stdin, ok := cfg["stdin"]; ok {
		text, ok := stdin.(string)
		if !ok {
			return ir.NewValidationError("with.stdin", stdin, fmt.Errorf("with.stdin must be a string"))
		}
		normalized["script"] = text
		delete(cfg, "stdin")
		if len(cfg) == 0 {
			delete(normalized, "with")
		}
	}
	return nil
}

func normalizeImportAction(normalized map[string]any, executorType string, with map[string]any) error {
	if _, err := requireActionField(with, "import"); err != nil {
		return err
	}
	return finishAction(normalized, executorType, with)
}

func importAction(executorType string) builtinAction {
	return builtinAction{
		executorType: executorType,
		variant:      configKeyVariant("import"),
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeImportAction(normalized, executorType, with)
		},
	}
}

func normalizeDirectionAction(normalized map[string]any, executorType string, with map[string]any, direction string) error {
	if with == nil {
		with = map[string]any{}
	}
	if existing, ok := with["direction"]; ok && existing != direction {
		return ir.NewValidationError("with.direction", existing, fmt.Errorf("direction must be %q for this action", direction))
	}
	with["direction"] = direction
	return finishAction(normalized, executorType, with)
}

func directionAction(executorType, direction string) builtinAction {
	return builtinAction{
		executorType: executorType,
		variant:      configValueVariant("direction"),
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeDirectionAction(normalized, executorType, with, direction)
		},
	}
}

func normalizeOperationAction(normalized map[string]any, executorType string, with map[string]any, operation string) error {
	normalized["command"] = operation
	return finishAction(normalized, executorType, with)
}

func operationAction(executorType, operation string) builtinAction {
	return builtinAction{
		executorType: executorType,
		variant:      operationVariant,
		normalize: func(normalized map[string]any, with map[string]any) error {
			return normalizeOperationAction(normalized, executorType, with, operation)
		},
	}
}

func normalizeGitWorktreeAddAction(normalized map[string]any, with map[string]any) error {
	if err := validateGitWorktreeOutputOverrides(normalized); err != nil {
		return err
	}
	if err := validateGitWorktreeFields(with, map[string]gitWorktreeFieldKind{
		"branch":        gitWorktreeString,
		"path":          gitWorktreeString,
		"create_branch": gitWorktreeBool,
		"base":          gitWorktreeString,
	}); err != nil {
		return err
	}
	if _, hasBranch := with["branch"]; hasBranch {
		if _, hasBase := with["base"]; hasBase {
			createBranch, _ := with["create_branch"].(bool)
			if !createBranch {
				return ir.NewValidationError("with", with, fmt.Errorf("with.base requires create_branch: true when branch is specified"))
			}
		}
	}
	return normalizeOperationAction(normalized, "git", with, "worktree.add")
}

func normalizeGitWorktreeRemoveAction(normalized map[string]any, with map[string]any) error {
	if err := validateGitWorktreeOutputOverrides(normalized); err != nil {
		return err
	}
	if err := validateGitWorktreeFields(with, map[string]gitWorktreeFieldKind{
		"branch":              gitWorktreeString,
		"path":                gitWorktreeString,
		"force":               gitWorktreeBool,
		"delete_branch":       gitWorktreeBool,
		"force_delete_branch": gitWorktreeBool,
	}); err != nil {
		return err
	}
	_, hasBranch := with["branch"]
	_, hasPath := with["path"]
	if !hasBranch && !hasPath {
		return ir.NewValidationError("with", with, fmt.Errorf("git.worktree.remove requires with.branch or with.path"))
	}
	deleteBranch, _ := with["delete_branch"].(bool)
	if deleteBranch && !hasBranch {
		return ir.NewValidationError("with", with, fmt.Errorf("with.delete_branch requires with.branch"))
	}
	forceDeleteBranch, _ := with["force_delete_branch"].(bool)
	if forceDeleteBranch && !deleteBranch {
		return ir.NewValidationError("with", with, fmt.Errorf("with.force_delete_branch requires delete_branch: true"))
	}
	return normalizeOperationAction(normalized, "git", with, "worktree.remove")
}

type gitWorktreeFieldKind uint8

const (
	gitWorktreeString gitWorktreeFieldKind = iota
	gitWorktreeBool
)

func validateGitWorktreeFields(with map[string]any, allowed map[string]gitWorktreeFieldKind) error {
	for name, value := range with {
		kind, ok := allowed[name]
		if !ok {
			return unsupportedWithKey(with, fmt.Sprintf("unsupported git worktree field %q", name), name, sortedKeys(allowed)...)
		}
		switch kind {
		case gitWorktreeString:
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return ir.NewValidationError("with", with, fmt.Errorf("with.%s must be a non-empty string", name))
			}
		case gitWorktreeBool:
			if _, ok := value.(bool); !ok {
				return ir.NewValidationError("with", with, fmt.Errorf("with.%s must be a boolean", name))
			}
		}
	}
	return nil
}

func validateGitWorktreeOutputOverrides(normalized map[string]any) error {
	return validateFixedOutputs(normalized, "git worktree")
}

// validateFixedOutputs rejects output declarations on actions whose outputs
// are fixed.
func validateFixedOutputs(normalized map[string]any, action string) error {
	err := fmt.Errorf("%s actions have fixed outputs", action)
	if _, ok := normalized["output"]; ok {
		return ir.NewValidationError("output", normalized["output"], err)
	}
	if _, ok := normalized["outputs"]; ok {
		return ir.NewValidationError("outputs", normalized["outputs"], err)
	}
	stdout, ok := normalized["stdout"].(map[string]any)
	if ok {
		if _, hasOutputs := stdout["outputs"]; hasOutputs {
			return ir.NewValidationError("stdout.outputs", stdout["outputs"], err)
		}
	}
	return nil
}

func normalizeTemplateAction(normalized map[string]any, with map[string]any) error {
	_, hasTemplate := with["template"]
	refValue, hasRef := with["template_ref"]
	if hasTemplate == hasRef {
		return missingWithKey(with, "template.render requires exactly one of with.template or with.template_ref", "template", "template_ref")
	}

	if hasTemplate {
		template, err := requireActionStringField(with, "template")
		if err != nil {
			return err
		}
		delete(with, "template")
		normalized["script"] = template
		return finishAction(normalized, "template", with)
	}

	ref, ok := refValue.(string)
	if !ok || !cmnvalue.IsExactRef(ref) {
		return ir.NewValidationError("with", with, fmt.Errorf("with.template_ref must be one complete scoped value reference such as ${env.NAME}"))
	}
	return finishAction(normalized, "template", with)
}

func normalizeJQFilterAction(normalized map[string]any, with map[string]any) error {
	filter, err := requireActionField(with, "filter")
	if err != nil {
		return err
	}
	delete(with, "filter")
	normalized["command"] = cloneAny(filter)
	if data, ok := with["data"]; ok {
		if _, hasInput := with["input"]; hasInput {
			return ir.NewValidationError("with", with, fmt.Errorf("jq.filter does not allow both with.data and with.input"))
		}
		script, err := stringifyActionData(data)
		if err != nil {
			return ir.NewValidationError("with.data", data, err)
		}
		normalized["script"] = script
		delete(with, "data")
	}
	return finishAction(normalized, "jq", with)
}

func normalizeJSRunAction(normalized map[string]any, with map[string]any) error {
	value, err := requireActionField(with, "script")
	if err != nil {
		return err
	}
	script, ok := value.(string)
	if !ok || strings.TrimSpace(script) == "" {
		return ir.NewValidationError("with", with, fmt.Errorf("with.script must be a non-empty string"))
	}
	if _, hasInput := with["input"]; hasInput {
		if _, hasFile := with["input_file"]; hasFile {
			return ir.NewValidationError("with", with, fmt.Errorf("js.run does not allow both with.input and with.input_file"))
		}
	}
	delete(with, "script")
	normalized["script"] = script
	return finishAction(normalized, "js", with)
}

func stringifyActionData(data any) (string, error) {
	switch val := data.(type) {
	case string:
		if strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("with.data must not be empty")
		}
		return val, nil
	default:
		encoded, err := json.Marshal(val)
		if err != nil {
			return "", fmt.Errorf("with.data must be JSON-serializable: %w", err)
		}
		return string(encoded), nil
	}
}

func normalizeLogAction(normalized map[string]any, with map[string]any) error {
	if _, err := requireActionStringField(with, "message"); err != nil {
		return err
	}
	return finishAction(normalized, "log", with)
}

func normalizeRouterAction(normalized map[string]any, with map[string]any) error {
	value, err := requireActionStringField(with, "value")
	if err != nil {
		return err
	}
	routes, err := requireActionField(with, "routes")
	if err != nil {
		return err
	}
	delete(with, "value")
	delete(with, "routes")
	normalized["value"] = value
	normalized["routes"] = cloneAny(routes)
	return finishAction(normalized, ir.ExecutorTypeRouter, with)
}

func normalizeChatAction(normalized map[string]any, with map[string]any) error {
	messages, ok, err := actionMessages(with)
	if err != nil {
		return err
	}
	if !ok {
		return missingWithKey(with, "chat.completion requires with.prompt or with.messages", "prompt", "messages")
	}
	normalized["messages"] = messages
	delete(with, "prompt")
	delete(with, "messages")
	if len(with) > 0 {
		normalized["llm"] = with
	}
	delete(normalized, "with")
	normalized["type"] = "chat"
	delete(normalized, "action")
	return nil
}

func actionMessages(with map[string]any) ([]any, bool, error) {
	if with == nil {
		return nil, false, nil
	}
	if promptRaw, ok := with["prompt"]; ok {
		prompt, ok := promptRaw.(string)
		if !ok || strings.TrimSpace(prompt) == "" {
			return nil, false, ir.NewValidationError("with.prompt", promptRaw, fmt.Errorf("with.prompt must be a non-empty string"))
		}
		return []any{map[string]any{"role": "user", "content": prompt}}, true, nil
	}
	if messagesRaw, ok := with["messages"]; ok {
		messages, ok := messagesRaw.([]any)
		if !ok || len(messages) == 0 {
			return nil, false, ir.NewValidationError("with.messages", messagesRaw, fmt.Errorf("with.messages must be a non-empty array"))
		}
		return cloneAny(messages).([]any), true, nil
	}
	return nil, false, nil
}

func normalizeRedisAction(normalized map[string]any, with map[string]any, op string) error {
	op = strings.TrimSpace(op)
	if op == "" {
		return ir.NewValidationError("action", normalized["action"], fmt.Errorf("redis action requires an operation name"))
	}
	if with == nil {
		with = map[string]any{}
	}
	if existing, ok := with["command"]; ok && !strings.EqualFold(fmt.Sprintf("%v", existing), op) {
		return ir.NewValidationError("with.command", existing, fmt.Errorf("command must be %q for this action", strings.ToUpper(op)))
	}
	with["command"] = strings.ToUpper(op)
	return finishAction(normalized, "redis", with)
}

func normalizeNoopAction(normalized map[string]any, with map[string]any) error {
	if len(with) > 0 {
		return ir.NewValidationError("with", with, fmt.Errorf("noop does not accept with"))
	}
	return finishAction(normalized, "noop", nil)
}

func isBuiltinActionName(name string) bool {
	name = strings.TrimSpace(name)
	if _, ok := builtinActions[name]; ok {
		return true
	}
	return strings.HasPrefix(name, redisActionPrefix) && strings.TrimPrefix(name, redisActionPrefix) != ""
}
