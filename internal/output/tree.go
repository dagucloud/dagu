// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Tree drawing characters using Unicode box-drawing characters.
const (
	TreeBranch     = "├─"
	TreeLastBranch = "└─"
	TreePipe       = "│ "
	TreeSpace      = "  "
)

const (
	// DefaultMaxOutputLines is the default number of lines to show for stdout/stderr.
	DefaultMaxOutputLines = 50
	// DefaultMaxWidth is the maximum line width before wrapping.
	DefaultMaxWidth = 80
	// DefaultMaxSubRunDepth is the default nesting limit when expanding sub-DAG runs.
	DefaultMaxSubRunDepth = 5
	// maxSubRunLookups caps the sub-run status lookups of one render, so the
	// cost stays bounded however many sub-runs a run has.
	maxSubRunLookups = 1000
	// maxExpandedFailedSubRuns caps the failed sub-run trees rendered. Failed
	// sub-runs have their own budget so that succeeded ones cannot use it up.
	maxExpandedFailedSubRuns = 20
	// maxExpandedSubRuns caps the sub-run trees rendered for sub-runs that did
	// not fail.
	maxExpandedSubRuns = 30
)

// SubRunResolver loads the status of a sub-DAG run for tree expansion.
type SubRunResolver func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error)

// Config holds configuration for tree rendering.
type Config struct {
	ColorEnabled   bool           // Enable colored output using ANSI escape codes.
	ShowStdout     bool           // Display stdout content in the tree.
	ShowStderr     bool           // Display stderr content in the tree.
	MaxOutputLines int            // Limit stdout/stderr to last N lines (0 = unlimited).
	MaxWidth       int            // Maximum line width before wrapping (0 = no wrapping).
	MaxSubRunDepth int            // Nesting limit for expanded sub-run trees (0 = no expansion).
	SubRunResolver SubRunResolver // Loads sub-run status for expansion; nil disables expansion.
}

// DefaultConfig returns the default configuration with sensible defaults.
func DefaultConfig() Config {
	return Config{
		ColorEnabled:   true,
		ShowStdout:     true,
		ShowStderr:     true,
		MaxOutputLines: DefaultMaxOutputLines,
		MaxWidth:       DefaultMaxWidth,
		MaxSubRunDepth: DefaultMaxSubRunDepth,
	}
}

// Renderer renders DAG execution status as a tree structure.
type Renderer struct {
	config  Config
	subRuns subRunExpansion
}

// subRunExpansion tracks sub-run expansion within one render.
type subRunExpansion struct {
	lookups        int // Status lookups made.
	failedExpanded int // Failed sub-runs rendered as a tree.
	otherExpanded  int // Other sub-runs rendered as a tree.

	// Sub-runs left as a reference line, by reason.
	failedSkipped int // Failed, over maxExpandedFailedSubRuns.
	otherSkipped  int // Not failed, over maxExpandedSubRuns.
	unresolved    int // Status could not be loaded.
	tooDeep       int // Nested below MaxSubRunDepth.
}

// text applies a soft light blue color (ANSI 256 color 110) for visual distinction.
func (r *Renderer) text(s string) string {
	if !r.config.ColorEnabled {
		return s
	}
	return "\033[38;5;110m" + s + "\033[0m"
}

// gray applies a medium gray color (ANSI 256 color 245) for secondary information.
func (r *Renderer) gray(s string) string {
	if !r.config.ColorEnabled {
		return s
	}
	return "\033[38;5;245m" + s + "\033[0m"
}

// branchChar returns the appropriate tree branch character based on position.
func branchChar(isLast bool) string {
	if isLast {
		return TreeLastBranch
	}
	return TreeBranch
}

// childPrefix returns the prefix for child elements based on parent position.
func childPrefix(prefix string, isLast bool) string {
	if isLast {
		return prefix + TreeSpace
	}
	return prefix + TreePipe
}

// NewRenderer creates a new tree renderer with the given configuration.
func NewRenderer(config Config) *Renderer {
	return &Renderer{config: config}
}

