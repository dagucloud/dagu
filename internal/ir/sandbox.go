// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// Sandbox describes the sandbox that a step runs in (Spec 117).
type Sandbox struct {
	// Name is the name under which steps share the sandbox. It is empty for a
	// sandbox of the DAG run.
	Name string `json:"name,omitempty"`
	// Image is the reference of the OCI image that holds the sandbox's files.
	// It is empty when the description names none: a named sandbox is then
	// used with the image that it has, and a sandbox is made from
	// sandbox.DefaultImage.
	Image string `json:"image,omitempty"`
	// Exclude lists the folders of the working directory that are not shared.
	Exclude []string `json:"exclude,omitempty"`
	// Network lists the only destinations that the sandbox reaches. It is nil
	// for the Internet, and empty for none.
	Network []string `json:"network,omitzero"`
	// CPUs is the number of CPUs that the sandbox can use.
	CPUs int `json:"cpus,omitempty"`
	// Memory is the memory that the sandbox can use, in bytes.
	Memory int64 `json:"memory,omitempty"`
	// Disk is the space for what the sandbox writes to its own files, in bytes.
	Disk int64 `json:"disk,omitempty"`
}

// Sandboxed reports whether the step runs in a sandbox, its own or the DAG's.
func (s Step) Sandboxed() bool {
	return s.Sandbox != nil || s.InheritsSandbox
}

// HasSandboxedStep reports whether a step of d, a handler, or a step in the
// body of a foreach step runs in a sandbox.
func (d *DAG) HasSandboxedStep() bool {
	found := false
	d.walkSteps(func(step *Step) {
		found = found || step.Sandboxed()
	})
	return found
}
