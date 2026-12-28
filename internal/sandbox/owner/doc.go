// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package owner runs the sandboxes of steps (Spec 117), one owner process
// for each sandbox. Only the command that serves it imports it; steps and
// commands use a sandbox with package client.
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
//	process of a step, client         owner                       sandbox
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
// vm on macOS, lies behind platform.Kind: how the owner process starts,
// and how it starts a sandbox, shares a folder with it, saves its files,
// stops it, and measures it. What the owner keeps in the folder of its
// sandbox and of the host, package storage reads and writes.
//
// # Tests
//
// The tests drive package client against owners that the test binary runs
// as its own hidden command. They start real sandboxes when
// DAGU_SANDBOX_TEST is set, and skip otherwise. They run on a Linux host
// with gVisor and on a Mac with its VMs, and not in a container, where Dagu
// runs no sandbox. "make sandbox-test" builds them as
// .local/bin/sandbox-owner.test, beside the programs of sandboxes, and on a
// Mac also for Linux on ARM64, as sandbox-owner-linux-arm64.test, which
// cases run as a program in the VM. Most cases run on both kinds; files
// named for Linux or macOS hold the cases of one kind. On a Linux host, and
// on a Mac:
//
//	make sandbox-test
//	DAGU_SANDBOX_TEST=1 .local/bin/sandbox-owner.test -test.v
package owner