// RenderDAGStatus renders the complete DAG status as a tree structure.
func (r *Renderer) RenderDAGStatus(dag *ir.DAG, status *ir.DAGRunStatus) string {
	r.subRuns = subRunExpansion{}
	var buf strings.Builder

	buf.WriteString(r.renderHeader(status))
	buf.WriteString("\n\n")
	buf.WriteString(r.renderDAGLine(dag, status))
	buf.WriteString("\n")

	nodes := status.NodesInRunOrder()

	if status.Log != "" {
		buf.WriteString(r.renderSchedulerLog(status.Log, len(nodes) > 0))
	}

	if len(nodes) > 0 {
		buf.WriteString("│\n")
	}

	for i, node := range nodes {
		buf.WriteString(r.renderStep(node, i == len(nodes)-1, "", 0))
	}

	buf.WriteString(r.renderSubRunNotice(status))
	buf.WriteString(r.renderFinalStatus(status))

	return buf.String()
}

// renderHeader renders the status header line with status text and timestamp.
func (r *Renderer) renderHeader(status *ir.DAGRunStatus) string {
	startTime := status.StartedAt
	if startTime == "" || startTime == "-" {
		startTime = time.Now().Format("2006-01-02 15:04:05")
	}
	return fmt.Sprintf("%s - %s", StatusText(status.Status), startTime)
}

// renderDAGLine renders the DAG name with total duration.
func (r *Renderer) renderDAGLine(dag *ir.DAG, status *ir.DAGRunStatus) string {
	duration := r.calculateDuration(status.StartedAt, status.FinishedAt, status.Status)
	if duration != "" {
		return fmt.Sprintf("dag: %s %s", dag.Name, r.gray("("+duration+")"))
	}
	return fmt.Sprintf("dag: %s", dag.Name)
}

// renderStep renders a single step with its commands and output content.
func (r *Renderer) renderStep(node *ir.Node, isLast bool, prefix string, depth int) string {
	var buf strings.Builder

	buf.WriteString(r.renderStepHeader(node, isLast, prefix))

	// A skipped build node still has a decision explaining why execution
	// did not begin.
	if isSkippedStatus(node.Status) {
		if node.Build != nil {
			cPrefix := childPrefix(prefix, isLast)
			buf.WriteString(r.renderBuild(node.Build, true, cPrefix))
		}
		if !isLast {
			buf.WriteString(prefix + TreePipe + "\n")
		}
		return buf.String()
	}

	buf.WriteString(r.renderStepContent(node, isLast, prefix, depth))

	if !isLast {
		buf.WriteString(prefix + TreePipe + "\n")
	}

	return buf.String()
}

// renderStepHeader renders the step name line with duration and status.
func (r *Renderer) renderStepHeader(node *ir.Node, isLast bool, prefix string) string {
	lineParts := []string{r.text(node.Step.Name)}

	if shouldShowDuration(node.Status) {
		if duration := r.calculateNodeDuration(node); duration != "" {
			lineParts = append(lineParts, r.gray("("+duration+")"))
		}
	}

	if label := r.getStatusLabel(node); label != "" {
		lineParts = append(lineParts, r.text(label))
	}

	if node.Repeated && node.DoneCount > 1 {
		lineParts = append(lineParts, r.gray("×"+strconv.Itoa(node.DoneCount)))
	}

	return prefix + branchChar(isLast) + strings.Join(lineParts, " ") + "\n"
}

// renderStepContent renders commands, outputs, sub-runs, and errors for a step.
func (r *Renderer) renderStepContent(node *ir.Node, isLast bool, prefix string, depth int) string {
	var buf strings.Builder
	cPrefix := childPrefix(prefix, isLast)

	hasOutput := r.hasOutput(node)
	hasError := node.Error != "" && node.Status == ir.NodeFailed
	hasSubRuns := len(node.SubRuns) > 0
	hasHumanTask := node.Status == ir.NodeWaiting && node.Step.HumanTask != nil
	interactionDetails := agentInteractionDetails(node)
	hasInteractions := len(interactionDetails) > 0
	hasBuild := node.Build != nil

	hasFollowingContent := hasOutput || hasError || hasSubRuns || hasHumanTask || hasInteractions || hasBuild
	wroteField := r.renderCommands(&buf, node, cPrefix, hasFollowingContent)

	if hasBuild {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderBuild(node.Build, !hasOutput && !hasError && !hasSubRuns && !hasHumanTask && !hasInteractions, cPrefix))
		wroteField = true
	}

	if hasHumanTask {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderHumanTask(node, !hasOutput && !hasError && !hasSubRuns && !hasInteractions, cPrefix))
		wroteField = true
	}

	if hasInteractions {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderDetails(interactionDetails, !hasOutput && !hasError && !hasSubRuns, cPrefix))
		wroteField = true
	}

	if hasOutput {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderOutputs(node, !hasError && !hasSubRuns, cPrefix))
		wroteField = true
	}

	if hasSubRuns {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderSubRuns(node.SubRuns, !hasError, cPrefix, depth))
		wroteField = true
	}

	if hasError {
		r.addFieldSpacing(&buf, wroteField, cPrefix)
		buf.WriteString(r.renderError(node.Error, cPrefix))
	}

	return buf.String()
}

