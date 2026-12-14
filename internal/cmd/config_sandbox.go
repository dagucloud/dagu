// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"strconv"
	"text/tabwriter"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// printSandbox prints the block sandbox (Spec 103): the value that applies for
// each key, and where the value came from. The block has no secret.
func printSandbox(ctx *Context) error {
	sandbox := ctx.Config.Sandbox
	values := map[string]string{}
	sources := map[string]string{}
	if sandbox.Mode != "" {
		values["mode"] = string(sandbox.Mode)
		sources["mode"] = "file"
	}
	if sandbox.UIDSet() {
		values["uid"] = strconv.FormatUint(uint64(sandbox.UID), 10)
		sources["uid"] = "file"
	}
	if sandbox.SizeSet() {
		values["size"] = strconv.FormatUint(uint64(sandbox.Size), 10)
		sources["size"] = "file"
	}
	out := ctx.Command.OutOrStdout()
	_, _ = fmt.Fprintln(out, "\nSandbox (key, value that applies, source):")
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, doc := range config.SandboxKeyDocs {
		value, ok := values[doc.Key]
		source := sources[doc.Key]
		if !ok {
			value = "(" + doc.Default + ")"
			source = "not set"
		}
		_, _ = fmt.Fprintf(w, "  sandbox.%s:\t%s\t%s\n", doc.Key, value, source)
	}
	return w.Flush()
}
