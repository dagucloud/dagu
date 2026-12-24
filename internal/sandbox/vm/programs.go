// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// The programs of the VM in the folder of programs.
const (
	helperFile = "dagu-sandbox-vm"
	kernelFile = "vm-kernel"
	initrdFile = "vm-initrd"
)

// kernelSums names the digests of the guest kernel that CI builds and
// publishes, in the format of sha256sum.
//
//go:embed kernel/SHA256SUMS
var kernelSums string

// helperSHA256 and initrdSHA256 are the digests of the helper and of the
// initial RAM disk of this release in hex. The build that makes them sets
// them:
//
//	-ldflags "-X github.com/dagucloud/dagu/v2/internal/sandbox/vm.helperSHA256=<digest>"
var helperSHA256, initrdSHA256 string

// Programs is the folder of the programs that run the VM: the helper, the
// guest kernel, and the initial RAM disk.
type Programs struct {
	Dir string
}

// FindPrograms returns the folder of programs beside the executable of this
// process.
func FindPrograms() (Programs, error) {
	exe, err := os.Executable()
	if err != nil {
		return Programs{}, fmt.Errorf("find the executable of this process: %w", err)
	}
	return Programs{Dir: filepath.Join(filepath.Dir(exe), sandbox.ProgramsDir)}, nil
}

// Helper returns the path of the helper.
func (p Programs) Helper() string { return filepath.Join(p.Dir, helperFile) }

// Kernel returns the path of the guest kernel.
func (p Programs) Kernel() string { return filepath.Join(p.Dir, kernelFile) }

// Initrd returns the path of the initial RAM disk.
func (p Programs) Initrd() string { return filepath.Join(p.Dir, initrdFile) }

// Verify checks that each program is in the folder and is the one of this
// release. It reads every program.
func (p Programs) Verify() error {
	if helperSHA256 == "" || initrdSHA256 == "" {
		return errors.New("this build of dagu does not pin the digests of the helper and the RAM disk of sandbox VMs; build it with make sandbox")
	}
	kernel, err := kernelDigest()
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range []struct{ path, digest string }{
		{p.Helper(), helperSHA256},
		{p.Kernel(), kernel},
		{p.Initrd(), initrdSHA256},
	} {
		if err := sandbox.VerifyFile(f.path, f.digest); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("dagu runs sandboxes only with the programs of its own release, in %s: %s. "+
			"A dagu binary that was installed alone lacks them; make sandbox builds them beside a dagu built from source",
			p.Dir, strings.ReplaceAll(errors.Join(errs...).Error(), "\n", "; "))
	}
	return nil
}

// kernelDigest returns the digest of the guest kernel in kernelSums.
func kernelDigest() (string, error) {
	for line := range strings.Lines(kernelSums) {
		if digest, name, ok := strings.Cut(strings.TrimSpace(line), "  "); ok && name == "kernel" {
			return digest, nil
		}
	}
	return "", errors.New("the build of dagu names no digest of the guest kernel")
}