func (r *Renderer) renderBuild(value *ir.BuildExecution, isLast bool, prefix string) string {
	line := fmt.Sprintf("build: %s (%s)", value.Decision, value.Reason)
	if value.Detail != "" {
		line += " - " + value.Detail
	}
	if !value.ProducerRun.Zero() {
		line += "; producer: " + value.ProducerRun.String()
	}
	return r.renderCommandLine(line, isLast, prefix)
}

// renderCommands renders step commands and returns true if any were written.
func (r *Renderer) renderCommands(buf *strings.Builder, node *ir.Node, cPrefix string, hasFollowingContent bool) bool {
	if len(node.Step.Commands) > 0 {
		for i, cmd := range node.Step.Commands {
			isLastCmd := i == len(node.Step.Commands)-1 && !hasFollowingContent
			buf.WriteString(r.renderCommandLine(cmd.String(), isLastCmd, cPrefix))
		}
		return true
	}

	// Handle legacy single command format
	if cmdStr := r.getLegacyCommand(node); cmdStr != "" {
		buf.WriteString(r.renderCommandLine(cmdStr, !hasFollowingContent, cPrefix))
		return true
	}

	return false
}

func (r *Renderer) renderHumanTask(node *ir.Node, isLastSection bool, prefix string) string {
	details := []string{
		"step id: " + node.Step.ID,
		"prompt: " + node.Step.HumanTask.Prompt,
	}
	if len(node.Step.HumanTask.Artifacts) > 0 {
		details = append(details, "artifacts: "+strings.Join(node.Step.HumanTask.Artifacts, ", "))
	}
	if len(node.Step.HumanTask.Form) > 0 {
		details = append(details, "form: "+string(node.Step.HumanTask.Form))
	}
	if pushBack := node.Step.HumanTask.PushBack; pushBack != nil {
		details = append(details, "push back: rewind to "+pushBack.RewindTo)
		if len(pushBack.Form) > 0 {
			details = append(details, "push-back form: "+string(pushBack.Form))
		}
	}
	if node.ApprovalIteration > 0 {
		details = append(details, "push-back iteration: "+strconv.Itoa(node.ApprovalIteration))
	}
	return r.renderDetails(details, isLastSection, prefix)
}

// agentInteractionDetails describes the agent requests a waiting step needs answered.
func agentInteractionDetails(node *ir.Node) []string {
	if node.Status != ir.NodeWaiting || node.AgentSession == nil {
		return nil
	}
	var details []string
	for _, interaction := range node.AgentSession.Interactions {
		if interaction.Status != ir.AgentInteractionPending {
			continue
		}
		switch interaction.Kind {
		case ir.AgentInteractionQuestion:
			for _, question := range interaction.Questions {
				details = append(details, "question: "+question.Question)
			}
		case ir.AgentInteractionPermission:
			detail := "permission: " + interaction.Permission
			if len(interaction.Patterns) > 0 {
				detail += " (" + strings.Join(interaction.Patterns, ", ") + ")"
			}
			details = append(details, detail)
		}
		if interaction.ExpiresAt != "" {
			details = append(details, "expires at: "+formatInteractionTime(interaction.ExpiresAt))
		}
	}
	return details
}

// formatInteractionTime shows an RFC 3339 interaction time in local time,
// like the run times in the header.
func formatInteractionTime(value string) string {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return stringutil.FormatTimeSeconds(t.Local())
}

