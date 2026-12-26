// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// The built-in defaults of a sandbox that Dagu makes, for a key that its
// description leaves out and whose default the host does not set (Spec
// 117, "Configuration").
const (
	DefaultImage        = "node:26"
	DefaultCPUs         = 2
	DefaultMemory int64 = 4 << gibibyteShift
	DefaultDisk   int64 = 20 << gibibyteShift
)

// MinMemory is the least memory on which a sandbox starts on every host.
// The VM on a Mac needs it for its kernel and init.
const MinMemory int64 = 64 << mebibyteShift

// CheckImage checks an image reference as the key image takes it, once its
// references resolve: a text that is not empty.
func CheckImage(ref string) error {
	if strings.TrimSpace(ref) == "" {
		return errors.New("must be a text that is not empty")
	}
	return nil
}

// CheckCPUs checks a number of CPUs as the key cpus takes it: a whole
// number from 1 to 2147483647, which fits an int on every platform.
func CheckCPUs(cpus int64) error {
	switch {
	case cpus < 1:
		return fmt.Errorf("must be at least 1, got %d", cpus)
	case cpus > math.MaxInt32:
		return fmt.Errorf("%d is too large", cpus)
	}
	return nil
}

// CheckMemory checks bytes of memory as the key memory takes them: at
// least MinMemory.
func CheckMemory(memory int64) error {
	if memory < MinMemory {
		return fmt.Errorf("must be at least %s, got %s", FormatSize(MinMemory), FormatSize(memory))
	}
	return nil
}
