// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package authmapping maps external group memberships to Dagu authorization.
package authmapping

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	// DefaultWorkspaceAccessAll grants the fallback role in every workspace.
	DefaultWorkspaceAccessAll = "all"
	// DefaultWorkspaceAccessNone grants no named workspaces on fallback.
	DefaultWorkspaceAccessNone = "none"
)

// ErrNoMatch is returned when strict mapping finds no matching group.
var ErrNoMatch = errors.New("no authorization mapping matched")

// WorkspaceGrantConfig maps a group membership to a role in one workspace.
type WorkspaceGrantConfig struct {
	Workspace string
	Role      auth.Role
}

// NamespaceGrantConfig maps a group membership to a role in the namespace with
// the given name.
type NamespaceGrantConfig struct {
	Namespace string
	Role      auth.Role
}

// Config defines group-based authorization mapping.
type Config struct {
	DefaultRole            auth.Role
	GroupMappings          map[string]auth.Role
	WorkspaceMappings      map[string][]WorkspaceGrantConfig
	DefaultWorkspaceAccess string
	Strict                 bool
	// Namespaces turns namespace mapping on. NamespaceMappings and
	// DefaultNamespaceAccess then replace WorkspaceMappings and
	// DefaultWorkspaceAccess, and each Map resolves namespace names through
	// Namespaces. DefaultNamespaceAccess takes the values of
	// DefaultWorkspaceAccess.
	Namespaces             namespace.Registry
	NamespaceMappings      map[string][]NamespaceGrantConfig
	DefaultNamespaceAccess string
	// DefaultAccessFromWorkspaceKey reports that DefaultNamespaceAccess was
	// read from default_workspace_access, whose "none" kept v2's meaning:
	// viewer on the default namespace for a user no mapping matches.
	DefaultAccessFromWorkspaceKey bool
}

// Result is the authorization selected for a set of groups.
type Result struct {
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// NamespaceGrants are the grants the groups give on registered namespaces,
	// ordered by namespace ID. They are empty unless namespace mapping is on.
	NamespaceGrants []auth.NamespaceGrant
	// UnknownNamespaces are the sorted names of mapped namespaces that the
	// registry lacks. They give no grant.
	UnknownNamespaces []string
	MatchCount        int
}

// Mapper is an immutable, compiled group authorization mapper.
type Mapper struct {
	defaultRole       auth.Role
	groupMappings     map[string]auth.Role
	workspaceMappings map[string][]auth.WorkspaceGrant
	// workspaceNames reports that the namespace mappings were read from
	// workspace_mappings, whose names are v2 workspace names.
	workspaceNames bool
	// legacyDefault reports that the default access was read from
	// default_workspace_access.
	legacyDefault     bool
	namespaces        namespace.Registry
	namespaceMappings map[string][]NamespaceGrantConfig
	// defaultAccess is the default workspace access, or the default namespace
	// access while namespace mapping is on.
	defaultAccess string
	strict        bool
}

// New compiles group-based authorization configuration.
func New(config Config) (*Mapper, error) {
	if !config.DefaultRole.Valid() {
		return nil, fmt.Errorf("invalid default role %q", config.DefaultRole)
	}

	mapper := &Mapper{defaultRole: config.DefaultRole, namespaces: config.Namespaces, strict: config.Strict}
	defaultAccess, accessKind := config.DefaultWorkspaceAccess, "workspace"
	if config.Namespaces != nil {
		defaultAccess, accessKind = config.DefaultNamespaceAccess, "namespace"
	}
	if defaultAccess == "" {
		defaultAccess = DefaultWorkspaceAccessAll
	}
	if defaultAccess != DefaultWorkspaceAccessAll && defaultAccess != DefaultWorkspaceAccessNone {
		return nil, fmt.Errorf("invalid default %s access %q: must be all or none", accessKind, defaultAccess)
	}
	mapper.defaultAccess = defaultAccess

	var err error
	if config.Namespaces != nil {
		mapper.namespaceMappings, err = compileNamespaceMappings(config.NamespaceMappings)
		// The workspace keys and the namespace keys are never both set, so
		// workspace mappings beside namespace mapping are their source.
		mapper.workspaceNames = len(config.WorkspaceMappings) > 0
		mapper.legacyDefault = config.DefaultAccessFromWorkspaceKey
	} else {
		mapper.workspaceMappings, err = compileWorkspaceMappings(config.WorkspaceMappings)
	}
	if err != nil {
		return nil, err
	}

	mapper.groupMappings = make(map[string]auth.Role, len(config.GroupMappings))
	for group, role := range config.GroupMappings {
		if !role.Valid() {
			return nil, fmt.Errorf("invalid global role mapping for group %q: invalid role %q", group, role)
		}
		mapper.groupMappings[group] = role
	}
	return mapper, nil
}

