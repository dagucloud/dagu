// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"strconv"
	"strings"
	"time"
)

// MaxServiceAccountNameLength is the most characters a service account name
// has after trimming spaces.
const MaxServiceAccountNameLength = 64

// MaxServiceAccountDescriptionLength is the most characters a service
// account description has.
const MaxServiceAccountDescriptionLength = 500

// MaxServiceAccountKeys is the most keys a service account holds.
const MaxServiceAccountKeys = 10

// NumberedServiceAccountName returns the nth name tried for an account named
// from name: name itself for n below 2, and name followed by "-n" after that.
// It cuts name so that the result has at most MaxServiceAccountNameLength
// characters, and trims surrounding spaces.
func NumberedServiceAccountName(name string, n int) string {
	suffix := ""
	if n >= 2 {
		suffix = "-" + strconv.Itoa(n)
	}
	runes := []rune(strings.TrimSpace(name))
	if limit := MaxServiceAccountNameLength - len(suffix); len(runes) > limit {
		runes = runes[:limit]
	}
	return strings.TrimSpace(string(runes)) + suffix
}

// InitialServiceAccount is a service account created at startup when missing,
// with the API key in APIKeyFile as its first key. It is read from the
// configuration as is.
type InitialServiceAccount struct {
	Name            string           `mapstructure:"name"`
	Role            Role             `mapstructure:"role"`
	WorkspaceAccess *WorkspaceAccess `mapstructure:"workspace_access"`
	AllowedSurfaces []APIKeySurface  `mapstructure:"allowed_surfaces"`
	APIKeyFile      string           `mapstructure:"api_key_file"`
}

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