// renderDetails renders one line per detail, splitting multi-line values.
func (r *Renderer) renderDetails(details []string, isLastSection bool, prefix string) string {
	var buf strings.Builder
	var lines []string
	for _, detail := range details {
		detail = strings.ReplaceAll(detail, "\r\n", "\n")
		detail = strings.ReplaceAll(detail, "\r", "\n")
		lines = append(lines, strings.Split(detail, "\n")...)
	}
	for i, line := range lines {
		isLast := isLastSection && i == len(lines)-1
		if len(line) != len([]rune(line)) {
			buf.WriteString(prefix + branchChar(isLast) + r.text(line) + "\n")
			continue
		}
		buf.WriteString(r.renderCommandLine(line, isLast, prefix))
	}
	return buf.String()
}

// addFieldSpacing adds vertical spacing between fields if needed.
func (r *Renderer) addFieldSpacing(buf *strings.Builder, wroteField bool, cPrefix string) {
	if wroteField {
		buf.WriteString(cPrefix + "│\n")
	}
}

// isSkippedStatus returns true for statuses that should not show details.
func isSkippedStatus(status ir.NodeStatus) bool {
	return status == ir.NodeSkipped || status == ir.NodeAborted || status == ir.NodeNotStarted
}

// shouldShowDuration returns true for statuses that should display duration.
func shouldShowDuration(status ir.NodeStatus) bool {
	return status == ir.NodeSucceeded || status == ir.NodeFailed ||
		status == ir.NodeRunning || status == ir.NodeRetrying ||
		status == ir.NodePartiallySucceeded
}

// getStatusLabel returns a text label for the node status, what a running node
// waits for, and its hold.
func (r *Renderer) getStatusLabel(node *ir.Node) string {
	var labels []string
	if node.Status != ir.NodeNotStarted {
		labels = append(labels, node.Status.String())
	}
	// A run whose process ended during the wait can leave the record behind.
	if wait := node.WaitingFor; wait != nil && node.Status == ir.NodeRunning {
		labels = append(labels, "waiting for "+wait.Name()+": "+wait.Reason)
	}
	if node.Hold != nil && node.Status != ir.NodeOnHold {
		labels = append(labels, "hold set")
	}
	if len(labels) == 0 {
		return ""
	}
	label := strings.Join(labels, ", ")
	if node.Hold != nil && node.Hold.By != "" {
		label += " by " + node.Hold.By
	}
	return "[" + label + "]"
}

// hasOutput checks if the node has any stdout or stderr content.
func (r *Renderer) hasOutput(node *ir.Node) bool {
	if !r.config.ShowStdout && !r.config.ShowStderr {
		return false
	}
	if r.config.ShowStdout && node.Stdout != "" {
		lines, _, _ := ReadLogFileTail(node.Stdout, 1)
		if len(lines) > 0 {
			return true
		}
	}
	if r.config.ShowStderr && node.Stderr != "" {
		lines, _, _ := ReadLogFileTail(node.Stderr, 1)
		if len(lines) > 0 {
			return true
		}
	}
	return false
}

// renderCommandLine renders a single command line with optional wrapping.
func (r *Renderer) renderCommandLine(cmdStr string, isLast bool, prefix string) string {
	branch := branchChar(isLast)

	if r.config.MaxWidth > 0 {
		prefixLen := len(prefix) + len(branch)
		maxContentWidth := r.config.MaxWidth - prefixLen
		if maxContentWidth > 20 && len(cmdStr) > maxContentWidth {
			return r.renderWrappedLine(cmdStr, branch, isLast, prefix)
		}
	}

	return prefix + branch + r.text(cmdStr) + "\n"
}

// renderWrappedLine renders a line with word wrapping.
func (r *Renderer) renderWrappedLine(text string, branch string, isLast bool, prefix string) string {
	var buf strings.Builder

	maxContentWidth := max(r.config.MaxWidth-len(prefix)-len(branch), 20)
	contPrefix := childPrefix(prefix, isLast)
	lines := wrapText(text, maxContentWidth)

	for i, line := range lines {
		if i == 0 {
			buf.WriteString(prefix + branch + r.text(line) + "\n")
		} else {
			buf.WriteString(contPrefix + "  " + r.text(line) + "\n")
		}
	}

	return buf.String()
}

