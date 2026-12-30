// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// RemoteNamespace is a namespace of runs on a worker of this host that the
// registry of the host does not hold. Its runs keep their recordings in a
// directory of its own, by its ID.
type RemoteNamespace struct {
	// ID is the ID of the namespace.
	ID string
	// Name is the name that the coordinator gave with the runs, or empty when
	// none did.
	Name string
}

// RemoteNamespaces returns the RemoteNamespaces whose runs keep recordings in
// the data directory dataDir.
func RemoteNamespaces(dataDir string) ([]RemoteNamespace, error) {
	entries, err := os.ReadDir(dataDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var namespaces []RemoteNamespace
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), namespaceDirPrefix)
		if !ok || !entry.IsDir() {
			continue
		}
		name, err := fileutil.ReadFile(filepath.Join(dataDir, entry.Name(), remoteNameFile))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		namespaces = append(namespaces, RemoteNamespace{ID: id, Name: string(name)})
	}
	return namespaces, nil
}

// RecordingsDir returns the directory in the data directory dataDir of the
// recordings of the runs of ns's own DAGs, or of its library DAGs when
// library is set.
func (ns RemoteNamespace) RecordingsDir(dataDir string, library bool) string {
	dir := filepath.Join(dataDir, namespaceDirPrefix+ns.ID)
	if library {
		dir = filepath.Join(dir, libraryDirName)
	}
	return dir
}

// remoteNameFile is the file beside the recordings of a RemoteNamespace that
// keeps its name.
const remoteNameFile = "@name"

// keepName writes the name of ns beside its recordings in dataDir, unless
// they have it already.
func (ns RemoteNamespace) keepName(dataDir string) error {
	path := filepath.Join(ns.RecordingsDir(dataDir, false), remoteNameFile)
	if ns.Name == "" || fileutil.FileExists(path) {
		return nil
	}
	if err := fileutil.MkdirAllDurable(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomicExclusive(path, []byte(ns.Name), 0o600); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// recordingsDir returns the directory of the recordings of the task's runs,
// whose namespace the coordinator called name. A namespace that the registry
// of this host holds, as when the worker shares the server's data directory,
// keeps them where the server's runs do. Another is a RemoteNamespace, whose
// name commands on this host find beside its recordings when it can be kept
// there, and its ID otherwise.
func (h *remoteTaskHandler) recordingsDir(ctx context.Context, name string) (string, error) {
	if h.namespace.ID == "" {
		return h.config.RecordingsDir(namespace.DefaultName, h.namespace.Library)
	}
	registered, err := h.namespaceRegistry.GetByID(ctx, h.namespace.ID)
	switch {
	case err == nil:
		return h.config.RecordingsDir(registered.Name, h.namespace.Library)
	case !errors.Is(err, namespace.ErrNotFound):
		return "", fmt.Errorf("look up namespace %s in the registry of this host: %w", h.namespace.ID, err)
	}
	remote := RemoteNamespace{ID: h.namespace.ID, Name: name}
	if err := remote.keepName(h.config.Paths.DataDir); err != nil {
		logger.Warn(ctx, "Failed to keep the name of a namespace beside its recordings; commands on this host find them by its ID",
			slog.String("namespace", h.namespace.ID), tag.Name(name), tag.Error(err))
	}
	return remote.RecordingsDir(h.config.Paths.DataDir, h.namespace.Library), nil
}
