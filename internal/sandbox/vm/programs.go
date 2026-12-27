// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"math"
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

// ProgramsBeside returns the folder of programs beside the executable at
// exe.
func ProgramsBeside(exe string) Programs {
	return Programs{Dir: filepath.Join(filepath.Dir(exe), sandbox.ProgramsDir)}
}

// Helper returns the path of the helper.
func (p Programs) Helper() string { return filepath.Join(p.Dir, helperFile) }

// Kernel returns the path of the guest kernel.
func (p Programs) Kernel() string { return filepath.Join(p.Dir, kernelFile) }

// Initrd returns the path of the initial RAM disk.
func (p Programs) Initrd() string { return filepath.Join(p.Dir, initrdFile) }

// Paths returns the paths of the programs that Verify reads, or the error
// of Verify when this build pins no digests of them.
func (p Programs) Paths() ([]string, error) {
	files, err := p.pinned()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.path)
	}
	return paths, nil
}

// Verify checks that each program is in the folder and is the one of this
// release. It reads every program.
func (p Programs) Verify() error {
	o, err := p.Open()
	if err != nil {
		return err
	}
	defer o.Close()
	return o.Verify()
}

// Open opens the helper, the guest kernel, and the initial RAM disk. It
// fails when one is missing.
func (p Programs) Open() (*Opened, error) {
	files, err := p.pinned()
	if err != nil {
		return nil, err
	}
	o := &Opened{dir: p.Dir}
	var errs []error
	for _, f := range files {
		file, err := sandbox.OpenProgram(f.path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		o.files = append(o.files, openedFile{File: file, digest: f.digest})
	}
	if len(errs) > 0 {
		o.Close()
		return nil, programsError(p.Dir, errs)
	}
	return o, nil
}

// Opened are the helper, the guest kernel, and the initial RAM disk of a
// folder of programs, open, which Start runs as they were when they were
// opened.
type Opened struct {
	dir string
	// files are the helper, the kernel, and the RAM disk, in that order.
	files []openedFile
}

// openedFile is an opened program, with the digest that this build pins
// for it.
type openedFile struct {
	*os.File
	digest string
}

// Verify checks that each opened program is the one of this release. It
// reads every program.
func (o *Opened) Verify() error {
	var errs []error
	for _, f := range o.files {
		if err := sandbox.CheckDigest(io.NewSectionReader(f, 0, math.MaxInt64), f.Name(), f.digest); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return programsError(o.dir, errs)
	}
	return nil
}

// Close closes the programs.
func (o *Opened) Close() {
	for _, f := range o.files {
		_ = f.Close()
	}
}

// programsError is the error of programs in dir that are missing, or of
// another release.
func programsError(dir string, errs []error) error {
	return fmt.Errorf("dagu runs sandboxes only with the programs of its own release, in %s: %s",
		dir, strings.ReplaceAll(errors.Join(errs...).Error(), "\n", "; "))
}

// pinnedFile is a program, with the digest that this build pins for it.
type pinnedFile struct {
	path, digest string
}

// pinned returns the programs, with the digests that this build pins.
func (p Programs) pinned() ([]pinnedFile, error) {
	if helperSHA256 == "" || initrdSHA256 == "" {
		return nil, errors.New("this build of dagu does not pin the digests of the helper and the RAM disk of sandbox VMs; build it with make sandbox")
	}
	kernel, err := kernelDigest()
	if err != nil {
		return nil, err
	}
	return []pinnedFile{
		{p.Helper(), helperSHA256},
		{p.Kernel(), kernel},
		{p.Initrd(), initrdSHA256},
	}, nil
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