// wrapText wraps text at word boundaries to fit within maxWidth.
func wrapText(text string, maxWidth int) []string {
	if len(text) <= maxWidth {
		return []string{text}
	}

	var lines []string
	words := strings.Fields(text)
	var currentLine strings.Builder

	for _, word := range words {
		if len(word) > maxWidth {
			if currentLine.Len() > 0 {
				lines = append(lines, currentLine.String())
				currentLine.Reset()
			}
			for len(word) > maxWidth {
				// Never split a UTF-8 codepoint; if the first rune alone
				// exceeds maxWidth, emit it whole.
				cut := maxWidth
				for cut > 0 && !utf8.RuneStart(word[cut]) {
					cut--
				}
				if cut == 0 {
					_, cut = utf8.DecodeRuneInString(word)
				}
				lines = append(lines, word[:cut])
				word = word[cut:]
			}
			if len(word) > 0 {
				currentLine.WriteString(word)
			}
			continue
		}

		if currentLine.Len() == 0 {
			currentLine.WriteString(word)
		} else if currentLine.Len()+1+len(word) <= maxWidth {
			currentLine.WriteString(" ")
			currentLine.WriteString(word)
		} else {
			lines = append(lines, currentLine.String())
			currentLine.Reset()
			currentLine.WriteString(word)
		}
	}

	if currentLine.Len() > 0 {
		lines = append(lines, currentLine.String())
	}

	return lines
}

// getLegacyCommand extracts command string from legacy step format.
func (r *Renderer) getLegacyCommand(node *ir.Node) string {
	if node.Step.CmdWithArgs != "" {
		return node.Step.CmdWithArgs
	}
	if node.Step.Command != "" {
		cmd := node.Step.Command
		if len(node.Step.Args) > 0 {
			cmd += " " + strings.Join(node.Step.Args, " ")
		}
		return cmd
	}
	return ""
}

// renderOutputs renders stdout and stderr for a node.
func (r *Renderer) renderOutputs(node *ir.Node, isLast bool, prefix string) string {
	var buf strings.Builder

	hasStdoutContent := r.config.ShowStdout && r.hasLogContent(node.Stdout)
	hasStderrContent := r.config.ShowStderr && r.hasLogContent(node.Stderr)

	if hasStdoutContent {
		buf.WriteString(r.renderOutput("stdout", node.Stdout, isLast && !hasStderrContent, prefix))
	}
	if hasStderrContent {
		buf.WriteString(r.renderOutput("stderr", node.Stderr, isLast, prefix))
	}

	return buf.String()
}

// hasLogContent checks if a log file has any content.
func (r *Renderer) hasLogContent(path string) bool {
	if path == "" {
		return false
	}
	lines, _, _ := ReadLogFileTail(path, 1)
	return len(lines) > 0
}

// renderOutput renders a single output stream (stdout or stderr) with content.
func (r *Renderer) renderOutput(label string, filePath string, isLast bool, prefix string) string {
	lines, truncated, err := ReadLogFileTail(filePath, r.config.MaxOutputLines)
	if err != nil || len(lines) == 0 {
		return ""
	}

	var buf strings.Builder
	branch := branchChar(isLast)
	contPrefix := childPrefix(prefix, isLast)
	maxContentWidth := max(r.config.MaxWidth-len(contPrefix)-2, 20)

	buf.WriteString(prefix + branch + r.text(label+": ") + r.gray(filePath) + "\n")

	if truncated > 0 {
		buf.WriteString(contPrefix + "  " + r.gray(fmt.Sprintf("... (%d more lines)", truncated)) + "\n")
	}

	for _, line := range lines {
		r.writeContentLine(&buf, line, contPrefix, maxContentWidth)
	}

	return buf.String()
}

// writeContentLine writes a content line with optional wrapping.
func (r *Renderer) writeContentLine(buf *strings.Builder, line string, contPrefix string, maxWidth int) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}

	if len(trimmed) > maxWidth {
		for _, wl := range wrapText(trimmed, maxWidth) {
			buf.WriteString(contPrefix + "  " + r.text(wl) + "\n")
		}
	} else {
		buf.WriteString(contPrefix + "  " + r.text(trimmed) + "\n")
	}
}

