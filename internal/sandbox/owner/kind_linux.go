// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
)

// selfExe runs the executable of this process, also after a new release
// replaced its file.
const selfExe = "/proc/self/exe"

// gvisorKind runs gVisor sandboxes.
type gvisorKind struct {
	programs gvisor.Programs
	// pinned is true once the owner pinned the programs. Only the loop of
	// the owner starts sandboxes, so it needs no lock.
	pinned bool
}

func newKind() (kind, error) {
	programs, err := gvisor.FindPrograms()
	if err != nil {
		return nil, err
	}
	return &gvisorKind{programs: programs}, nil
}

func (k *gvisorKind) check() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return gvisor.Check(k.programs, exe)
}

func (*gvisorKind) ownerCmd() *exec.Cmd {
	cmd := exec.Command(selfExe, OwnerCommand)
	cmd.SysProcAttr = gvisor.OwnerAttr()
	return cmd
}

func (*gvisorKind) build() (string, error) {
	return goBuildID(selfExe)
}

// start pins the programs at the first start, since an upgrade can replace
// them while the owner runs, and its sandboxes keep the programs of its
// release. Each later start checks the pinned files again, which a write
// in place, unlike an upgrade, changes. A start that finds programs of
// another release fails.
func (k *gvisorKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	check := k.programs.Pin
	if k.pinned {
		check = k.programs.Verify
	}
	if err := check(); err != nil {
		return nil, err
	}
	k.pinned = true
	return gvisor.Start(ctx, gvisor.Config{
		Programs: k.programs,
		Dir:      cfg.Dir,
		RootFS:   cfg.RootFS,
		CPUs:     cfg.CPUs,
		Memory:   cfg.Memory,
		Disk:     cfg.Disk,
		Log:      cfg.Log,
		OnLimit: func(l gvisor.Limit) {
			cfg.OnLimit(limit{Group: l.Group, Ended: l.Ended, Text: l.Text})
		},
	})
}

// goBuildID returns the Go build ID of the executable at path, which the
// Go linker keeps in an ELF note.
func goBuildID(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	section := f.Section(".note.go.buildid")
	if section == nil {
		return "", fmt.Errorf("%s has no Go build ID", path)
	}
	note, err := section.Data()
	if err != nil {
		return "", err
	}
	// A note is the sizes of its name and its description, its type, the
	// name "Go\x00\x00", and the description, the build ID.
	const header = 12
	if len(note) < header {
		return "", errors.New("the Go build ID note is too short")
	}
	order := f.ByteOrder
	nameSize, descSize := order.Uint32(note), order.Uint32(note[4:])
	start := header + (uint64(nameSize)+3)&^3
	if nameSize != 4 || start+uint64(descSize) > uint64(len(note)) || descSize == 0 {
		return "", errors.New("the Go build ID note is malformed")
	}
	return string(note[start : start+uint64(descSize)]), nil
}
