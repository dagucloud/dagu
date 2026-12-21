// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/inventory"
)

// InventoryStore is the part of a namespace's node inventories that a pull
// changes to match the repository's inventory file.
type InventoryStore interface {
	List(ctx context.Context) ([]inventory.Stored, error)
	Import(ctx context.Context, invs []inventory.Inventory, opts inventory.ImportOptions) (inventory.ImportResult, error)
}

// ServiceOption configures a Service.
type ServiceOption func(*serviceImpl)

// WithInventories gives a pull the node inventories it makes match the file
// that Config.InventoryPath names.
func WithInventories(store InventoryStore) ServiceOption {
	return func(s *serviceImpl) {
		s.inventories = store
	}
}

var errNoInventories = errors.New("inventory_path is set, but node inventories are unavailable")

// syncInventories makes the inventories match the inventory file: it creates
// and replaces the inventories the file holds and deletes the others. It
// reports whether it changed them. Without an inventory path it does nothing.
func (s *serviceImpl) syncInventories(ctx context.Context) (bool, error) {
	return s.matchInventories(ctx, s.readInventoryFile, false)
}

// matchInventories makes the inventories match the inventory file that read
// returns, as syncInventories describes, or with dryRun checks that it
// could and changes nothing. It reports whether they differ. read returns
// an error that wraps fs.ErrNotExist when the repository lacks the file.
func (s *serviceImpl) matchInventories(ctx context.Context, read func() ([]byte, error), dryRun bool) (bool, error) {
	if s.cfg.InventoryPath == "" || s.inventoryExcluded() {
		return false, nil
	}
	if s.inventories == nil {
		return false, errNoInventories
	}
	data, err := read()
	if errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("inventory file %s is not in the repository", s.cfg.InventoryPath)
	}
	if err != nil {
		return false, err
	}
	want, err := inventory.DecodeList(data)
	if err != nil {
		return false, fmt.Errorf("inventory file %s: %w", s.cfg.InventoryPath, err)
	}
	stored, err := s.inventories.List(ctx)
	if err != nil {
		return false, fmt.Errorf("listing node inventories: %w", err)
	}
	same, err := sameInventories(stored, want)
	if err != nil || same {
		return false, err
	}
	if _, err := s.inventories.Import(ctx, want, inventory.ImportOptions{Prune: true, DryRun: dryRun}); err != nil {
		return false, fmt.Errorf("inventory file %s: %w", s.cfg.InventoryPath, err)
	}
	return true, nil
}

// readInventoryFile reads the inventory file of the clone's worktree.
func (s *serviceImpl) readInventoryFile() ([]byte, error) {
	root := s.gitClient.repoPath
	filePath, err := safeJoinWithinBase(root, filepath.FromSlash(s.cfg.InventoryPath))
	if err != nil {
		return nil, fmt.Errorf("inventory_path %q: %w", s.cfg.InventoryPath, err)
	}
	data, err := safeReadFileWithinBase(root, filePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading inventory file %s: %w", s.cfg.InventoryPath, err)
	}
	return data, err
}

// isInventoryFile reports whether repoPath, a slash-separated path from the
// repository root, is the inventory file, which is never a sync item.
func (s *serviceImpl) isInventoryFile(repoPath string) bool {
	return s.cfg.InventoryPath != "" && path.Clean(filepath.ToSlash(s.cfg.InventoryPath)) == repoPath
}

// isInventoryItem reports whether a tracked sync item is the inventory file,
// as it is when the file was synced before inventory_path named it.
func (s *serviceImpl) isInventoryItem(itemID string, itemState *SyncItemState) bool {
	if s.cfg.InventoryPath == "" {
		return false
	}
	repoPath, err := s.itemRepoPath(itemID, itemState.Kind, itemState.FileExtension)
	return err == nil && s.isInventoryFile(repoPath)
}

// sameInventories reports whether stored holds exactly the inventories of
// want, matched by name without case. Stored IDs are ignored, so a file that
// sets an ID differs and its import reports it.
func sameInventories(stored []inventory.Stored, want []inventory.Inventory) (bool, error) {
	if len(stored) != len(want) {
		return false, nil
	}
	have := make(map[string][]byte, len(stored))
	for _, s := range stored {
		inv := s.Inventory
		inv.ID = ""
		data, err := json.Marshal(inv)
		if err != nil {
			return false, fmt.Errorf("encoding inventory %q: %w", inv.Name, err)
		}
		have[strings.ToLower(inv.Name)] = data
	}
	for _, inv := range want {
		data, err := json.Marshal(inv)
		if err != nil {
			return false, fmt.Errorf("encoding inventory %q: %w", inv.Name, err)
		}
		key := strings.ToLower(inv.Name)
		// A matched name is removed, so a name the file repeats differs.
		if !bytes.Equal(have[key], data) {
			return false, nil
		}
		delete(have, key)
	}
	return true, nil
}

// inventoryExcluded reports whether the inventory file lies under a path
// the service leaves out, so another sync owns it. The caller holds mu and
// the paths.
func (s *serviceImpl) inventoryExcluded() bool {
	return s.isRepoPathExcluded(s.cfg.InventoryPath)
}
