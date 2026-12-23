// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "maps"

// MaskStep returns step with mask applied to the text of its command, script,
// stdin, env, and action, which can hold resolved values. It does not change the
// slices and maps of step.
func MaskStep(step Step, mask func(string) string) Step {
	step.Command = mask(step.Command)
	step.CmdWithArgs = mask(step.CmdWithArgs)
	step.CmdArgsSys = mask(step.CmdArgsSys)
	step.ShellCmdArgs = mask(step.ShellCmdArgs)
	step.Script = mask(step.Script)
	step.Stdin = mask(step.Stdin)
	step.Args = maskStrings(mask, step.Args)
	step.Env = maskStrings(mask, step.Env)
	if step.HumanTask != nil {
		humanTask := *step.HumanTask
		humanTask.Prompt = mask(humanTask.Prompt)
		humanTask.Artifacts = maskStrings(mask, humanTask.Artifacts)
		step.HumanTask = &humanTask
	}

	if len(step.Commands) > 0 {
		commands := append([]CommandEntry(nil), step.Commands...)
		for i := range commands {
			commands[i].Command = mask(commands[i].Command)
			commands[i].Args = maskStrings(mask, commands[i].Args)
			commands[i].CmdWithArgs = mask(commands[i].CmdWithArgs)
		}
		step.Commands = commands
	}

	if len(step.ExecutorConfig.Config) > 0 {
		step.ExecutorConfig.Config = maskAnyMap(mask, step.ExecutorConfig.Config)
	}

	if len(step.ExecutorConfig.Metadata) > 0 {
		step.ExecutorConfig.Metadata = maskAnyMap(mask, step.ExecutorConfig.Metadata)
	}

	return step
}

func maskStrings(mask func(string) string, values []string) []string {
	if len(values) == 0 {
		return values
	}
	masked := append([]string(nil), values...)
	for i := range masked {
		masked[i] = mask(masked[i])
	}
	return masked
}

func maskAnyValue(mask func(string) string, value any) any {
	switch typed := value.(type) {
	case string:
		return mask(typed)
	case []string:
		return maskStrings(mask, typed)
	case []any:
		masked := append([]any(nil), typed...)
		for i := range masked {
			masked[i] = maskAnyValue(mask, masked[i])
		}
		return masked
	case map[string]string:
		masked := maps.Clone(typed)
		for key, val := range masked {
			masked[key] = mask(val)
		}
		return masked
	case map[string]any:
		masked := maps.Clone(typed)
		for key, val := range masked {
			masked[key] = maskAnyValue(mask, val)
		}
		return masked
	default:
		return value
	}
}

func maskAnyMap(mask func(string) string, values map[string]any) map[string]any {
	masked := maps.Clone(values)
	for key, val := range masked {
		masked[key] = maskAnyValue(mask, val)
	}
	return masked
}
