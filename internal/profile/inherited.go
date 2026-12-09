// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package profile

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/google/uuid"
)

const (
	inheritedGlobalStorageName     = "_global"
	inheritedDefaultsPublicName    = "_defaults"
	inheritedWorkspaceNamePrefix   = "_workspace."
	inheritedWorkspacePublicPrefix = "_workspaces/"
)

// InheritedRef identifies a non-selectable profile layer inherited by a run.
type InheritedRef struct {
	storageName string
	publicName  string
	secretScope string
}

type InheritedCreateInput struct {
	Description string
	CreatedBy   string
}

func GlobalInheritedRef() InheritedRef {
	return InheritedRef{
		storageName: inheritedGlobalStorageName,
		publicName:  inheritedDefaultsPublicName,
		secretScope: "global",
	}
}

func WorkspaceInheritedRef(name string) (InheritedRef, error) {
	trimmed := strings.TrimSpace(name)
	if err := workspace.ValidateName(trimmed); err != nil {
		return InheritedRef{}, err
	}
	encoded := hex.EncodeToString([]byte(trimmed))
	return InheritedRef{
		storageName: inheritedWorkspaceNamePrefix + encoded,
		publicName:  inheritedWorkspacePublicPrefix + trimmed,
		secretScope: "workspaces/" + encoded,
	}, nil
}

func (r InheritedRef) StorageName() string {
	return r.storageName
}

func (r InheritedRef) PublicName() string {
	return r.publicName
}

func (r InheritedRef) SecretRef(key string) string {
	return fmt.Sprintf("runtime-profile-defaults/%s/key-%s", r.secretScope, hex.EncodeToString([]byte(key)))
}

func (r InheritedRef) Valid() bool {
	return r.storageName != "" && r.publicName != "" && r.secretScope != ""
}

func NewInherited(ref InheritedRef, input InheritedCreateInput, now time.Time) (*Profile, error) {
	if !ref.Valid() {
		return nil, fmt.Errorf("%w: inherited profile ref is empty", ErrInvalidName)
	}
	if !IsInheritedStorageName(ref.StorageName()) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, ref.StorageName())
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return &Profile{
		ID:          uuid.NewString(),
		Name:        ref.StorageName(),
		Description: input.Description,
		Status:      StatusActive,
		Protected:   true,
		CreatedBy:   input.CreatedBy,
		CreatedAt:   now,
		UpdatedBy:   input.CreatedBy,
		UpdatedAt:   now,
	}, nil
}

func IsInheritedStorageName(name string) bool {
	if name == inheritedGlobalStorageName {
		return true
	}
	return IsWorkspaceInheritedStorageName(name)
}

func IsWorkspaceInheritedStorageName(name string) bool {
	_, ok := InheritedWorkspaceName(name)
	return ok
}

// InheritedWorkspaceName returns the workspace whose inherited profile layer
// is stored under storageName, or false when storageName names no workspace
// layer.
func InheritedWorkspaceName(storageName string) (string, bool) {
	encoded, ok := strings.CutPrefix(storageName, inheritedWorkspaceNamePrefix)
	if !ok || encoded == "" {
		return "", false
	}
	decoded, err := hex.DecodeString(encoded)
	if err != nil || workspace.ValidateName(string(decoded)) != nil {
		return "", false
	}
	return string(decoded), true
}

func SecretRefForProfileName(profileName, key string) string {
	switch {
	case profileName == inheritedGlobalStorageName:
		return GlobalInheritedRef().SecretRef(key)
	case strings.HasPrefix(profileName, inheritedWorkspaceNamePrefix):
		return fmt.Sprintf("runtime-profile-defaults/workspaces/%s/key-%s",
			strings.TrimPrefix(profileName, inheritedWorkspaceNamePrefix),
			hex.EncodeToString([]byte(key)))
	default:
		return SecretRef(profileName, key)
	}
}