func compileWorkspaceMappings(input map[string][]WorkspaceGrantConfig) (map[string][]auth.WorkspaceGrant, error) {
	groups := make([]string, 0, len(input))
	for group := range input {
		groups = append(groups, group)
	}
	sort.Strings(groups)

	compiled := make(map[string][]auth.WorkspaceGrant, len(input))
	for _, group := range groups {
		grants := input[group]
		if strings.TrimSpace(group) == "" {
			return nil, errors.New("workspace mapping group must not be blank")
		}
		if len(grants) == 0 {
			return nil, fmt.Errorf("workspace mapping for group %q must contain at least one grant", group)
		}

		mapped := make([]auth.WorkspaceGrant, 0, len(grants))
		seenWorkspaces := make(map[string]struct{}, len(grants))
		for _, grant := range grants {
			if err := workspace.ValidateName(grant.Workspace); err != nil {
				return nil, fmt.Errorf("invalid workspace mapping for group %q: workspace %q: %w", group, grant.Workspace, err)
			}
			if _, ok := seenWorkspaces[grant.Workspace]; ok {
				return nil, fmt.Errorf("duplicate workspace %q in mapping for group %q", grant.Workspace, group)
			}
			seenWorkspaces[grant.Workspace] = struct{}{}
			if !grant.Role.Valid() {
				return nil, fmt.Errorf("invalid workspace mapping for group %q and workspace %q: invalid role %q", group, grant.Workspace, grant.Role)
			}
			if grant.Role == auth.RoleAdmin {
				return nil, fmt.Errorf("invalid workspace mapping for group %q and workspace %q: admin cannot be scoped to a workspace", group, grant.Workspace)
			}
			mapped = append(mapped, auth.WorkspaceGrant{Workspace: grant.Workspace, Role: grant.Role})
		}
		compiled[group] = mapped
	}
	return compiled, nil
}

func compileNamespaceMappings(input map[string][]NamespaceGrantConfig) (map[string][]NamespaceGrantConfig, error) {
	compiled := make(map[string][]NamespaceGrantConfig, len(input))
	for _, group := range slices.Sorted(maps.Keys(input)) {
		grants := input[group]
		if strings.TrimSpace(group) == "" {
			return nil, errors.New("namespace mapping group must not be blank")
		}
		if len(grants) == 0 {
			return nil, fmt.Errorf("namespace mapping for group %q must contain at least one grant", group)
		}
		seen := make(map[string]struct{}, len(grants))
		for _, grant := range grants {
			if strings.TrimSpace(grant.Namespace) == "" {
				return nil, fmt.Errorf("namespace mapping for group %q names no namespace", group)
			}
			key := grant.Namespace
			if _, ok := seen[key]; ok {
				return nil, fmt.Errorf("duplicate namespace %q in mapping for group %q", grant.Namespace, group)
			}
			seen[key] = struct{}{}
			if !grant.Role.Valid() || grant.Role == auth.RoleAdmin {
				return nil, fmt.Errorf("invalid namespace mapping for group %q and namespace %q: role %q is not a role below admin",
					group, grant.Namespace, grant.Role)
			}
		}
		compiled[group] = slices.Clone(grants)
	}
	return compiled, nil
}

