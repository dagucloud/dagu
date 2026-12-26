// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// Sandbox describes the sandbox that a step runs in (Spec 117).
type Sandbox struct {
	// Name is the name under which steps share the sandbox. It is empty for a
	// sandbox of the DAG run.
	Name string `json:"name,omitempty"`
	// Image is the reference of the OCI image that holds the sandbox's files,
	// or empty when the description names none.
	Image string `json:"image,omitempty"`
	// Setup is the script that installs tools in the sandbox once, as
	// written, or empty (Spec 117, "Setup").
	Setup string `json:"setup,omitempty"`
	// Exclude lists the names and the paths of the folders of the working
	// directory that are not shared. It is nil for the default of the host
	// that runs the step, and empty for none.
	Exclude []string `json:"exclude,omitzero"`
	// Network lists the only destinations that the sandbox reaches. It is nil
	// for the Internet, and empty for none.
	Network []string `json:"network,omitzero"`
	// CPUs, Memory, and Disk are the sizes of the sandbox: the CPUs that it
	// can use, and the bytes of memory that it can use and of space for what
	// it writes to its own files. Each is 0 where the description leaves it
	// out, and a named sandbox then keeps the size that it has.
	CPUs   int   `json:"cpus,omitempty"`
	Memory int64 `json:"memory,omitempty"`
	Disk   int64 `json:"disk,omitempty"`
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
