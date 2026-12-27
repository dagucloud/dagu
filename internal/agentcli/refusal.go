// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Refusal names the options of a CLI that a kind of harness.run step
// refuses, such as the settings that its mcp_servers decides, each in lower
// case with no "-" or "_".
type Refusal []string

// Keys returns the sorted keys of attempt, an attempt of such a step, that
// name a refused option, or no option at all, as a bare "--" that ends the
// options does. A key names the option of its flag without leading dashes,
// an "=" and what follows it, letter case, "-", and "_". An option set to
// false is refused too.
func (r Refusal) Keys(attempt map[string]any) []string {
	var keys []string
	for key := range attempt {
		if r.refuses(key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// Args returns the options in args, the arguments of args of such an
// attempt, that Keys refuses as keys, and each short option when r names
// any option, since Dagu cannot tell which option a short option names.
func (r Refusal) Args(args []string) []string {
	var options []string
	for _, arg := range args {
		option, ok := argOption(arg)
		if !ok {
			continue
		}
		if isShortOption(option) && len(r) > 0 || !isShortOption(option) && r.refuses(option) {
			options = append(options, option)
		}
	}
	return options
}

// In reports whether options, the keys of an attempt with those in its args,
// hold an option that Keys or Args returns.
func (r Refusal) In(options map[string]any) bool {
	literal, _ := options[ir.HarnessArgsKey].([]string)
	return len(r.Keys(options)) > 0 || len(r.Args(literal)) > 0
}

// refuses reports whether key, a key of an attempt or a long option in its
// args, names a refused option, or no option at all.
func (r Refusal) refuses(key string) bool {
	name := optionKey(key)
	return name == "" || slices.Contains(r, name)
}

// optionKey returns the name of the option that key, a key of an attempt
// or a long option in its args, names: without leading dashes, an "=" and
// what follows it, letter case, "-", and "_".
func optionKey(key string) string {
	name, _, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(key), "-"), "=")
	return strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
}
