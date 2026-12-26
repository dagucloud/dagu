// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// Host is how this host runs sandboxes.
type Host struct {
	// Dir is the folder of the sandboxes and the images of this host.
	Dir string
	// DenyNetwork holds the entries of sandbox.deny_network.
	DenyNetwork []string
	// MaxRunning is sandbox.max_running: the most sandboxes that run at
	// once on the host.
	MaxRunning int
	// MaxMemory is sandbox.max_memory, in bytes. A sandbox with more memory
	// is refused, for a step and for a shell.
	MaxMemory int64
	// MaxDisk is sandbox.max_disk, in bytes: the space of the images,
	// builds of agent CLIs, and sandboxes of the host together.
	MaxDisk int64
	// KeepUnused is sandbox.keep_unused: how long a named sandbox that no
	// step used, or an image or a build of an agent CLI that no sandbox
	// used, is kept.
	KeepUnused time.Duration
	// Namespaces tells that namespaces are on. A command that an error
	// names then names the namespace of the sandbox.
	Namespaces bool
}

// Limits returns the limits of h, which its owners apply.
func (h Host) Limits() Limits {
	return Limits{MaxRunning: h.MaxRunning, MaxMemory: h.MaxMemory, MaxDisk: h.MaxDisk, KeepUnused: h.KeepUnused}
}

// Images returns the folder of the image store of package image.
func (h Host) Images() string {
	return filepath.Join(h.Dir, imagesDir)
}

// Programs returns the folder of the copies of the programs that run
// sandboxes on Linux, which package platform keeps.
func (h Host) Programs() string {
	return filepath.Join(h.Dir, programsDir)
}

// Limits are the keys of the configuration that bound the sandboxes of a
// host (Spec 117, "Configuration"). They come with each lease, since the
// configuration can change while an owner runs.
type Limits struct {
	MaxRunning int   `json:"maxRunning"`
	MaxMemory  int64 `json:"maxMemory"`
	// MaxDisk also bounds a pull of an image.
	MaxDisk    int64         `json:"maxDisk"`
	KeepUnused time.Duration `json:"keepUnused"`
}

// Namespace is the namespace of a sandbox. A named sandbox belongs to the
// ID of its namespace, so a namespace that is created again under the name
// of a deleted one has none of the sandboxes of the deleted one.
type Namespace struct {
	// ID is the ID of the namespace, or empty for the default namespace,
	// which has the same sandboxes while namespaces are on and off.
	ID string `json:"id,omitempty"`
	// Name is the name of the namespace, which the record of a named
	// sandbox keeps for people to read.
	Name string `json:"name"`
	// Remote is set for the namespace of a run on a worker that the
	// registry of the host does not hold, so that the host does not take it
	// for a deleted one.
	Remote bool `json:"remote,omitempty"`
}

// NamespaceOf returns the namespace of the sandboxes of the registered
// namespace p.
func NamespaceOf(p namespace.Namespace) Namespace {
	if p.Name == namespace.DefaultName {
		return Namespace{Name: p.Name}
	}
	return Namespace{ID: p.ID, Name: p.Name}
}

// Use is a step that uses a sandbox.
type Use struct {
	// DAG is the name of the DAG of the step.
	DAG string `json:"dag"`
	// Run is the root DAG run of the run of the step.
	Run  ir.DAGRunRef `json:"run"`
	Step string       `json:"step"`
}
