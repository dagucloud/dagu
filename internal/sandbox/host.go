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
	// Unsupported tells that this dagu never starts a sandbox on this host,
	// whatever the host adds, as on Windows. Missing then says why.
	Unsupported bool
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

// OpenProgram opens the program at path to read. Its error says when the
// program is missing.
func OpenProgram(path string) (*os.File, error) {
	f, err := os.Open(path) //nolint:gosec // a program that runs sandboxes
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is missing", path)
	}
	return f, err
}

// VerifyFile checks that the program at path has the SHA-256 digest want,
// in hex.
func VerifyFile(path, want string) error {
	f, err := OpenProgram(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return CheckDigest(f, path, want)
}

// CheckDigest reads r, the content of the program at path, to its end, and
// checks that it has the SHA-256 digest want, in hex.
func CheckDigest(r io.Reader, path, want string) error {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s has the digest %s instead of %s", path, got, want)
	}
	return nil
}
