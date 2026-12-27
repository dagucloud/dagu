// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// Host is how this host runs sandboxes.
type Host struct {
	// Dir is the folder of the sandboxes and the images of this host.
	Dir string
	// DenyNetwork holds the entries of sandbox.deny_network.
	DenyNetwork []string
	// Configured holds the settings of the host that the configuration of
	// this process sets, which come before those that a person sets with
	// SetSettings.
	Configured HostSettings
	// Namespaces tells that namespaces are on. A command that an error
	// names then names the namespace of the sandbox.
	Namespaces bool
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

// RmCommand returns the command that deletes a sandbox of ns, but its
// name, with the namespace while namespaces are on. A namespace of runs of
// a worker that the host does not hold goes by its ID, since several of
// them can share a name.
func RmCommand(ns Namespace, namespaces bool) string {
	switch {
	case !namespaces:
		return "dagu sandbox rm"
	case ns.Remote:
		return "dagu sandbox rm --namespace " + ns.ID
	}
	return "dagu sandbox rm --namespace " + ns.Name
}

// Use is a step that uses a sandbox.
type Use struct {
	// DAG is the name of the DAG of the step.
	DAG string `json:"dag"`
	// Run is the root DAG run of the run of the step.
	Run  ir.DAGRunRef `json:"run"`
	Step string       `json:"step"`
}
