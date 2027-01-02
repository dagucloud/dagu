// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"cmp"
	"slices"
)

// ModelUsage is what calls to one model used: how many there were, their
// tokens, and the cost the provider reported for them.
type ModelUsage struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Calls    int64  `json:"calls"`
	// InputTokens counts the prompts, CachedInputTokens and
	// CacheWriteTokens included. OutputTokens counts the completions,
	// ReasoningTokens included.
	InputTokens       int64 `json:"inputTokens,omitempty"`
	CachedInputTokens int64 `json:"cachedInputTokens,omitempty"`
	CacheWriteTokens  int64 `json:"cacheWriteTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens,omitempty"`
	ReasoningTokens   int64 `json:"reasoningTokens,omitempty"`
	// Cost sums what the provider reported CostReportedCalls of the calls
	// cost, in US dollars. A call whose cost went unreported adds nothing,
	// so Cost is the whole cost only when CostReportedCalls equals Calls.
	Cost              float64 `json:"cost,omitempty"`
	CostReportedCalls int64   `json:"costReportedCalls,omitempty"`
}

// Add adds other's calls, tokens, and cost to u.
func (u *ModelUsage) Add(other ModelUsage) {
	u.Calls += other.Calls
	u.InputTokens += other.InputTokens
	u.CachedInputTokens += other.CachedInputTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.Cost += other.Cost
	u.CostReportedCalls += other.CostReportedCalls
}

// StepModelUsage is what a step's calls to models used, over every attempt
// of the step in its run.
type StepModelUsage struct {
	// Models is the usage of each model the step called itself.
	Models []ModelUsage `json:"models,omitempty"`
	// Reported is usage the step read from tools that call models
	// themselves, such as a coding agent's session: each source's latest
	// total, which replaces the one before.
	Reported []ReportedModelUsage `json:"reported,omitempty"`
	// NotReported names a tool the step ran whose model usage could not be
	// read, such as a coding agent's command line.
	NotReported string `json:"notReported,omitempty"`
}

// ReportedModelUsage is one source's latest total of model usage.
type ReportedModelUsage struct {
	Source string       `json:"source"`
	Models []ModelUsage `json:"models"`
}

// Total returns what the step used by model: its own calls and every
// source's total.
func (u *StepModelUsage) Total() []ModelUsage {
	if u == nil {
		return nil
	}
	total := MergeModelUsage(nil, u.Models...)
	for _, reported := range u.Reported {
		total = MergeModelUsage(total, reported.Models...)
	}
	return total
}

// CloneStepModelUsage returns a copy of usage that shares nothing with it.
func CloneStepModelUsage(usage *StepModelUsage) *StepModelUsage {
	if usage == nil {
		return nil
	}
	clone := &StepModelUsage{Models: slices.Clone(usage.Models), NotReported: usage.NotReported}
	for _, reported := range usage.Reported {
		clone.Reported = append(clone.Reported, ReportedModelUsage{Source: reported.Source, Models: slices.Clone(reported.Models)})
	}
	return clone
}

// MergeModelUsage adds usage to into, one entry per provider and model, and
// returns the entries ordered by provider and model.
func MergeModelUsage(into []ModelUsage, usage ...ModelUsage) []ModelUsage {
	for _, entry := range usage {
		i := slices.IndexFunc(into, func(existing ModelUsage) bool {
			return existing.Provider == entry.Provider && existing.Model == entry.Model
		})
		if i < 0 {
			into = append(into, entry)
			continue
		}
		into[i].Add(entry)
	}
	slices.SortFunc(into, func(a, b ModelUsage) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model))
	})
	return into
}

// MoreTokensFirst orders a before b when a used more input and output
// tokens, so sorting usage with it puts the most used models first.
func MoreTokensFirst(a, b ModelUsage) int {
	return cmp.Compare(b.InputTokens+b.OutputTokens, a.InputTokens+a.OutputTokens)
}

// ModelUsageTotal sums what every step of the run, its handlers included,
// used, by model. It is nil when no step reports any usage.
func (st *DAGRunStatus) ModelUsageTotal() []ModelUsage {
	var total []ModelUsage
	for _, node := range st.NodesInRunOrder() {
		if node != nil {
			total = MergeModelUsage(total, node.ModelUsage.Total()...)
		}
	}
	return total
}

// ModelUsageNotReported names a tool that a step of the run, its handlers
// included, ran and whose model usage could not be read, so that
// ModelUsageTotal leaves out what it used. It is empty when there is none.
func (st *DAGRunStatus) ModelUsageNotReported() string {
	for _, node := range st.NodesInRunOrder() {
		if node != nil && node.ModelUsage != nil && node.ModelUsage.NotReported != "" {
			return node.ModelUsage.NotReported
		}
	}
	return ""
}
