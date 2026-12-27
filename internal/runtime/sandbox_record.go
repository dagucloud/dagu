// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// MaxSandboxRefusals bounds the refused destinations that the log of a step
// names, and that its record keeps (Spec 117, "Network").
const MaxSandboxRefusals = 100

// ErrSandboxSetup is the error of a step whose sandbox setup failed, or did
// not end before the step did (Spec 117, "Setup"). A step that timed out
// keeps it in its error.
var ErrSandboxSetup = errors.New("the setup of the sandbox failed")

// SandboxRecord records what one attempt of a sandboxed step shows of its
// sandbox in the details of the step (Spec 117, "UI and REST API"). The
// methods of a nil record do nothing.
type SandboxRecord struct {
	mu     sync.Mutex
	record ir.NodeSandbox
	// asked is set once the attempt asked for its sandbox.
	asked bool
}

type sandboxRecordKey struct{}

// SandboxRecordFrom returns the record of the attempt that ctx runs, or nil.
func SandboxRecordFrom(ctx context.Context) *SandboxRecord {
	record, _ := ctx.Value(sandboxRecordKey{}).(*SandboxRecord)
	return record
}

// watchSandbox returns ctx, which carries the record of one attempt of step,
// and a func that returns what the attempt recorded, nil until the attempt
// asked for its sandbox. A step that runs in no sandbox gets no record.
func watchSandbox(ctx context.Context, step ir.Step) (context.Context, func() *ir.NodeSandbox) {
	if !step.Sandboxed() {
		return ctx, func() *ir.NodeSandbox { return nil }
	}
	record := &SandboxRecord{}
	return context.WithValue(ctx, sandboxRecordKey{}, record), record.snapshot
}

// Asked records the sandbox that the attempt asks for: its name, empty for
// a sandbox of the run, and the image that the step names.
func (r *SandboxRecord) Asked(name, image string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record.Name, r.record.Image = name, image
	r.asked = true
}

// Opened records the image that the sandbox of the attempt was made from.
func (r *SandboxRecord) Opened(image, digest string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record.Image, r.record.Digest = image, digest
}

// Refused records a destination, as host:port, that the sandbox refused to
// a command of the attempt, once, for up to MaxSandboxRefusals of them, with
// the entry of the key network that allows it, or an empty entry where none
// does.
func (r *SandboxRecord) Refused(destination, entry string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.record.Refused) == MaxSandboxRefusals || slices.Contains(r.record.Refused, destination) {
		return
	}
	r.record.Refused = append(r.record.Refused, destination)
	if entry != "" {
		if r.record.AllowedBy == nil {
			r.record.AllowedBy = map[string]string{}
		}
		r.record.AllowedBy[destination] = entry
	}
}

// Limited records a limit, memory or disk, that the sandbox reached while a
// command of the attempt ran, once.
func (r *SandboxRecord) Limited(limit string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.record.Limits, limit) {
		r.record.Limits = append(r.record.Limits, limit)
	}
}

// NotSignedIn records an agent CLI that said that it has no sign-in and no
// key, once.
func (r *SandboxRecord) NotSignedIn(cli string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.record.NotSignedIn, cli) {
		r.record.NotSignedIn = append(r.record.NotSignedIn, cli)
	}
}

func (r *SandboxRecord) snapshot() *ir.NodeSandbox {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.asked {
		return nil
	}
	return r.record.Clone()
}
