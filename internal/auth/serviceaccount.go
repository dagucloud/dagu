// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import "time"

// ServiceAccount is an identity that holds API keys. Its access applies to
// every request made with any of its keys. It never signs in to the UI.
type ServiceAccount struct {
	// ID never changes.
	ID string `json:"id"`
	// Name is unique among service accounts, ignoring case.
	Name string `json:"name"`
	// Description is an optional description of the account's purpose.
	Description string `json:"description,omitempty"`
	// Role determines the account's permissions.
	Role Role `json:"role"`
	// WorkspaceAccess restricts access to selected workspaces.
	// Nil is treated as all workspaces.
	WorkspaceAccess *WorkspaceAccess `json:"workspace_access,omitempty"`
	// ProjectGrants give roles in single projects. Role applies to every
	// project.
	ProjectGrants []ProjectGrant `json:"project_grants,omitempty"`
	// Disabled stops every key of the account.
	Disabled bool `json:"disabled,omitempty"`
	// CreatedAt is the time the account was created.
	CreatedAt time.Time `json:"created_at"`
	// CreatedBy is the ID of the user who created the account.
	CreatedBy string `json:"created_by"`
	// UpdatedAt is the time the account was last modified.
	UpdatedAt time.Time `json:"updated_at"`
}
