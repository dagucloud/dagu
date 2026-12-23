// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package license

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

const serverIDFile = "server_id"

// HasServerID reports whether the license directory has a server ID, so that
// GetOrCreateServerID creates none.
func HasServerID(licenseDir string) bool {
	return fileutil.FileExists(filepath.Join(licenseDir, serverIDFile))
}

// GetOrCreateServerID reads the server ID from the license directory, and
// returns it in lowercase, the one form that Dagu Cloud accepts in an issuer.
// If the file does not exist, it generates a new UUID v7 and persists it.
// Processes that create the file at once all get the ID of the first.
func GetOrCreateServerID(licenseDir string) (string, error) {
	if err := fileutil.MkdirAllDurable(licenseDir, 0700); err != nil {
		return "", fmt.Errorf("failed to create license directory: %w", err)
	}

	idPath := filepath.Join(licenseDir, serverIDFile)
	data, err := fileutil.ReadFile(idPath)
	if errors.Is(err, fs.ErrNotExist) {
		var id string
		if id, err = createServerID(idPath); !errors.Is(err, fs.ErrExist) {
			return id, err
		}
		// Another process created the file first.
		data, err = fileutil.ReadFile(idPath)
	}
	if err != nil {
		return "", fmt.Errorf("failed to read server ID: %w", err)
	}

	id := strings.TrimSpace(string(data))
	parsed, err := uuid.Parse(id)
	if err != nil {
		return regenerateServerID(idPath)
	}
	return parsed.String(), nil
}

// createServerID writes a new server ID to idPath and returns it. It returns an
// error satisfying fs.ErrExist when the file exists.
func createServerID(idPath string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("failed to generate server ID: %w", err)
	}
	if err := fileutil.WriteFileAtomicExclusive(idPath, []byte(id.String()), 0600); err != nil {
		return "", fmt.Errorf("failed to write server ID: %w", err)
	}
	return id.String(), nil
}

// regenerateServerID generates a new server ID and writes it to the given path,
// overwriting any existing content. Used when the file exists but is empty or
// contains invalid (non-UUID) data.
func regenerateServerID(idPath string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("failed to generate server ID: %w", err)
	}

	dir := filepath.Dir(idPath)
	tmp, err := os.CreateTemp(dir, ".server_id-*.tmp")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) //nolint:errcheck // best-effort cleanup on error

	if _, err := tmp.WriteString(id.String()); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("failed to write server ID: %w", err)
	}
	if err := fileutil.Sync(tmp); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("failed to sync server ID file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("failed to close server ID file: %w", err)
	}
	if err := os.Chmod(tmpName, 0600); err != nil {
		return "", fmt.Errorf("failed to set permissions on server ID file: %w", err)
	}
	if err := os.Rename(tmpName, idPath); err != nil {
		return "", fmt.Errorf("failed to rename server ID file: %w", err)
	}

	return id.String(), nil
}
