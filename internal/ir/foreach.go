// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"encoding/json"
	"fmt"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
)

// ForeachConfig contains the configuration for inline item-body iteration.
type ForeachConfig struct {
	// Items is the static list of items to iterate.
	Items []any `json:"items,omitempty"`

	// ItemsExpr is a value-resolved expression that must produce a JSON array.
	ItemsExpr string `json:"itemsExpr,omitempty"`

	// As is the item alias exposed under the foreach namespace.
	As string `json:"as,omitempty"`

	// Key is an optional item key expression.
	Key string `json:"key,omitempty"`

	// MaxConcurrent is the maximum number of item bodies running at once.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`

	// Steps is the item body graph.
	Steps []Step `json:"steps,omitempty"`

	// Collect maps output names to value-resolved expressions.
	Collect map[string]string `json:"collect,omitempty"`
}

// UnmarshalJSON keeps every digit of an integer in items that a float64 cannot
// hold exactly, so a retry that reads the stored DAG expands the same items.
func (f *ForeachConfig) UnmarshalJSON(data []byte) error {
	type alias ForeachConfig
	aux := &struct {
		*alias
		Items json.RawMessage `json:"items"`
	}{
		alias: (*alias)(f),
	}
	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}
	if aux.Items == nil {
		return nil
	}
	items, err := cmnvalue.DecodeJSONArray(aux.Items)
	if err != nil {
		return fmt.Errorf("failed to decode foreach items: %w", err)
	}
	f.Items = items
	return nil
}

// ForeachItems lists the items a foreach step expanded to. It is recorded
// before any item body runs, so a reader knows the total ahead of the results.
type ForeachItems struct {
	Total int              `json:"total"`
	Items []ForeachItemRef `json:"items"`
}

// ForeachItemRef identifies one expanded item.
type ForeachItemRef struct {
	Index int    `json:"index"`
	Key   string `json:"key"`
}

// ForeachItemStatus records the body run of one foreach item. It is kept
// beside the item's body logs, outside the run status, so that a foreach over
// many items does not grow every status snapshot.
type ForeachItemStatus struct {
	Index      int                     `json:"index"`
	Key        string                  `json:"key"`
	Status     NodeStatus              `json:"status"`
	Error      string                  `json:"error,omitempty"`
	StartedAt  string                  `json:"startedAt,omitempty"`
	FinishedAt string                  `json:"finishedAt,omitempty"`
	Steps      []ForeachBodyStepStatus `json:"steps"`
}

// ForeachBodyStepStatus records one body step of a foreach item. Stdout and
// Stderr are file names relative to the item's directory.
type ForeachBodyStepStatus struct {
	Name       string     `json:"name"`
	ID         string     `json:"id,omitempty"`
	Status     NodeStatus `json:"status"`
	Error      string     `json:"error,omitempty"`
	StartedAt  string     `json:"startedAt,omitempty"`
	FinishedAt string     `json:"finishedAt,omitempty"`
	RetryCount int        `json:"retryCount,omitempty"`
	Stdout     string     `json:"stdout,omitempty"`
	Stderr     string     `json:"stderr,omitempty"`
	// AgentSession is the step's agent session, such as the operations of a
	// browser step, kept as a node of the run status keeps it.
	AgentSession *AgentSession `json:"agentSession,omitempty"`
	// ModelUsage is what the step's calls to models used.
	ModelUsage *StepModelUsage `json:"modelUsage,omitempty"`
	// Foreach marks a body step that is itself a foreach, whose items live
	// in a nested directory.
	Foreach bool `json:"foreach,omitempty"`
}
