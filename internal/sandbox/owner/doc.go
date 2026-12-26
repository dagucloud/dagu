// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package owner runs the sandboxes of steps (Spec 117), one owner process
// for each sandbox, and is the API by which the runtime uses them.
//
// The first step that needs a sandbox starts its owner, the hidden command
// "dagu sandbox-owner", which runs Serve. Later steps connect to the owner,
// also from other Dagu processes on the host. The owner starts the sandbox,
// relays the commands of steps to init in it, carries the connections of a
// command to the services that its step runs on the loopback interface of
// the host, serves its network with package egress, and saves its files once
// it was idle for half a minute; a step that asks during that save gets the
// sandbox at once. A sandbox that ends at its memory limit saves its files
// first; a step that asks meanwhile waits for the end, and starts it again.
// The owner outlives the run that started it. After an idle minute, and on
// SIGTERM, it saves and stops the sandbox, and ends; a SIGTERM that reaches
// runsc too, as at a shutdown of the host, can end the sandbox before the
// save. When the sandbox ends without a save after a step used it, also with
// its owner, the step that starts it next hears that its files may lack
// changes.
//
// The pull of an image, a start, a save, and a stop can take minutes. The
// owner runs them outside its loop, one at a time, and answers meanwhile:
// a step or a shell that asks while the sandbox stops hears why it waits,
// and one that gives up is gone at once. A start records its settings only
// once the sandbox runs with them, so settings that do not start leave the
// sandbox as it was.
//
//	process of a step                 owner                       sandbox
//	Open     -- lease ------------->  queue, settings, start  ->  init
//	Command  -- session ----------->  shares, relay          <->  command
//	Close    -- end of the lease -->  save when idle a while, stop when idle long
//
// A named sandbox belongs to its namespace. A sandbox without a name
// belongs to its DAG run: the processes of the run hold a lock of the run,
// and once none does, also after they were killed, the owner deletes the
// sandbox and ends. Such a sandbox is saved only when it stops while its
// run goes on.
//
// What depends on the kind of sandbox, gVisor on Linux and a VM of package
// vm on macOS, lies behind the interface kind: how the owner process
// starts, and how it starts a sandbox, shares a folder with it, saves its
// files, stops it, and measures it.
//
// # Use by the runtime
//
// Package sandboxstep of the runtime calls it for each step with a sandbox,
// and never runs such a step on the host instead:
//
//	sb, err := owner.Open(ctx, host, req)              // the step starts
//	cmd, err := sb.Command(ctx, access, name, arg...)  // each command
//	cmd.Env = append(sb.Env(), env...)
//	err = cmd.Run()
//	err = sb.Close()                                   // the step ends
//	err = owner.EndRun(ctx, host, ns, run, attempt)    // the run ends
//
// Check says what the host lacks to start a sandbox, for "dagu sandbox
// check". Unsupported tells, without that check, whether this dagu never
// starts one on this host, where "dagu sandbox" offers only check.
//
// # Use by the commands
//
// The commands "dagu sandbox" and the API manage named sandboxes. List
// reads the folders of named sandboxes and starts no owner; the owner of a
// sandbox writes in its folder whether the sandbox runs and which steps use
// it, which List trusts only while the owner holds its lock. Stop and
// Delete ask the owner, which refuses while a step or a shell uses the
// sandbox or waits for it, and otherwise agrees, and ends. They return once
// it agreed, with an Ending that tells when the save or the deletion ended,
// which goes on whatever the caller does. Delete removes the folder of a
// sandbox without an owner itself, through trash/. OpenShell is Open
// for a shell of a person: it takes the sandbox with the settings that it
// has, but the deny list of the host, and marks it kept.
//
//	sb, err := owner.OpenShell(ctx, host, req)
//	cmd, err := sb.Shell(ctx, tools, vars, args...)
//	err = cmd.Run()
//	err = sb.Close()
//
// SignInDir, SignIns, SignOut, and DeleteSignIns keep, for each namespace,
// the folders that hold the credentials with which people signed agent
// CLIs in. Package sandboxstep gives such a credential to the commands of a
// CLI alone.
//
// # Tests
//
// The tests start real sandboxes when DAGU_SANDBOX_TEST is set, and skip
// otherwise. They run on a Linux host with gVisor and on a Mac with its VMs,
// and not in a container, where Dagu runs no sandbox. "make sandbox-test"
// builds them as .local/bin/sandbox-owner.test, beside the programs of
// sandboxes, and on a Mac also for Linux on ARM64, as
// sandbox-owner-linux-arm64.test, which cases run as a program in the VM.
// Most cases run on both kinds; files named for Linux or macOS hold the
// cases of one kind. On a Linux host, and on a Mac:
//
//	make sandbox-test
//	DAGU_SANDBOX_TEST=1 .local/bin/sandbox-owner.test -test.v
package owner
