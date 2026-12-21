// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package namespaceaccess decides which namespaces a user can see and the role
// the user has in each.
package namespaceaccess

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// Access is a namespace a user has a role in.
type Access struct {
	Namespace namespace.Namespace
	// Role is the higher of the user's server-wide role and the user's
	// grant on the namespace. It is never auth.RoleNone.
	Role auth.Role
}

// Checker decides access to the namespaces of a registry.
//
// A nil user has no role in any namespace. A caller to which roles do not
// apply, such as a request under auth mode none, passes a user with
// auth.RoleAdmin. A user limited to some workspaces has no server-wide role,
// only its namespace grants.
type Checker struct {
	registry namespace.Registry
}

// New returns a Checker for the namespaces of registry.
func New(registry namespace.Registry) *Checker {
	return &Checker{registry: registry}
}

// Get returns the namespace whose name matches name without regard to case,
// and the user's role in it. It returns the same error, wrapping
// namespace.ErrNotFound, when no namespace has the name and when the user has no
// role in it, so a hidden namespace cannot be told from a missing one.
func (c *Checker) Get(ctx context.Context, user *auth.User, name string) (Access, error) {
	p, err := c.registry.Get(ctx, name)
	if errors.Is(err, namespace.ErrNotFound) {
		return Access{}, notFound(name)
	}
	if err != nil {
		return Access{}, err
	}
	role := roleIn(user, p)
	if !role.IsSet() {
		return Access{}, notFound(name)
	}
	return Access{Namespace: p, Role: role}, nil
}

// List returns the namespaces the user has a role in, ordered by name.
func (c *Checker) List(ctx context.Context, user *auth.User) ([]Access, error) {
	namespaces, err := c.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	visible := make([]Access, 0, len(namespaces))
	for _, p := range namespaces {
		if role := roleIn(user, p); role.IsSet() {
			visible = append(visible, Access{Namespace: p, Role: role})
		}
	}
	return visible, nil
}

func roleIn(user *auth.User, p namespace.Namespace) auth.Role {
	if user == nil {
		return auth.RoleNone
	}
	// Workspace rules require RoleViewer of a user limited to some
	// workspaces, so that role does not reach every namespace.
	return auth.RoleInNamespace(auth.ServerRole(user.Role, user.WorkspaceAccess), user.NamespaceGrants, p.ID)
}

func notFound(name string) error {
	return fmt.Errorf("%w: %q", namespace.ErrNotFound, name)
}
