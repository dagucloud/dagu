// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// SignInUse is an agent CLI that attempts of a harness.run step run on a
// sign-in that a person makes for it.
type SignInUse struct {
	CLI *CLI
	// Attempts are the indexes of those attempts, in order: 0 for the step
	// itself, and i for its ith fallback.
	Attempts []int
}

// OwnSignIns returns the built-in CLIs, once each and in the order of the
// attempts, that the attempts of step, a harness.run step, run on the
// sign-in that Dagu keeps for them, unless the variables of the step give
// the CLI a credential of its own, as Sandbox.CredentialVars tells (Spec
// 117, "Agents"). Such an attempt runs a CLI that a person can sign in,
// uses no model connection, and sets no option that changes the provider,
// base URL, credential, or server of the CLI. defs, dagLLM, and inherit
// are those of ModelConnections.
func OwnSignIns(step ir.Step, defs ir.HarnessDefinitions, dagLLM *ir.LLMConfig, inherit bool) []SignInUse {
	if step.ExecutorConfig.Type != "harness" {
		return nil
	}
	connected := make(map[int]bool)
	for _, use := range ModelConnections(step, defs, dagLLM, inherit) {
		connected[use.Attempt] = true
	}
	var uses []SignInUse
	for i, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
		provider, _ := attempt["provider"].(string)
		cli := Resolve(strings.TrimSpace(provider), defs).CLI
		if connected[i] || cli == nil || cli.Model == nil || cli.Sandbox == nil || cli.Sandbox.SignIn == nil {
			continue
		}
		// The options that conflict with a connection are those that give
		// the CLI another route or credential.
		options := ModelConnection{Attempt: i, Provider: cli.Name}
		args, err := ir.HarnessArgs(attempt)
		if err != nil || len(options.ConflictingOptions(attempt)) > 0 || len(options.ConflictingArgs(args)) > 0 {
			continue
		}
		if j := slices.IndexFunc(uses, func(use SignInUse) bool { return use.CLI == cli }); j >= 0 {
			uses[j].Attempts = append(uses[j].Attempts, i)
		} else {
			uses = append(uses, SignInUse{CLI: cli, Attempts: []int{i}})
		}
	}
	return uses
}
