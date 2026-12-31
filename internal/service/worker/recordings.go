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

// RemoteNamespace is a namespace that a worker of this host runs DAGs of, but
// that the namespace registry of this host does not hold. Its recordings and
// browser profiles have a directory of their own, named by its ID.
type RemoteNamespace struct {
	// ID is the ID of the namespace.
	ID string
	// Name is the name that the coordinator sent, or empty when it sent none.
	Name string
}

// RemoteNamespaces returns the RemoteNamespaces that have a directory of
// recordings in the data directory dataDir.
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

// RecordingsDir returns the directory, in the data directory dataDir, of the
// recordings of ns's own DAGs, or of its library DAGs when library is set.
// The one of its own DAGs is also the data directory of ns.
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

// keepName writes the name of ns beside its recordings in dataDir, unless it
// is there already.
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

// runDirs returns the directory of the recordings of the task's runs and the
// data directory of their namespace (see runtime.Context.NamespaceDataDir).
// name is the name of their namespace that the coordinator sent.
//
// A worker that shares the data directory of the server finds the namespace in
// the registry, and uses the directories that the server uses. Any other
// worker uses those of a RemoteNamespace, and keeps the name there for the
// commands on this host. Without it, those commands take only the ID.
func (h *remoteTaskHandler) runDirs(ctx context.Context, name string) (recordings, namespaceData string, err error) {
	if h.namespace.ID == "" {
		return h.registeredDirs(namespace.DefaultName)
	}
	registered, err := h.namespaceRegistry.GetByID(ctx, h.namespace.ID)
	switch {
	case err == nil:
		return h.registeredDirs(registered.Name)
	case !errors.Is(err, namespace.ErrNotFound):
		return "", "", fmt.Errorf("look up namespace %s in the registry of this host: %w", h.namespace.ID, err)
	}
	dataDir := h.config.Paths.DataDir
	remote := RemoteNamespace{ID: h.namespace.ID, Name: name}
	if err := remote.keepName(dataDir); err != nil {
		logger.Warn(ctx, "Failed to keep the name of a namespace beside its recordings; commands on this host find them by its ID",
			slog.String("namespace", h.namespace.ID), tag.Name(name), tag.Error(err))
	}
	return remote.RecordingsDir(dataDir, h.namespace.Library), remote.RecordingsDir(dataDir, false), nil
}

// registeredDirs is runDirs for the namespace called name in the registry of
// this host.
func (h *remoteTaskHandler) registeredDirs(name string) (recordings, namespaceData string, err error) {
	if recordings, err = h.config.RecordingsDir(name, h.namespace.Library); err != nil {
		return "", "", err
	}
	namespaceData, err = h.config.RecordingsDir(name, false)
	return recordings, namespaceData, err
}
