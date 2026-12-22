// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

// AddUsageHints makes the error of a mistyped command line lead to the right
// command: the error about the arguments of root or of any command below it
// ends with the usage line of that command, and the error about a command
// that does not exist suggests the commands at most one typo away and those
// that name the word in SuggestFor.
func AddUsageHints(root *cobra.Command) {
	// Cobra's default of two edits turns a short word into any short command,
	// such as run into rm. One edit leaves out swapped letters, so each command
	// names its own.
	root.SuggestionsMinimumDistance = 1
	for _, command := range root.Commands() {
		command.SuggestFor = append(command.SuggestFor, letterSwaps(command.Name())...)
	}
	addUsageLines(root)
}

// letterSwaps returns name with each pair of adjacent letters swapped.
func letterSwaps(name string) []string {
	var swaps []string
	for i := range len(name) - 1 {
		if name[i] != name[i+1] {
			swaps = append(swaps, name[:i]+name[i+1:i+2]+name[i:i+1]+name[i+2:])
		}
	}
	return swaps
}

// addUsageLines ends the argument errors of command, and of every command
// below it, with the command's usage line.
func addUsageLines(command *cobra.Command) {
	if validate := command.Args; validate != nil {
		command.Args = func(c *cobra.Command, args []string) error {
			return withUsageLine(c, validate(c, args))
		}
	}
	for _, child := range command.Commands() {
		addUsageLines(child)
	}
}

// withUsageLine returns err, an error about the arguments of command, followed
// by the command's usage line, or nil when err is nil. The line stands in for
// the usage text that cobra prints after an error.
func withUsageLine(command *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	command.SilenceUsage = true
	return fmt.Errorf("%w\nUsage: %s", err, command.UseLine())
}
