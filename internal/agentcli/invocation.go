// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// Invocation is how harness.run runs a CLI: its binary, the arguments before
// its options, where its prompt goes, and how a key of the step becomes an
// option of the CLI.
type Invocation struct {
	Binary     string
	PrefixArgs []string
	Prompt     Prompt
	// Defaults are options of every attempt, below those of the step.
	Defaults map[string]any
	// FoldScript passes the script of the step after the prompt, for a CLI
	// that does not read it from stdin.
	FoldScript bool
	// WorkDirOption names the option that sets the working directory of the
	// CLI, or is empty. With skills, it may name only the working directory
	// of the step, where the skills are installed.
	WorkDirOption string
	// LeadingKeys are keys whose flags come before those of every other key,
	// in this order, for a CLI that stops reading some of its options at
	// the first option it does not know.
	LeadingKeys []string
	// Managed, when set, decides from the options of an attempt whether
	// harness.run runs it in the managed server of its execution host
	// instead of the CLI. Its error refuses options that require the managed
	// server beside one that only the CLI takes.
	Managed func(options map[string]any) (ManagedMode, error)
	// ManagedKeys are the keys of an attempt that the managed server takes.
	ManagedKeys []string
	// promptOf, when set, returns where the CLI of an attempt takes its
	// prompt, in place of Prompt, for a CLI whose options move it.
	promptOf func(inv Invocation, a Attempt) Prompt
	// flag returns the flag of a key. Nil spells a key --key, with each "_"
	// as "-".
	flag func(key string) string
}

// Prompt is where a CLI takes its prompt.
type Prompt struct {
	Mode ir.HarnessPromptMode
	// Flag precedes the prompt in the mode flag. In the mode stdin, it is
	// passed alone where the prompt would go, for a CLI that needs it to
	// read the prompt from stdin.
	Flag string
	// Position puts the prompt before or after the options. The default is
	// before.
	Position ir.HarnessPromptPosition
	// escape, when set, returns the argument that the CLI reads as the
	// prompt, for a CLI that reads some prompt arguments as something else.
	escape func(prompt string) string
	// NotText, when set, is the option of the attempt that makes the CLI
	// read its stdin as something other than the text of a prompt. The CLI
	// then takes the prompt where Mode says but ignores it.
	NotText string
}

// arg returns the argument of prompt.
func (p Prompt) arg(prompt string) string {
	if p.escape == nil {
		return prompt
	}
	return p.escape(prompt)
}

// Attempt is one attempt of a CLI in a harness.run step.
type Attempt struct {
	// Options are the keys of the attempt, the defaults of the CLI included.
	// The key args, when present, holds a []string.
	Options map[string]any
	// Args go after the prefix arguments of the CLI, before every other
	// argument.
	Args []string
}

// Custom returns the invocation of def, an entry of harnesses that runs a
// CLI. The entry spells its options with its option flags and flag style.
func Custom(def *ir.HarnessDefinition) Invocation {
	return Invocation{
		Binary:     def.Binary,
		PrefixArgs: def.PrefixArgs,
		Prompt:     Prompt{Mode: def.PromptMode, Flag: def.PromptFlag, Position: def.PromptPosition},
		flag: func(key string) string {
			if token := def.OptionFlags[key]; strings.TrimSpace(token) != "" {
				return token
			}
			if def.FlagStyle == ir.HarnessFlagStyleSingleDash {
				return "-" + key
			}
			return "--" + key
		},
	}
}

