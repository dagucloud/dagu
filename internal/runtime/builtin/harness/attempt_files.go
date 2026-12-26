// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
)

var _ agentcli.Files = (*attemptFiles)(nil)

// attemptFiles makes the folders and files of one attempt of a CLI, which
// end with the attempt: the private folder of the attempt, the files that
// the CLI reads, and the empty working directory of the CLI. It implements
// agentcli.Files.
type attemptFiles struct {
	// prefix starts the name of each folder, such as dagu-claude-.
	prefix string
	// home is the private folder, or "" before its first use.
	home    string
	folders []attemptFolder
	// written are the files that Private and ReadOnly wrote, which the
	// start of an agent.run CLI checks for the secrets of the run.
	written []attemptFile
}

// attemptFile is a file that Dagu wrote for the CLI of the attempt.
type attemptFile struct {
	name    string
	content []byte
}

// attemptFolder is a folder of the attempt with the func that removes it.
type attemptFolder struct {
	path   string
	remove func() error
}

// newAttemptFiles returns the files of an attempt of cfg. Their folders take
// the name of a built-in CLI, and "harness" for an entry of harnesses, whose
// name can be any text.
func newAttemptFiles(cfg providerConfig) *attemptFiles {
	name := "harness"
	if cfg.cli != nil {
		name = cfg.cli.Name
	}
	return &attemptFiles{prefix: "dagu-" + name + "-"}
}

// Home returns the private folder of the attempt, which only the user of the
// CLI can use. The first call makes it.
func (f *attemptFiles) Home() (string, error) {
	if f.home != "" {
		return f.home, nil
	}
	dir, err := f.newDir(f.prefix)
	if err != nil {
		return "", fmt.Errorf("make the private folder of the CLI: %w", err)
	}
	f.home = dir
	return dir, nil
}

// Private implements agentcli.Files.
func (f *attemptFiles) Private(name string, content []byte) (string, error) {
	home, err := f.Home()
	if err != nil {
		return "", err
	}
	path, err := writePrivateFile(home, name, content)
	if err != nil {
		return "", err
	}
	f.written = append(f.written, attemptFile{name: name, content: content})
	return path, nil
}

// ReadOnly implements agentcli.Files. Each file gets a new folder.
func (f *attemptFiles) ReadOnly(name string, content []byte) (string, error) {
	dir, err := f.newDir(f.prefix)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o400); err != nil {
		return "", err
	}
	f.written = append(f.written, attemptFile{name: name, content: content})
	return path, nil
}

// EmptyDir returns a new empty folder of the attempt that the CLI can use as
// its working directory.
func (f *attemptFiles) EmptyDir() (string, error) {
	dir, err := f.newDir(f.prefix + "work-")
	if err != nil {
		return "", fmt.Errorf("make the working directory of the CLI: %w", err)
	}
	return dir, nil
}

// newDir makes a new private temp folder named with pattern, which close
// removes.
func (f *attemptFiles) newDir(pattern string) (string, error) {
	dir, remove, err := newTempDir(pattern)
	if err != nil {
		return "", err
	}
	f.folders = append(f.folders, attemptFolder{path: dir, remove: remove})
	return dir, nil
}

// shares returns the folders of the attempt, for a CLI that runs in a
// sandbox.
func (f *attemptFiles) shares() []client.Share {
	shares := make([]client.Share, len(f.folders))
	for i, folder := range f.folders {
		shares[i] = client.Share{Path: folder.path}
	}
	return shares
}

// holding returns the folder of the attempt that holds path, or "" when none
// does.
func (f *attemptFiles) holding(path string) string {
	for _, folder := range f.folders {
		if rel, err := filepath.Rel(folder.path, path); err == nil && filepath.IsLocal(rel) {
			return folder.path
		}
	}
	return ""
}

// close removes each folder of the attempt, and names in log each one that
// stays.
func (f *attemptFiles) close(log io.Writer) {
	for _, folder := range slices.Backward(f.folders) {
		if err := folder.remove(); err != nil {
			_, _ = fmt.Fprintf(log, "harness: the folder %s of the attempt was not removed: %v\n", folder.path, err)
		}
	}
	f.folders, f.home, f.written = nil, "", nil
}

// writePrivateFile writes content to the new file name, a slash path in dir,
// with the mode 0600, makes the missing folders of name with the mode 0700,
// and returns the path of the file. The write fails, and follows no link out
// of dir, when name exists or leaves dir.
func writePrivateFile(dir, name string, content []byte) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	rel := filepath.FromSlash(name)
	parts := strings.Split(filepath.Dir(rel), string(filepath.Separator))
	for i := range parts {
		folder := filepath.Join(parts[:i+1]...)
		if folder == "." {
			continue
		}
		if err := root.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	file, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(content)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	return filepath.Join(dir, rel), nil
}
