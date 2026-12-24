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
	f, err := OpenVerified(path, want)
	if err != nil {
		return err
	}
	return f.Close()
}

// OpenVerified opens the file at path for reading, and checks that it has
// the SHA-256 digest want, in hex. The file that it returns is the one that
// it checked, also once another file replaced it at path.
func OpenVerified(path, want string) (*os.File, error) {
	f, err := os.Open(path) //nolint:gosec // a program that runs sandboxes
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s is missing", path)
		}
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		_ = f.Close()
		return nil, fmt.Errorf("%s has the digest %s instead of %s", path, got, want)
	}
	return f, nil
}