// Args returns the arguments and the stdin of the CLI for attempt a with the
// prompt and the script of the step. The script is the stdin unless the CLI
// folds it after the prompt; a CLI that reads its prompt from stdin gets both
// there. stdin is nil when the CLI gets nothing on it.
func (inv Invocation) Args(a Attempt, prompt, script string) ([]string, []byte, error) {
	p := inv.PromptOf(a)
	if inv.FoldScript || p.Mode == ir.HarnessPromptModeStdin {
		prompt, script = FoldScript(prompt, script), ""
	}
	args := slices.Concat(inv.PrefixArgs, a.Args)
	flags := inv.Flags(a.Options)
	var promptArgs []string
	switch p.Mode {
	case ir.HarnessPromptModeArg:
		promptArgs = []string{p.arg(prompt)}
	case ir.HarnessPromptModeFlag:
		promptArgs = []string{p.Flag, p.arg(prompt)}
	case ir.HarnessPromptModeStdin:
		if p.Flag != "" {
			promptArgs = []string{p.Flag}
		}
	default:
		return nil, nil, fmt.Errorf("unsupported prompt_mode %q", p.Mode)
	}
	if p.Position == ir.HarnessPromptPositionAfterFlags {
		args = append(append(args, flags...), promptArgs...)
	} else {
		args = append(append(args, promptArgs...), flags...)
	}
	if p.Mode == ir.HarnessPromptModeStdin {
		return args, []byte(prompt), nil
	}
	if script == "" {
		return args, nil, nil
	}
	return args, []byte(script), nil
}

// PromptOf returns where the CLI of attempt a takes its prompt.
func (inv Invocation) PromptOf(a Attempt) Prompt {
	if inv.promptOf != nil {
		return inv.promptOf(inv, a)
	}
	return inv.Prompt
}