// renderSubRuns renders references to sub-DAG runs. When a SubRunResolver is
// configured, a resolved run's line also names the sub-DAG and its status, and
// its steps render as a nested tree under that line. Failed sub-runs are
// expanded ahead of the others; sub-runs over a limit keep the reference line
// and are reported by renderSubRunNotice.
func (r *Renderer) renderSubRuns(subRuns []ir.SubDAGRun, isLastSection bool, prefix string, depth int) string {
	var buf strings.Builder

	statuses := r.resolveSubRuns(subRuns, depth)
	expand := r.chooseSubRunsToExpand(statuses)

	for i, sub := range subRuns {
		isLastItem := i == len(subRuns)-1 && isLastSection
		subInfo := fmt.Sprintf("subdag: %s", sub.DAGRunID)
		if sub.Params != "" {
			subInfo += fmt.Sprintf(" [%s]", sub.Params)
		}
		if status := statuses[i]; status != nil {
			subInfo += " " + subRunStatusSuffix(sub, status)
		}
		buf.WriteString(prefix + branchChar(isLastItem) + r.text(subInfo) + "\n")

		if !expand[i] {
			continue
		}
		subPrefix := childPrefix(prefix, isLastItem)
		nodes := statuses[i].NodesInRunOrder()
		for j, subNode := range nodes {
			buf.WriteString(r.renderStep(subNode, j == len(nodes)-1, subPrefix, depth+1))
		}
	}

	return buf.String()
}

// resolveSubRuns loads the status of each sub-run, honoring the depth and
// lookup limits. An entry is nil when expansion is disabled or the status was
// not loaded.
func (r *Renderer) resolveSubRuns(subRuns []ir.SubDAGRun, depth int) []*ir.DAGRunStatus {
	statuses := make([]*ir.DAGRunStatus, len(subRuns))
	if r.config.SubRunResolver == nil || r.config.MaxSubRunDepth <= 0 {
		return statuses
	}
	if depth+1 > r.config.MaxSubRunDepth {
		r.subRuns.tooDeep += len(subRuns)
		return statuses
	}
	for i, sub := range subRuns {
		if r.subRuns.lookups >= maxSubRunLookups {
			r.subRuns.unresolved += len(subRuns) - i
			break
		}
		r.subRuns.lookups++
		status, err := r.config.SubRunResolver(sub)
		if err != nil || status == nil {
			r.subRuns.unresolved++
			continue
		}
		statuses[i] = status
	}
	return statuses
}

// chooseSubRunsToExpand reports which resolved sub-runs render as a tree.
// Failed and other sub-runs draw on separate budgets.
func (r *Renderer) chooseSubRunsToExpand(statuses []*ir.DAGRunStatus) []bool {
	expand := make([]bool, len(statuses))
	for i, status := range statuses {
		switch {
		case status == nil:
		case subRunFailed(status.Status):
			if r.subRuns.failedExpanded < maxExpandedFailedSubRuns {
				r.subRuns.failedExpanded++
				expand[i] = true
			} else {
				r.subRuns.failedSkipped++
			}
		default:
			if r.subRuns.otherExpanded < maxExpandedSubRuns {
				r.subRuns.otherExpanded++
				expand[i] = true
			} else {
				r.subRuns.otherSkipped++
			}
		}
	}
	return expand
}

// subRunFailed reports whether a sub-run ended with a failure worth showing
// first. A partially succeeded run counts, since some of its steps failed.
func subRunFailed(status ir.Status) bool {
	return status == ir.Failed || status == ir.Aborted || status == ir.Rejected || status == ir.PartiallySucceeded
}

// subRunStatusSuffix returns the "(name: status)" suffix of a resolved
// sub-run's reference line.
func subRunStatusSuffix(sub ir.SubDAGRun, status *ir.DAGRunStatus) string {
	name := status.Name
	if name == "" {
		name = sub.DAGName
	}
	if name == "" {
		return fmt.Sprintf("(%s)", status.Status)
	}
	return fmt.Sprintf("(%s: %s)", name, status.Status)
}

