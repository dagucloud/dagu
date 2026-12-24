// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Pin puts the folder of from, a copy of the programs that no upgrade
// replaces, at the folder of p for the life of this process, so that runsc
// and init run from the paths that AppArmor profiles name. A copy is needed
// because runsc finds gvisor-bin beside the path of its own file, and a
// sandbox mounts init, and neither works with a file that a rename
// replaced. Pin mounts over the folder, so the process needs a mount
// namespace of its own, as an owner has.
func (p Programs) Pin(from Programs) error {
	if err := unix.Mount(from.Dir, p.Dir, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s at %s: %w", from.Dir, p.Dir, err)
	}
	return nil
}
