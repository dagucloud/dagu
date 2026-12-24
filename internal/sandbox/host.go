// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// ProgramsDir is the name of the folder beside the executable of Dagu that
// holds the programs that run sandboxes (Spec 117, "Hosts").
const ProgramsDir = "dagu-sandbox"

// HostError is the error of a host that cannot start a sandbox.
type HostError struct {
	Missing []Need
}

// Need is something that a host lacks to start a sandbox, and how to add
// it.
type Need struct {
	What string
	// Fix is what to run, or to change, to add it.
	Fix string
}

func (e *HostError) Error() string {
	var b strings.Builder
	b.WriteString("this host cannot start a sandbox:")
	for _, n := range e.Missing {
		fmt.Fprintf(&b, "\n- %s\n  %s", n.What, strings.ReplaceAll(n.Fix, "\n", "\n  "))
	}
	return b.String()
}

// VerifyFile checks that the file at path has the SHA-256 digest want, in
// hex.
func VerifyFile(path, want string) error {
	f, err := os.Open(path) //nolint:gosec // a program that runs sandboxes
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s is missing", path)
		}
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s has the digest %s instead of %s", path, got, want)
	}
	return nil
}

// FormatSize writes n bytes as the key sandbox takes a size, in MiB or GiB,
// with a decimal place when n is not a whole number of them.
func FormatSize(n int64) string {
	const mib, gib = 1 << 20, 1 << 30
	switch {
	case n%gib == 0:
		return strconv.FormatInt(n/gib, 10) + "GiB"
	case n >= gib:
		return strconv.FormatFloat(float64(n)/gib, 'f', 1, 64) + "GiB"
	case n%mib == 0:
		return strconv.FormatInt(n/mib, 10) + "MiB"
	default:
		return strconv.FormatFloat(float64(n)/mib, 'f', 1, 64) + "MiB"
	}
}