// Flags returns the options as arguments of the CLI: those of LeadingKeys
// first, then the others in the order of their keys, then the strings of
// args as written. For a CLI with LeadingKeys, the strings of args come
// right after the options of LeadingKeys instead, since args can hold an
// option that the CLI reads only there. A key that Dagu reads itself passes
// nothing. Each value becomes:
//   - true: the flag alone; false: nothing
//   - a string: the flag and the string; "": nothing
//   - a number: the flag and the number
//   - a list: the flag and each item, once for each item
func (inv Invocation) Flags(options map[string]any) []string {
	var rest []string
	for key := range options {
		if !IsReservedKey(key) && key != ir.HarnessArgsKey && !slices.Contains(inv.LeadingKeys, key) {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	var leading []string
	for _, key := range inv.LeadingKeys {
		if _, ok := options[key]; ok {
			leading = append(leading, key)
		}
	}
	literal, _ := options[ir.HarnessArgsKey].([]string)
	args := appendFlags(nil, inv, options, leading)
	if len(inv.LeadingKeys) > 0 {
		return appendFlags(append(args, literal...), inv, options, rest)
	}
	return append(appendFlags(args, inv, options, rest), literal...)
}

// appendFlags appends to args the flags of keys, keys of options, as Flags
// spells them.
func appendFlags(args []string, inv Invocation, options map[string]any, keys []string) []string {
	for _, key := range keys {
		flag := inv.flagOf(key)
		switch v := options[key].(type) {
		case bool:
			if v {
				args = append(args, flag)
			}
		case string:
			if v != "" {
				args = append(args, flag, v)
			}
		case int:
			args = append(args, flag, strconv.Itoa(v))
		case int8:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int16:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int32:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int64:
			args = append(args, flag, strconv.FormatInt(v, 10))
		case uint:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint8:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint16:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint32:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint64:
			args = append(args, flag, strconv.FormatUint(v, 10))
		case float32:
			args = append(args, flag, strconv.FormatFloat(float64(v), 'f', -1, 32))
		case float64:
			if v == float64(int(v)) {
				args = append(args, flag, strconv.Itoa(int(v)))
			} else {
				args = append(args, flag, strconv.FormatFloat(v, 'f', -1, 64))
			}
		case []string:
			for _, item := range v {
				args = append(args, flag, item)
			}
		case []any:
			for _, item := range v {
				args = append(args, flag, fmt.Sprint(item))
			}
		}
	}
	return args
}

func (inv Invocation) flagOf(key string) string {
	if inv.flag != nil {
		return inv.flag(key)
	}
	return "--" + strings.ReplaceAll(key, "_", "-")
}

// managedKey is the key of an attempt that chooses the managed server of a
// CLI whose invocation has one.
const managedKey = "managed"

// reservedKeys are the keys of a harness.run attempt that Dagu reads itself.
var reservedKeys = []string{"provider", "fallback", "skills", managedKey, "acp_permission"}

// IsReservedKey reports whether key is a key of a harness.run attempt that
// Dagu reads itself, such as the provider selector, which never becomes an
// option of the CLI. Only the key as written is reserved: provider=x passes
// the option provider of the CLI.
func IsReservedKey(key string) bool {
	return slices.Contains(reservedKeys, key)
}

// harnessKeys are the keys of harness.run that are no option of the CLI:
// the keys that Dagu reads itself, prompt_files, the keys of the model and
// of an ACP session, chat, ask_user, conversation, and args. The inputs
// prompt and stdin are keys of the with of a step, which the load takes out
// of it; in a fallback entry or the defaults, they pass to the CLI as flags.
var harnessKeys = slices.Concat(reservedKeys, []string{
	"prompt_files", ir.HarnessMCPServersKey,
	ir.HarnessConnectionKey, "model", "effort", "session", "session_config", ir.HarnessChatKey, ir.HarnessAskUserKey,
	ir.HarnessConversationKey, ir.HarnessArgsKey,
})

// FlagKeys returns the sorted keys of block, the with of a harness.run step,
// one of its fallback entries, or the harness defaults, that pass to the CLI
// as flags: those that are no key of harness.run. A block with args may
// have none (Spec 067 "Arguments").
func FlagKeys(block map[string]any) []string {
	var keys []string
	for key := range block {
		if !slices.Contains(harnessKeys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// argOption returns the option that arg, an argument of args, names, as
// written before an "=": "--name" for a long option, "-x" for a short one,
// and "--", which ends the options. ok is false for an argument that names
// no option, such as a value, "-" or a negative number.
func argOption(arg string) (option string, ok bool) {
	switch {
	case strings.HasPrefix(arg, "--"):
		option, _, _ = strings.Cut(arg, "=")
		return option, true
	case len(arg) > 1 && arg[0] == '-' && unicode.IsLetter(rune(arg[1])):
		// Only the letter: the rest can be a value, joined to it.
		return arg[:2], true
	}
	return "", false
}

// WorkDirArgsError returns the error of args, the arguments of args of an
// attempt with skills, when they hold WorkDirOption, which would move the
// working directory of the CLI away from its skills, or a short option of
// a CLI that has WorkDirOption, since Dagu cannot tell which option a short
// option names.
func (inv Invocation) WorkDirArgsError(args []string) error {
	if inv.WorkDirOption == "" {
		return nil
	}
	for _, arg := range args {
		option, ok := argOption(arg)
		switch {
		case !ok:
		case isShortOption(option):
			return fmt.Errorf("harness: with skills, Dagu cannot tell whether the short option %q sets the working directory of the CLI; pass its long form in args", option)
		case option == "--"+inv.WorkDirOption:
			return fmt.Errorf("harness: with skills, args cannot hold %s; use step working_dir", option)
		}
	}
	return nil
}

// WorkDirOptionsError returns the error of options, the options of an attempt
// with skills, when a key other than WorkDirOption passes that option, such as
// one that carries its value after an "=". The caller checks the value of
// WorkDirOption itself.
func (inv Invocation) WorkDirOptionsError(options map[string]any) error {
	if inv.WorkDirOption == "" {
		return nil
	}
	for key := range options {
		if key == inv.WorkDirOption || key == ir.HarnessArgsKey || IsReservedKey(key) || optionName(key) != inv.WorkDirOption {
			continue
		}
		if len(appendFlags(nil, inv, options, []string{key})) != 0 {
			return fmt.Errorf("harness: with skills, option --%s is not allowed in this form; use step working_dir", inv.WorkDirOption)
		}
	}
	return nil
}

// isShortOption reports whether option, which argOption returns, is a short
// option, whose long name Dagu cannot know.
func isShortOption(option string) bool {
	return !strings.HasPrefix(option, "--")
}

// optionName returns the name of the option of a built-in CLI that key, a
// key of an attempt that is not reserved, sets: the key up to an "=" that
// its flag carries, with each "_" as "-".
func optionName(key string) string {
	name, _, _ := strings.Cut(key, "=")
	return strings.ReplaceAll(name, "_", "-")
}

// FoldScript returns the prompt followed by the script, a blank line apart,
// as an agent gets them that does not read the script from stdin.
func FoldScript(prompt, script string) string {
	switch {
	case prompt == "":
		return script
	case script == "":
		return prompt
	default:
		return prompt + "\n\n" + script
	}
}
