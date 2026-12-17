// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"slices"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

// AgentRunKeys returns the keys of an agent.run step that need a capability
// of the provider (Spec 091 "Capabilities"), in the order of that table:
// takes holds those whose capability provider has, and lacks the others.
// output_schema is a key of the step, and the others are keys of its with.
func AgentRunKeys(provider agentcli.Provider) (takes, lacks []string) {
	driver := provider.Driver()
	for _, need := range agentRunNeedTable {
		if need.has(provider, driver) {
			takes = append(takes, need.key)
		} else {
			lacks = append(lacks, need.key)
		}
	}
	return takes, lacks
}

// BuiltinToolNames returns the names of the category builtin of an agent.run
// step (Spec 090 "The builtin category"), in the order read, write, edit,
// search, shell.
func BuiltinToolNames() []string {
	return slices.Clone(builtinToolKeys)
}
