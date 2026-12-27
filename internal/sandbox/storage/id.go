// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// ID returns the ID of the folder of the sandboxes of h, which the first
// call makes. Every process that shares the folder gets the same ID, also
// after a restart, so that the ID tells the sandboxes of one folder from
// those of another (Spec 117, "Workers"). The ID names the folder and not
// the machine: machines that share it, as on a shared volume, get one ID.
func (h Host) ID() (string, error) {
	path := filepath.Join(h.Dir, idFile)
	id, err := readID(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	if err := os.MkdirAll(h.Dir, dirMode); err != nil {
		return "", err
	}
	id = uuid.NewString()
	err = fileutil.WriteFileAtomicExclusive(path, []byte(id+"\n"), fileMode)
	switch {
	case errors.Is(err, fs.ErrExist):
		// Another process made the ID first.
		return readID(path)
	case err != nil:
		return "", err
	}
	return id, nil
}

// readID reads the ID in the file at path.
func readID(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // in the folder of the sandboxes
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return "", fmt.Errorf("%s holds no ID of the sandboxes of a host: %q", path, id)
	}
	return id, nil
}
