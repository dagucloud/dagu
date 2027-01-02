// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/build"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// MaxPushBackInputsSize is the largest JSON encoding of the inputs one
// push-back may record. Rewound steps receive the inputs as environment
// variables, and a single variable is limited to 32,767 characters on Windows
// and 128 KiB on Linux.
const MaxPushBackInputsSize = 16 << 10

// ValidatePushBackInputsSize reports an error when inputs exceed
// MaxPushBackInputsSize.
func ValidatePushBackInputsSize(inputs map[string]string) error {
	if len(inputs) == 0 {
		return nil
	}
	data, err := json.Marshal(inputs)
	if err != nil {
		return fmt.Errorf("encode push-back inputs: %w", err)
	}
	if len(data) > MaxPushBackInputsSize {
		return fmt.Errorf("push-back inputs exceed the maximum size of %d bytes", MaxPushBackInputsSize)
	}
	return nil
}

// FilterPushBackInputs returns only declared push-back inputs. If no allowlist
// is provided, the stored inputs are preserved as-is.
func FilterPushBackInputs(allowed []string, inputs map[string]string) map[string]string {
	if len(inputs) == 0 {
		return nil
	}
	if len(allowed) == 0 {
		return maps.Clone(inputs)
	}

	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}

	filtered := make(map[string]string)
	for key, value := range inputs {
		if _, ok := allowedSet[key]; ok {
			filtered[key] = value
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// NormalizePushBackHistory returns the history a step with the given input
// allowlist observes, seeded from legacy state when only the latest
// iteration/input pair is available. Human-task feedback is never filtered.
func NormalizePushBackHistory(
	allowed []string,
	iteration int,
	latestInputs map[string]string,
	history []ir.PushBackEntry,
) []ir.PushBackEntry {
	return normalizePushBackHistory(allowed, iteration, latestInputs, history, func(entry ir.PushBackEntry) bool {
		return entry.HumanTask
	})
}

// normalizePushBackHistory seeds legacy history and filters every entry that
// keep does not exempt.
func normalizePushBackHistory(
	allowed []string,
	iteration int,
	latestInputs map[string]string,
	history []ir.PushBackEntry,
	keep func(ir.PushBackEntry) bool,
) []ir.PushBackEntry {
	normalized := ClonePushBackHistory(history)
	if len(normalized) == 0 && iteration > 0 {
		normalized = append(normalized, ir.PushBackEntry{
			Iteration: iteration,
			Inputs:    FilterPushBackInputs(allowed, latestInputs),
		})
	}
	for i := range normalized {
		if keep(normalized[i]) {
			continue
		}
		normalized[i].Inputs = FilterPushBackInputs(allowed, normalized[i].Inputs)
	}
	return normalized
}

// VisiblePushBackInputs returns the latest push-back inputs a step with the
// given input allowlist receives as environment variables. Feedback from a
// human task is never filtered because it holds only declared feedback
// properties.
func VisiblePushBackInputs(allowed []string, latest map[string]string, history []ir.PushBackEntry) map[string]string {
	if n := len(history); n > 0 && history[n-1].HumanTask {
		return maps.Clone(latest)
	}
	return FilterPushBackInputs(allowed, latest)
}

// ClonePushBackHistory returns a deep copy of push-back history entries.
func ClonePushBackHistory(src []ir.PushBackEntry) []ir.PushBackEntry {
	if len(src) == 0 {
		return nil
	}

	dst := make([]ir.PushBackEntry, len(src))
	for i, entry := range src {
		dst[i] = ir.PushBackEntry{
			Iteration: entry.Iteration,
			By:        entry.By,
			ByID:      entry.ByID,
			At:        entry.At,
			Inputs:    maps.Clone(entry.Inputs),
			Step:      entry.Step,
			HumanTask: entry.HumanTask,
		}
	}
	return dst
}

// PushBack describes one push-back of a waiting manual step.
type PushBack struct {
	// TargetName is the step that runs again first.
	TargetName string
	// DeclaredInputs names the inputs that the step declares. They alone become
	// environment variables. When it is empty, the history keeps every input;
	// otherwise, it keeps the declared ones.
	DeclaredInputs []string
	// Inputs holds the reviewer feedback.
	Inputs map[string]string
	// By, ByID, and At identify who pushed the step back and when.
	By   string
	ByID string
	At   string
}

// ApplyPushBack resets the target step and every step that depends on it,
// directly or transitively, for another execution. Each reset step records the
// push-back iteration, the declared inputs, the source step's push-back history, and
// its own previous stdout and child runs, which new ones replace. The new
// iteration exceeds the iteration of the source and of every reset step and its
// child runs, and is returned.
func ApplyPushBack(status *ir.DAGRunStatus, source *ir.Node, pb PushBack) (int, error) {
	rewound := rewoundNodes(status.Nodes, pb.TargetName)
	if len(rewound) == 0 {
		return 0, fmt.Errorf("push-back target step %s does not exist", pb.TargetName)
	}
	iteration := source.ApprovalIteration
	for _, node := range rewound {
		iteration = max(iteration, node.ApprovalIteration)
		if node.ReplacedSubRuns != nil {
			iteration = max(iteration, node.ReplacedSubRuns.Iteration)
		}
	}
	iteration++
	feedback := FilterPushBackInputs(pb.DeclaredInputs, pb.Inputs)
	var variables map[string]string
	if len(pb.DeclaredInputs) > 0 {
		variables = feedback
	}
	history := append(
		// Entries that name their step were scoped when that step recorded
		// them; only legacy entries take the new source's allowlist.
		normalizePushBackHistory(pb.DeclaredInputs, source.ApprovalIteration, source.PushBackInputs, source.PushBackHistory,
			func(entry ir.PushBackEntry) bool { return entry.Step != "" }),
		ir.PushBackEntry{
			Iteration: iteration,
			By:        pb.By,
			ByID:      pb.ByID,
			At:        pb.At,
			Inputs:    maps.Clone(feedback),
			Step:      source.Step.Name,
			HumanTask: source.Step.HumanTask != nil,
		},
	)

	for _, node := range rewound {
		previousStdout := node.PushBackPreviousStdout
		// A step that was reset and did not run again keeps its last stdout. Its
		// own path tells nothing: a run on a worker has one for every step.
		if node.Stdout != "" && hasStarted(node) {
			previousStdout = node.Stdout
		}
		earlierSubRuns := slices.Concat(node.EarlierSubRuns(), node.SubRuns)
		resetNode(node)
		node.ApprovalIteration = iteration
		node.PushBackInputs = maps.Clone(variables)
		node.PushBackHistory = ClonePushBackHistory(history)
		node.PushBackPreviousStdout = previousStdout
		node.ReplacedSubRuns = &ir.ReplacedSubRuns{Iteration: iteration, SubRuns: earlierSubRuns}
	}
	return iteration, nil
}

// rewoundNodes returns the steps that a push-back to stepName resets, or none when
// that step does not exist.
func rewoundNodes(nodes []*ir.Node, stepName string) []*ir.Node {
	target := nodeByStepName(nodes, stepName)
	if target == nil {
		return nil
	}
	return append([]*ir.Node{target}, dependentNodes(nodes, stepName)...)
}

// hasStarted reports whether node has run since it was last reset.
func hasStarted(node *ir.Node) bool {
	return node.StartedAt != "" && node.StartedAt != "-"
}

// ReopenBlocked resets the steps after stepName that its end kept from running,
// so that they follow when it runs again.
func ReopenBlocked(status *ir.DAGRunStatus, stepName string) {
	for _, node := range dependentNodes(status.Nodes, stepName) {
		if node.Status == ir.NodeAborted {
			resetNode(node)
		}
	}
}

// resetNode resets node for another execution. The run still spent what it spent
// on models, a person still has to release a held step, and the latest feedback
// still applies.
func resetNode(node *ir.Node) {
	previous := *node
	*node = *ir.NewNodeFromStep(node.Step)
	node.ModelUsage, node.Hold = previous.ModelUsage, previous.Hold
	node.ApprovalIteration = previous.ApprovalIteration
	node.PushBackInputs, node.PushBackHistory = previous.PushBackInputs, previous.PushBackHistory
	node.PushBackPreviousStdout = previous.PushBackPreviousStdout
	node.ReplacedSubRuns = previous.ReplacedSubRuns
}

// RevertPushBack restores in latest every step that differs between original,
// the status before a push-back, and applied, the status the push-back
// produced. It fails without changing latest when any of those steps changed
// after the push-back.
func RevertPushBack(latest, original, applied *ir.DAGRunStatus) error {
	if latest == nil || original == nil || applied == nil {
		return errors.New("push-back rollback status is nil")
	}
	type change struct {
		latest   *ir.Node
		original *ir.Node
	}
	var changes []change
	for _, originalNode := range original.Nodes {
		if originalNode == nil {
			continue
		}
		appliedNode := nodeByStepName(applied.Nodes, originalNode.Step.Name)
		if appliedNode == nil {
			return fmt.Errorf("pushed-back step %s is missing", originalNode.Step.Name)
		}
		if sameNode(originalNode, appliedNode) {
			continue
		}
		latestNode := nodeByStepName(latest.Nodes, originalNode.Step.Name)
		if latestNode == nil || !sameNode(latestNode, appliedNode) {
			return fmt.Errorf("step %s changed after push-back", originalNode.Step.Name)
		}
		changes = append(changes, change{latest: latestNode, original: originalNode})
	}
	for _, c := range changes {
		*c.latest = *c.original
	}
	return nil
}

// sameNode reports whether a and b are stored alike. Two reads of one stored
// node hold different maps of output variables, which reflect.DeepEqual tells
// apart.
func sameNode(a, b *ir.Node) bool {
	storedA, errA := json.Marshal(a)
	storedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(storedA, storedB)
}

func nodeByStepName(nodes []*ir.Node, name string) *ir.Node {
	for _, node := range nodes {
		if node != nil && node.Step.Name == name {
			return node
		}
	}
	return nil
}

// dependentNodes returns the steps that depend on stepName directly or
// transitively, excluding stepName itself.
func dependentNodes(nodes []*ir.Node, stepName string) []*ir.Node {
	dependencies := stepDependencies(nodes)
	dependents := map[string]bool{stepName: true}
	for changed := true; changed; {
		changed = false
		for _, node := range nodes {
			if node == nil || dependents[node.Step.Name] {
				continue
			}
			for _, dep := range dependencies[node.Step.Name] {
				if dependents[dep] {
					dependents[node.Step.Name] = true
					changed = true
					break
				}
			}
		}
	}

	var result []*ir.Node
	for _, node := range nodes {
		if node != nil && node.Step.Name != stepName && dependents[node.Step.Name] {
			result = append(result, node)
		}
	}
	return result
}

// stepDependencies returns each step's declared and inferred dependencies plus
// the build producers whose output paths it consumes, since build steps link
// through declared paths without declaring depends. Stored steps carry the
// paths the run resolved.
func stepDependencies(nodes []*ir.Node) map[string][]string {
	dependencies := make(map[string][]string, len(nodes))
	hasInputs := false
	for _, node := range nodes {
		if node == nil {
			continue
		}
		dependencies[node.Step.Name] = node.Step.AllDepends()
		hasInputs = hasInputs || len(node.Step.Inputs) > 0
	}
	if !hasInputs {
		return dependencies
	}

	pathKeys := build.NewPathKeyResolver()
	producers := make(map[string]string)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		for _, output := range node.Step.Outputs {
			if output.Path != "" {
				producers[pathKeys.ComparisonKey(output.Path)] = node.Step.Name
			}
		}
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		for _, input := range node.Step.Inputs {
			producer, ok := producers[pathKeys.ComparisonKey(input.Path)]
			if ok && producer != node.Step.Name {
				dependencies[node.Step.Name] = append(slices.Clone(dependencies[node.Step.Name]), producer)
			}
		}
	}
	return dependencies
}
