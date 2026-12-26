// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package client is how the runtime and the commands use the sandboxes of
// steps (Spec 117). It starts the owner of a sandbox, the hidden command
// "dagu sandbox-owner" of package owner, when none runs, and speaks to it
// over its socket with package ownerwire. It never runs an owner in its own
// process.
//
// # Use by the runtime
//
// Package sandboxstep of the runtime calls it for each step with a sandbox,
// and never runs such a step on the host instead:
//
//	sb, err := client.Open(ctx, host, req)             // the step starts
//	cmd, err := sb.Command(ctx, access, name, arg...)  // each command
//	cmd.Env = append(sb.Env(), env...)
//	err = cmd.Run()
//	err = sb.Close()                                   // the step ends
//	err = storage.EndRun(ctx, host, ns, run, attempt)  // the run ends
//
// Check says what the host lacks to start a sandbox, for "dagu sandbox
// check". platform.Unsupported tells, without that check, whether this
// dagu never starts one on this host, where "dagu sandbox" offers only
// check.
//
// # Use by the commands
//
// The commands "dagu sandbox" and the API manage named sandboxes, which
// storage.List lists. Stop and Delete ask the owner, which refuses while a
// step or a shell uses the sandbox or waits for it, and otherwise agrees,
// and ends. They return once it agreed, with an Ending that tells when the
// save or the deletion ended, which goes on whatever the caller does.
// Delete removes the folder of a sandbox without an owner itself, through
// trash/. OpenShell is Open for a shell of a person: it takes the sandbox
// with the settings that it has, but the deny list of the host, and marks
// it kept.
//
//	sb, err := client.OpenShell(ctx, host, req)
//	cmd, err := sb.Shell(ctx, tools, vars, args...)
//	err = cmd.Run()
//	err = sb.Close()
package client