// renderSubRunNotice reports the sub-runs that were not expanded and how to
// inspect one. It returns an empty string when every sub-run was expanded.
func (r *Renderer) renderSubRunNotice(status *ir.DAGRunStatus) string {
	var parts []string
	add := func(count int, format string, args ...any) {
		if count > 0 {
			parts = append(parts, fmt.Sprintf("%d ", count)+fmt.Sprintf(format, args...))
		}
	}
	add(r.subRuns.failedSkipped, "failed")
	add(r.subRuns.otherSkipped, "not failed")
	add(r.subRuns.unresolved, "not loaded")
	add(r.subRuns.tooDeep, "below depth %d", r.config.MaxSubRunDepth)
	if len(parts) == 0 {
		return ""
	}

	name, runID := status.Name, status.DAGRunID
	if name == "" {
		name = "<dag>"
	}
	if runID == "" {
		runID = "<run-id>"
	}
	return fmt.Sprintf(
		"\nSub-runs not expanded: %s\nInspect one: dagu status %s --run-id %s --sub-run-id <sub-run-id>\n",
		strings.Join(parts, ", "), name, runID,
	)
}

// renderError renders an error message with wrapping.
func (r *Renderer) renderError(errMsg string, prefix string) string {
	errStr := "error: " + cleanErrorMessage(errMsg)
	maxWidth := max(r.config.MaxWidth-len(prefix)-len(TreeLastBranch), 20)

	if len(errStr) <= maxWidth {
		return prefix + TreeLastBranch + r.text(errStr) + "\n"
	}

	var buf strings.Builder
	for i, line := range wrapText(errStr, maxWidth) {
		if i == 0 {
			buf.WriteString(prefix + TreeLastBranch + r.text(line) + "\n")
		} else {
			buf.WriteString(prefix + "    " + r.text(line) + "\n")
		}
	}
	return buf.String()
}

// cleanErrorMessage removes the "recent stderr (tail):" section from error messages.
func cleanErrorMessage(errMsg string) string {
	const stderrMarker = "recent stderr (tail):"
	if before, _, ok := strings.Cut(errMsg, "\n"+stderrMarker); ok {
		return strings.TrimSpace(before)
	}
	if before, _, ok := strings.Cut(errMsg, stderrMarker); ok {
		return strings.TrimSpace(before)
	}
	return errMsg
}

// renderFinalStatus renders the final result line at the bottom of the tree.
func (r *Renderer) renderFinalStatus(status *ir.DAGRunStatus) string {
	label := "Result"
	if status.Status == ir.Running {
		label = "Status"
	}
	result := fmt.Sprintf("\n%s: %s\n", label, StatusText(status.Status))
	if status.Error != "" {
		result += "Error: " + r.text(status.Error) + "\n"
	}
	return result
}

// renderSchedulerLog renders the DAG-level scheduler log path.
func (r *Renderer) renderSchedulerLog(logPath string, hasSteps bool) string {
	return branchChar(!hasSteps) + r.text("log: ") + r.gray(logPath) + "\n"
}

// calculateDuration calculates the duration string between start and finish times.
func (r *Renderer) calculateDuration(startedAt, finishedAt string, status ir.Status) string {
	if startedAt == "" || startedAt == "-" {
		return ""
	}

	start, err := stringutil.ParseTime(startedAt)
	if err != nil {
		return ""
	}

	var end time.Time
	if finishedAt != "" && finishedAt != "-" {
		end, err = stringutil.ParseTime(finishedAt)
		if err != nil {
			end = time.Now()
		}
	} else if status == ir.Running {
		end = time.Now()
	} else {
		return ""
	}

	return stringutil.FormatDuration(end.Sub(start))
}

// calculateNodeDuration calculates duration for a specific node.
func (r *Renderer) calculateNodeDuration(node *ir.Node) string {
	nodeStatus := nodeStatusToStatus(node.Status)
	return r.calculateDuration(node.StartedAt, node.FinishedAt, nodeStatus)
}

// nodeStatusToStatus converts NodeStatus to Status for duration calculation.
func nodeStatusToStatus(ns ir.NodeStatus) ir.Status {
	switch ns {
	case ir.NodeRunning:
		return ir.Running
	case ir.NodeRetrying:
		return ir.Running
	case ir.NodeSucceeded:
		return ir.Succeeded
	case ir.NodeFailed:
		return ir.Failed
	case ir.NodeAborted:
		return ir.Aborted
	case ir.NodePartiallySucceeded:
		return ir.PartiallySucceeded
	case ir.NodeWaiting, ir.NodeOnHold:
		return ir.Waiting
	case ir.NodeRejected:
		return ir.Rejected
	case ir.NodeNotStarted, ir.NodeSkipped:
		return ir.NotStarted
	default:
		return ir.NotStarted
	}
}