// Map selects global and workspace authorization for groups. While namespace
// mapping is on, it selects namespace grants in place of workspace access.
func (m *Mapper) Map(ctx context.Context, groups []string) (Result, error) {
	var bestGlobal auth.Role
	mergedGrants := make(map[string]auth.Role)
	// namespaceGrants holds the strongest grant on each namespace name as
	// written. Names that differ in case only meet when they resolve.
	namespaceGrants := make(map[string]NamespaceGrantConfig)
	matchCount := 0

	for _, group := range groups {
		matched := false
		if role, ok := m.groupMappings[group]; ok {
			matched = true
			if role.Outranks(bestGlobal) {
				bestGlobal = role
			}
		}
		if grants, ok := m.workspaceMappings[group]; ok {
			matched = true
			for _, grant := range grants {
				current, exists := mergedGrants[grant.Workspace]
				if !exists || grant.Role.Outranks(current) {
					mergedGrants[grant.Workspace] = grant.Role
				}
			}
		}
		if grants, ok := m.namespaceMappings[group]; ok {
			matched = true
			for _, grant := range grants {
				current, exists := namespaceGrants[grant.Namespace]
				if !exists || grant.Role.Outranks(current.Role) {
					namespaceGrants[grant.Namespace] = grant
				}
			}
		}
		if matched {
			matchCount++
		}
	}
	if m.namespaces != nil {
		return m.mapNamespaces(ctx, bestGlobal, namespaceGrants, matchCount)
	}

	if bestGlobal.Valid() {
		return Result{Role: bestGlobal, WorkspaceAccess: auth.AllWorkspaceAccess(), MatchCount: matchCount}, nil
	}
	if len(mergedGrants) > 0 {
		grants := make([]auth.WorkspaceGrant, 0, len(mergedGrants))
		for workspaceName, role := range mergedGrants {
			grants = append(grants, auth.WorkspaceGrant{Workspace: workspaceName, Role: role})
		}
		sort.Slice(grants, func(i, j int) bool { return grants[i].Workspace < grants[j].Workspace })
		return Result{
			Role:            auth.RoleViewer,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: grants},
			MatchCount:      matchCount,
		}, nil
	}
	if m.strict {
		return Result{MatchCount: matchCount}, ErrNoMatch
	}
	if m.defaultAccess == DefaultWorkspaceAccessNone {
		return Result{
			Role:            auth.RoleViewer,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}},
			MatchCount:      matchCount,
		}, nil
	}
	return Result{Role: m.defaultRole, WorkspaceAccess: auth.AllWorkspaceAccess(), MatchCount: matchCount}, nil
}

// mapNamespaces selects authorization while namespace mapping is on. A matched
// global role keeps the namespace grants, since a user's role in a namespace is
// the higher of the two. Without one, the user has no server-wide role:
// RoleViewer limited to no workspace, which namespace access reads as no role
// outside the grants.
func (m *Mapper) mapNamespaces(ctx context.Context, bestGlobal auth.Role, named map[string]NamespaceGrantConfig, matchCount int) (Result, error) {
	if !bestGlobal.Valid() && len(named) == 0 && m.strict {
		return Result{MatchCount: matchCount}, ErrNoMatch
	}
	// A grant on the default namespace that workspace_mappings or
	// default_workspace_access gives stands for v2's view of the DAGs
	// without a workspace.
	fallback := m.workspaceNames
	if m.legacyDefault && !bestGlobal.Valid() && len(named) == 0 && m.defaultAccess == DefaultWorkspaceAccessNone {
		// v2 limited such a user to no workspace, which still showed it
		// the DAGs without a workspace.
		named = map[string]NamespaceGrantConfig{namespace.DefaultName: {Namespace: namespace.DefaultName, Role: auth.RoleViewer}}
		fallback = true
	}
	grants, unknown, err := m.resolveNamespaces(ctx, named, fallback)
	if err != nil {
		return Result{}, err
	}
	result := Result{NamespaceGrants: grants, UnknownNamespaces: unknown, MatchCount: matchCount}
	if bestGlobal.Valid() && m.workspaceNames {
		// v2 applied a matched global role in every workspace in place of
		// the workspace grants.
		result.NamespaceGrants = nil
	}
	switch {
	case bestGlobal.Valid():
		result.Role, result.WorkspaceAccess = bestGlobal, auth.AllWorkspaceAccess()
	case len(named) > 0 || m.defaultAccess == DefaultWorkspaceAccessNone:
		result.Role, result.WorkspaceAccess = auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
	default:
		result.Role, result.WorkspaceAccess = m.defaultRole, auth.AllWorkspaceAccess()
	}
	return result, nil
}

