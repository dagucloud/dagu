// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package platform is what differs between the systems that run
// sandboxes: gVisor on Linux, and a virtual machine of package vm on macOS.
// Its Kind checks what a host lacks to run sandboxes, verifies that the
// programs that run them are those of the release of this dagu, runs the
// owner of a sandbox, and starts a sandbox as a Machine.
package platform

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// Kind is what differs between the kinds of sandboxes: gVisor on Linux,
// and a virtual machine on macOS. Everything else of an owner is the same
// for each kind.
type Kind interface {
	// Check returns what this host lacks to start a sandbox, and how to add
	// it, or nil.
	Check() error
	// OwnerCmd returns the command that runs an owner, of the build of this
	// process, in a process of its own that outlives this one: the
	// executable of this process with the argument command.
	OwnerCmd(command string) *exec.Cmd
	// Build returns the identity of the build of this process.
	Build() (string, error)
	// Verify checks that the programs that run sandboxes are those of the
	// release of this process, and returns their stamp, which changes when
	// one of them does. It does not read programs that still have the
	// stamp known, or the one of the last check of this process.
	Verify(known string) (string, error)
	// Start starts a sandbox with the files that it kept in its folder, and
	// with programs of the release of this process, which it checks first,
	// since an upgrade can replace those beside dagu while an owner of the
	// release before runs.
	Start(ctx context.Context, cfg Config) (Machine, error)
}

// errInContainer is the error of each sandbox of a Dagu in a container.
var errInContainer = &sandbox.HostError{Missing: []sandbox.Need{{
	What: "Dagu runs in a container, where no sandbox runs, whatever the container allows.",
	Fix:  "Run the sandboxed steps with Dagu installed on a Linux host or a Mac, as the server or as a worker.",
}}, Unsupported: true}

// Find returns the kind of the sandboxes of this host, which keeps copies
// of the programs that run them in the folder copies, Host.Programs of
// package storage. Where Unsupported refuses, as in a container, it looks
// at nothing else.
func Find(copies string) (Kind, error) {
	if err := Unsupported(); err != nil {
		return nil, err
	}
	return systemKind(copies)
}

// Unsupported returns a *sandbox.HostError when this dagu never starts a
// sandbox on this host, whatever the host adds: in a container (Spec 117,
// "Hosts"), and on a system or CPU without sandboxes, as on Windows.
// Otherwise it returns nil. Unlike Check, it starts no program and reads no
// file, and only looks for the marks of a container.
func Unsupported() error {
	if upgrade.RunningInContainer() {
		return errInContainer
	}
	return unsupported()
}

// WithCheck returns err, which a sandbox or its owner failed with, joined
// with what the host lacks to run them, if anything.
func WithCheck(k Kind, err error) error {
	if check := k.Check(); check != nil {
		return errors.Join(err, check)
	}
	return err
}

// Config describes a sandbox to start.
type Config struct {
	// Dir is the folder that keeps the files of the sandbox.
	Dir string
	// RootFS is the EROFS file of its image.
	RootFS string
	CPUs   int
	Memory int64
	Disk   int64
	// Log gets what the programs that run the sandbox print.
	Log io.Writer
	// Programs is the stamp of the programs as the dagu that asked for the
	// sandbox verified them.
	Programs string
	// Started is called once the sandbox runs, before start keeps what it
	// changed in Dir that only these settings start with, as a disk that
	// grew. When it fails, the sandbox ends, and start fails with its
	// error.
	Started func() error
	// OnLimit is called when the sandbox reaches its memory limit, before
	// Dagu kills a process or the sandbox for it. No call comes once the
	// sandbox ended.
	OnLimit func(Limit)
}

// Limit tells that a sandbox reached its memory limit.
type Limit struct {
	// Group is the process group in the sandbox of the process that Dagu
	// kills, or 0.
	Group int
	// Ended is true when Dagu ends the sandbox, in one call of OnLimit at
	// most.
	Ended bool
	Text  string
}

// Machine is a running sandbox. Its methods can be called at the same time.
type Machine interface {
	// Accept returns the next stream that init opened to the host. It fails
	// once the sandbox ends. When it cannot give init the stream, the
	// sandbox ends, and Err tells why.
	Accept() (net.Conn, error)
	// Share makes the folder or file of the host that file holds, opened
	// at path under the rule of sandbox.Folders, appear in wire.ShareRoot
	// until release is called or the sandbox stops, for the sandbox to see
	// at path. A program of the sandbox can change no file of a share that
	// is read-only. Release is called once.
	Share(path string, file *os.File, readOnly bool) (share wire.Share, release func(), err error)
	// Save keeps what the sandbox wrote to its files, and leaves it running.
	// The sandbox may pause until Save returns.
	Save(ctx context.Context) error
	// Stop saves, and ends the sandbox also when the save fails. It returns
	// the error of the save. Save and Stop of a sandbox that ended succeed
	// only if it ended with a save.
	Stop(ctx context.Context) error
	// Kill ends the sandbox without a save, and returns once it ended.
	Kill()
	// Done is closed when the sandbox ended, and Err then tells why. Err is
	// nil when the sandbox ended with a save of its files.
	Done() <-chan struct{}
	Err() error
	// Restored tells whether the sandbox started with the files that it
	// kept, which hold those of its last save, and not with those of its
	// image.
	Restored() bool
	// Discarded tells how the kept files were not as they were saved, for
	// which the sandbox deleted them and started from its image, or is nil.
	Discarded() error
	// Scratch returns the bytes that the files of the sandbox take on the
	// disk of the host beyond those that a walk of its folder finds.
	Scratch() int64
	// FullDisk returns what the log of a step says when the sandbox uses
	// nearly all of its disk, where a write fails as on a full disk, or did
	// at a measure since since, and whether it does or did.
	FullDisk(since time.Time) (string, bool)
}
