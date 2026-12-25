// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gvisor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// Version is the release of gVisor that this release of Dagu runs.
const Version = "20261223.0"

const (
	runscFile = "runsc"
	initFile  = "init"
)

// File is a program in the folder of programs, with the SHA-256 digest that
// this release pins for it.
type File struct {
	// Path is the path of the file in the folder, with slashes.
	Path string
	// SHA256 is the digest of the file in hex.
	SHA256 string
}

// gvisorFiles are the files of the gVisor release that Dagu runs, by CPU
// architecture. Runsc runs the ones in gvisor-bin.
//
// The runsc and gvisor_sentry of this release are built with Go 1.27.4,
// which has five flaws that Go 1.27.5 fixes. They ship in the packages for
// Linux, where no scan reports them, and do not reach Dagu:
// CVE-2026-97044, CVE-2026-97048, CVE-2026-97049 and CVE-2026-97053 are in
// net/http and mime/multipart, which the binaries do not link, and
// CVE-2026-97050 is in encoding/json, which reads only files that Dagu and
// gVisor write there. Dagu ships the binaries of a release as they are and
// cannot rebuild them. Pin a release built with Go 1.27.5 or later by
// 2027-01-31, and drop this note.
var gvisorFiles = map[string][]File{
	"amd64": {
		{runscFile, "8b14e570917b88971fdb6a9b1b3d421c21a699d78d2dcba1098e2dec00b9fe45"},
		{"gvisor-bin/gvisor_sentry", "22a55feb9e8456dc3bcece506451187ee18322aa7d579a77ee80ea4ee748b4aa"},
		{"gvisor-bin/gvisor-sentry-prewarmer", "e93a0d2c15c1a9803d0b30ecc9445aca549a9fb4f01343f81031ccdee2cf9f18"},
	},
	"arm64": {
		{runscFile, "8371e114a300c8e871cde4acb6526025250ab61d416e461c8aa715cd763569ef"},
		{"gvisor-bin/gvisor_sentry", "326e94f8c015ab865764310f00fd407fe9e81479de4fcd7945d9ba85dd6b6ae9"},
		{"gvisor-bin/gvisor-sentry-prewarmer", "a6ce2cb44c06071543c1236ee13dbab56905ae2db29c4ebb3ea04bdc14e4335e"},
	},
}

// initSHA256 is the digest of the init of this release in hex. The build
// that makes the init sets it:
//
//	-ldflags "-X github.com/dagucloud/dagu/v2/internal/sandbox/gvisor.initSHA256=<digest>"
var initSHA256 string

// GVisorFiles returns the files of the gVisor release that Dagu runs on
// Linux for a CPU architecture, as GOARCH names it.
func GVisorFiles(arch string) ([]File, error) {
	files, ok := gvisorFiles[arch]
	if !ok {
		return nil, fmt.Errorf("sandboxes do not run on the CPU architecture %s; they run on amd64 and arm64", arch)
	}
	return files, nil
}

// Programs is the folder of the programs that run sandboxes: runsc, the
// files of gvisor-bin that runsc runs, and init.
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

// Runsc returns the path of runsc.
func (p Programs) Runsc() string { return filepath.Join(p.Dir, runscFile) }

// Init returns the path of init.
func (p Programs) Init() string { return filepath.Join(p.Dir, initFile) }

// Paths returns the paths of the programs that Verify reads, or the error
// of Verify when this build pins no programs for this host.
func (p Programs) Paths() ([]string, error) {
	files, err := Files()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, p.path(f))
	}
	return paths, nil
}

// Verify checks that each program is in the folder and is the one of this
// release, for the CPU architecture of this host. It reads every program.
func (p Programs) Verify() error {
	files, err := Files()
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		if err := sandbox.VerifyFile(p.path(f), f.SHA256); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return &ProgramsError{Dir: p.Dir, Err: errors.Join(errs...)}
	}
	return nil
}

// CopyTo copies each program into the folder dir, and checks that each is
// the one of this release as it reads it. The copies are on the disk once
// it returns.
func (p Programs) CopyTo(dir string) error {
	files, err := Files()
	if err != nil {
		return err
	}
	to := Programs{Dir: dir}
	for _, f := range files {
		if err := copyProgram(p.path(f), to.path(f), f.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// path returns the path of the program f in the folder.
func (p Programs) path(f File) string {
	return filepath.Join(p.Dir, filepath.FromSlash(f.Path))
}

// copyProgram copies the program at src to dst, which must not exist, and
// checks that what it copied has the SHA-256 digest want.
func copyProgram(src, dst, want string) error {
	in, err := sandbox.OpenProgram(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // a folder of programs
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755) //nolint:gosec // a program to run
	if err != nil {
		return err
	}
	err = sandbox.CheckDigest(io.TeeReader(in, out), src, want)
	if err == nil {
		err = fileutil.Sync(out)
	}
	return errors.Join(err, out.Close())
}

// Files returns the programs, with the digests that this build pins for
// the CPU architecture of this host.
func Files() ([]File, error) {
	files, err := GVisorFiles(runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	if initSHA256 == "" {
		return nil, errors.New("this build of dagu does not pin the digest of a sandbox init; build it with make sandbox")
	}
	return append(slices.Clone(files), File{Path: initFile, SHA256: initSHA256}), nil
}

// ProgramsError is the error of a folder of programs that lacks a program,
// or holds one of another release.
type ProgramsError struct {
	Dir string
	Err error
}

func (e *ProgramsError) Error() string {
	return fmt.Sprintf("dagu runs sandboxes only with the programs of its own release, gVisor %s and init, in %s: %s",
		Version, e.Dir, strings.ReplaceAll(e.Err.Error(), "\n", "; "))
}

func (e *ProgramsError) Unwrap() error { return e.Err }