// resolveNamespaces returns the grants of named on registered namespaces, ordered
// by namespace ID, and the sorted names of the namespaces the registry lacks. A
// name read from workspace_mappings is first the exact name of the v2
// workspace a namespace was migrated from, so a renamed workspace keeps its
// groups, and no other namespace. Any other name is a namespace's exact name, and else a
// namespace's name without regard to case. fallback marks the grant on the
// default namespace as auth.NamespaceGrant.Fallback.
func (m *Mapper) resolveNamespaces(ctx context.Context, named map[string]NamespaceGrantConfig, fallback bool) ([]auth.NamespaceGrant, []string, error) {
	if len(named) == 0 {
		return nil, nil, nil
	}
	namespaces, err := m.namespaces.List(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list namespaces for group mappings: %w", err)
	}
	exact := make(map[string]string, len(namespaces))
	migrated := make(map[string]string, len(namespaces))
	folded := make(map[string]string, len(namespaces))
	for _, p := range namespaces {
		exact[p.Name] = p.ID
		folded[strings.ToLower(p.Name)] = p.ID
		if p.MigratedFrom != "" && m.workspaceNames {
			migrated[p.MigratedFrom] = p.ID
		}
	}
	roles := make(map[string]auth.Role, len(named))
	var unknown []string
	for name, grant := range named {
		var (
			id string
			ok bool
		)
		switch {
		case strings.EqualFold(name, namespace.DefaultName):
			// The default namespace is never a migrated workspace's, also
			// for a workspace an older release let take its name.
			id, ok = folded[namespace.DefaultName]
		case m.workspaceNames:
			// A v2 workspace name names only the namespace made of it.
			id, ok = migrated[name]
		default:
			if id, ok = exact[name]; !ok {
				id, ok = folded[strings.ToLower(name)]
			}
		}
		if !ok {
			unknown = append(unknown, grant.Namespace)
			continue
		}
		if current, exists := roles[id]; !exists || grant.Role.Outranks(current) {
			roles[id] = grant.Role
		}
	}
	var grants []auth.NamespaceGrant
	defaultID := folded[namespace.DefaultName]
	for id, role := range roles {
		grants = append(grants, auth.NamespaceGrant{NamespaceID: id, Role: role, Fallback: fallback && id == defaultID})
	}
	slices.SortFunc(grants, func(a, b auth.NamespaceGrant) int { return strings.Compare(a.NamespaceID, b.NamespaceID) })
	slices.Sort(unknown)
	return grants, unknown, nil
}

// MapRole selects only the global role for groups.
func (m *Mapper) MapRole(groups []string) (auth.Role, error) {
	var best auth.Role
	for _, group := range groups {
		role, ok := m.groupMappings[group]
		if ok && role.Outranks(best) {
			best = role
		}
	}
	if best.Valid() {
		return best, nil
	}
	if m.strict {
		return auth.RoleNone, ErrNoMatch
	}
	return m.defaultRole, nil
}

// WorkspaceAccessPolicyActive reports whether mapping controls workspace
// access, or namespace grants while namespace mapping is on.
func (m *Mapper) WorkspaceAccessPolicyActive() bool {
	return len(m.workspaceMappings) > 0 || len(m.namespaceMappings) > 0 || m.defaultAccess == DefaultWorkspaceAccessNone
}
