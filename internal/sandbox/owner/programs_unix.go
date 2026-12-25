// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// programs are the programs that run sandboxes.
type programs interface {
	// Paths returns the paths of the programs that Verify reads.
	Paths() ([]string, error)
	// Verify checks that each program is the one of the release of this
	// process. It reads every program.
	Verify() error
}

// verifier remembers the stamp of the programs that it verified last.
type verifier struct {
	mu    sync.Mutex
	stamp string
}

// verified is the verifier of this process.
var verified verifier

// errProgramsChanged is the error of a check during which a program
// changed, so that the stamp may not be that of the programs that passed.
var errProgramsChanged = errors.New("the programs that run sandboxes changed while Dagu verified them; try again")

// verify verifies p, unless its programs still have the stamp known or the
// one that v verified last, and returns their stamp. So a process that
// opens many sandboxes reads the programs once, and an owner does not read
// them again after the dagu that asked for the sandbox did.
func (v *verifier) verify(p programs, known string) (string, error) {
	paths, err := p.Paths()
	if err != nil {
		return "", err
	}
	stamp, err := stampOf(paths)
	if err != nil {
		// Verify tells which program is missing.
		if verr := p.Verify(); verr != nil {
			return "", verr
		}
		return "", err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if stamp == known || stamp == v.stamp {
		return stamp, nil
	}
	if err := p.Verify(); err != nil {
		return "", err
	}
	if after, err := stampOf(paths); err != nil || after != stamp {
		return "", errProgramsChanged
	}
	v.stamp = stamp
	return stamp, nil
}

// stampOf identifies the files at paths, or those that symbolic links
// there lead to, as they are: a file that is replaced has another device
// or inode, and a write or a change of mode sets its change time.
func stampOf(paths []string) (string, error) {
	var b strings.Builder
	for _, path := range paths {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			return "", fmt.Errorf("stat %s: %w", path, err)
		}
		fmt.Fprintf(&b, "%d:%d:%d:%d.%d;", st.Dev, st.Ino, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
	}
	return b.String(), nil
}

// desktopApp is the executable of Dagu Desktop, beside which the app ships
// a dagu on Linux.
const desktopApp = "dagu-desktop"

// installCommand installs Dagu with the programs that run sandboxes.
const installCommand = "curl -fsSL https://raw.githubusercontent.com/dagucloud/dagu/main/scripts/installer.sh | bash"

// programsFix returns how to get the programs p of the release of build,
// the build of this process, beside its executable exe, in the words of
// method, the install of exe (Spec 117, "Hosts").
func programsFix(exe, build string, p programs, method upgrade.InstallMethod) string {
	at, err := goBuildID(exe)
	switch {
	case err == nil && at != build, errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("%s is no longer the dagu that this process runs, as after an upgrade. Restart Dagu.", exe)
	case slices.Contains(strings.Split(filepath.ToSlash(exe), "/"), "node_modules"):
		return "The npm package of Dagu does not carry them. Install Dagu with the installer script, which does:\n" + installCommand
	case runtime.GOOS == "linux" && (method == upgrade.InstallMethodDesktop || method == upgrade.InstallMethodManagedCopy ||
		fileutil.IsFile(filepath.Join(filepath.Dir(exe), desktopApp))):
		return "Dagu Desktop on Linux does not carry them. Install Dagu with the installer script, which does, to run sandboxed steps:\n" + installCommand
	}
	if _, err := p.Paths(); err != nil {
		// A build from source, since every release pins the digests of its
		// programs. The error of Paths names make sandbox.
		return "Or install Dagu with the installer script, which carries them:\n" + installCommand
	}
	switch method {
	case upgrade.InstallMethodDesktop, upgrade.InstallMethodManagedCopy:
		if fileutil.FileExists(filepath.Join(filepath.Dir(exe), sandbox.ProgramsDir)) {
			// A copy that Dagu Desktop made for its runs, which its
			// service checks when it starts.
			return "Quit Dagu Desktop and open it again, which copies them anew for its runs."
		}
		return "The command line tool of Dagu Desktop does not carry them. Start the DAG with dagu enqueue, or in Dagu Desktop, whose runs have them."
	case upgrade.InstallMethodHomebrew:
		return "Install Dagu again with them: brew reinstall dagu"
	case upgrade.InstallMethodApt:
		return "Install the package of Dagu again with them: sudo apt-get install --reinstall dagu"
	case upgrade.InstallMethodDnf:
		return "Install the package of Dagu again with them: sudo dnf reinstall dagu"
	case upgrade.InstallMethodContainer:
		return "Pull the image of this release of Dagu again, which carries them."
	case upgrade.InstallMethodSnap, upgrade.InstallMethodGoInstall:
		return "This install of Dagu does not carry them. Install Dagu with the installer script, which does:\n" + installCommand
	case upgrade.InstallMethodBinary, upgrade.InstallMethodUnknown:
		// The installer script, or a release archive.
	}
	return "Install the latest release of Dagu with them: dagu upgrade --force"
}
