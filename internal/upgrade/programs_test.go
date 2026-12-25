// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// installers are the two ways a release gets installed over an older one:
// dagu upgrade, from the archive of the release, and place_release of
// scripts/installer.sh, from the extracted archive. Each installs the
// release extracted in the folder release over the dagu at target.
var installers = map[string]func(t *testing.T, release, target string) error{
	"dagu upgrade": func(t *testing.T, release, target string) error {
		archive := filepath.Join(t.TempDir(), "dagu_1.30.3_linux_amd64.tar.gz")
		writeArchive(t, archive, release)
		_, err := Install(context.Background(), InstallOptions{ArchivePath: archive, TargetPath: target, ExpectedVersion: "v1.30.3"})
		return err
	},
	"installer.sh": func(_ *testing.T, release, target string) error {
		// The script reads the arguments that it is sourced with.
		script := `dir=$1 release=$2 && set -- && source "$0" && DAGU_INSTALL_DIR=$dir && INSTALL_PATH=$dir/dagu && place_release "" "$release"`
		out, err := exec.Command("bash", "-c", script, "../../scripts/installer.sh", filepath.Dir(target), release).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	},
}

// TestInstallPrograms checks that an install replaces the programs of
// sandboxes beside dagu with those of the release, in the folder that holds
// them, removes those that the release lacks, and leaves files that every
// user can run or read, also under a strict umask.
func TestInstallPrograms(t *testing.T) {
	strictUmask(t)
	for name, install := range installers {
		t.Run(name, func(t *testing.T) {
			target := oldInstall(t)
			programs := filepath.Join(filepath.Dir(target), "dagu-sandbox")
			before, err := os.Stat(programs)
			require.NoError(t, err)

			require.NoError(t, install(t, newRelease(t), target))

			assert.Equal(t, map[string]string{
				"dagu":                                  "-rwxr-xr-x " + newDagu,
				"dagu-sandbox":                          "drwxr-xr-x",
				"dagu-sandbox/THIRD-PARTY-NOTICES.txt":  "-rw-r--r-- new notices",
				"dagu-sandbox/gvisor-bin":               "drwxr-xr-x",
				"dagu-sandbox/gvisor-bin/gvisor_sentry": "-rwxr-xr-x new sentry",
				"dagu-sandbox/runsc":                    "-rwxr-xr-x new runsc",
			}, tree(t, filepath.Dir(target)))
			after, err := os.Stat(programs)
			require.NoError(t, err)
			assert.True(t, os.SameFile(before, after), "the folder stays, with the files that running sandboxes keep")
		})
	}
}

// TestInstallProgramsInterrupted checks that an install that fails while it
// puts the programs in place changes neither them nor dagu, which goes in
// last, and leaves no file behind. The upgrade fails after it staged a
// program: THIRD-PARTY-NOTICES.txt comes before gvisor-bin.
func TestInstallProgramsInterrupted(t *testing.T) {
	for name, install := range installers {
		t.Run(name, func(t *testing.T) {
			target := oldInstall(t)
			// A file where the release has a folder fails its programs.
			writeFiles(t, filepath.Dir(target), map[string]testFile{"dagu-sandbox/gvisor-bin": {0o644, "in the way"}})
			before := tree(t, filepath.Dir(target))

			require.Error(t, install(t, newRelease(t), target))

			assert.Equal(t, before, tree(t, filepath.Dir(target)))
		})
	}
}

// TestInstallRejectedBinary checks that dagu upgrade changes nothing, neither
// dagu nor the programs of sandboxes, and leaves no file behind, not even a
// backup, when the dagu of the release fails or reports another version.
func TestInstallRejectedBinary(t *testing.T) {
	for name, dagu := range map[string]string{
		"fails":         "#!/bin/sh\nexit 1\n",
		"other version": "#!/bin/sh\necho 'dagu version 1.30.2'\n",
	} {
		t.Run(name, func(t *testing.T) {
			target := oldInstall(t)
			release := newRelease(t)
			writeFiles(t, release, map[string]testFile{"dagu": {0o700, dagu}})
			archive := filepath.Join(t.TempDir(), "dagu_1.30.3_linux_amd64.tar.gz")
			writeArchive(t, archive, release)
			before := tree(t, filepath.Dir(target))

			_, err := Install(context.Background(), InstallOptions{ArchivePath: archive, TargetPath: target, CreateBackup: true, ExpectedVersion: "v1.30.3"})
			require.ErrorContains(t, err, "nothing changed")

			assert.Equal(t, before, tree(t, filepath.Dir(target)))
		})
	}
}

// testFile is a file of a test, with its mode and content.
type testFile struct {
	mode    os.FileMode
	content string
}

// oldInstall writes a dagu of an older release with its programs, and
// returns the path of that dagu.
func oldInstall(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]testFile{
		"dagu":                 {0o755, "old dagu"},
		"dagu-sandbox/runsc":   {0o755, "old runsc"},
		"dagu-sandbox/retired": {0o755, "old program"},
	})
	return filepath.Join(dir, "dagu")
}

// newDagu is the dagu of the release that newRelease writes, 1.30.3.
const newDagu = "#!/bin/sh\necho 'dagu version 1.30.3'\n"

// newRelease writes the extracted archive of a release, with the modes that
// an extraction under a strict umask gives, and returns its folder.
func newRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]testFile{
		"dagu":                                  {0o700, newDagu},
		"dagu-sandbox/THIRD-PARTY-NOTICES.txt":  {0o600, "new notices"},
		"dagu-sandbox/gvisor-bin/gvisor_sentry": {0o700, "new sentry"},
		"dagu-sandbox/runsc":                    {0o700, "new runsc"},
	})
	return dir
}

// writeFiles writes files in dir, by their paths with slashes, with folders
// that every user can enter.
func writeFiles(t *testing.T, dir string, files map[string]testFile) {
	t.Helper()
	for name, f := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		for folder := filepath.Dir(path); folder != dir; folder = filepath.Dir(folder) {
			require.NoError(t, os.Chmod(folder, 0o755)) //nolint:gosec // a folder of programs
		}
		require.NoError(t, os.WriteFile(path, []byte(f.content), f.mode))
		require.NoError(t, os.Chmod(path, f.mode))
	}
}

// tree returns each file and folder in dir by its path with slashes: its
// mode, and the content of a file.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := info.Mode().String()
		if !d.IsDir() {
			content, err := os.ReadFile(path) //nolint:gosec // a file of the test
			if err != nil {
				return err
			}
			entry += " " + string(content)
		}
		got[filepath.ToSlash(rel)] = entry
		return nil
	}))
	return got
}

// writeArchive writes the files in dir to a .tar.gz archive at path, with
// their modes.
func writeArchive(t *testing.T, path, dir string) {
	t.Helper()
	file, err := os.Create(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: int64(info.Mode().Perm()), Size: info.Size()}); err != nil {
			return err
		}
		f, err := os.Open(p) //nolint:gosec // a file of the test
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return errors.Join(err, f.Close())
	}))
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	require.NoError(t, file.Close())
}

// strictUmask sets the umask of this process to 077 until the test ends.
func strictUmask(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
}
