// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package authmapping maps external group memberships to Dagu authorization.
package authmapping

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/project"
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

// ProjectGrantConfig maps a group membership to a role in the project with
// the given name.
type ProjectGrantConfig struct {
	Project string
	Role    auth.Role
}

// Config defines group-based authorization mapping.
type Config struct {
	DefaultRole   auth.Role
	GroupMappings map[string]auth.Role
	// WorkspaceMappings marks ProjectMappings as read from
	// workspace_mappings, whose names are v2 workspace names.
	WorkspaceMappings map[string][]WorkspaceGrantConfig
	Strict            bool
	// Projects resolves the project names of ProjectMappings. It is
	// required.
	Projects        project.Registry
	ProjectMappings map[string][]ProjectGrantConfig
	// DefaultProjectAccess is DefaultWorkspaceAccessAll, the default, or
	// DefaultWorkspaceAccessNone.
	DefaultProjectAccess string
	// DefaultAccessFromWorkspaceKey reports that DefaultProjectAccess was
	// read from default_workspace_access, whose "none" kept v2's meaning:
	// viewer on the default project for a user no mapping matches.
	DefaultAccessFromWorkspaceKey bool
}

// Result is the authorization selected for a set of groups.
type Result struct {
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// ProjectGrants are the grants the groups give on registered projects,
	// ordered by project ID.
	ProjectGrants []auth.ProjectGrant
	// UnknownProjects are the sorted names of mapped projects that the
	// registry lacks. They give no grant.
	UnknownProjects []string
	MatchCount      int
}

// Mapper is an immutable, compiled group authorization mapper.
type Mapper struct {
	defaultRole   auth.Role
	groupMappings map[string]auth.Role
	// workspaceNames reports that the project mappings were read from
	// workspace_mappings, whose names are v2 workspace names.
	workspaceNames bool
	// legacyDefault reports that the default access was read from
	// default_workspace_access.
	legacyDefault   bool
	projects        project.Registry
	projectMappings map[string][]ProjectGrantConfig
	// defaultAccess is the default project access.
	defaultAccess string
	strict        bool
}

// New compiles group-based authorization configuration.
func New(config Config) (*Mapper, error) {
	if !config.DefaultRole.Valid() {
		return nil, fmt.Errorf("invalid default role %q", config.DefaultRole)
	}
	if config.Projects == nil {
		return nil, errors.New("project registry is required")
	}

	mapper := &Mapper{defaultRole: config.DefaultRole, projects: config.Projects, strict: config.Strict}
	defaultAccess := config.DefaultProjectAccess
	if defaultAccess == "" {
		defaultAccess = DefaultWorkspaceAccessAll
	}
	if defaultAccess != DefaultWorkspaceAccessAll && defaultAccess != DefaultWorkspaceAccessNone {
		return nil, fmt.Errorf("invalid default project access %q: must be all or none", defaultAccess)
	}
	mapper.defaultAccess = defaultAccess

	projectMappings, err := compileProjectMappings(config.ProjectMappings)
	if err != nil {
		return nil, err
	}
	mapper.projectMappings = projectMappings
	mapper.workspaceNames = len(config.WorkspaceMappings) > 0
	mapper.legacyDefault = config.DefaultAccessFromWorkspaceKey

	mapper.groupMappings = make(map[string]auth.Role, len(config.GroupMappings))
	for group, role := range config.GroupMappings {
		if !role.Valid() {
			return nil, fmt.Errorf("invalid global role mapping for group %q: invalid role %q", group, role)
		}
		mapper.groupMappings[group] = role
	}
	return mapper, nil
}

func compileProjectMappings(input map[string][]ProjectGrantConfig) (map[string][]ProjectGrantConfig, error) {
	compiled := make(map[string][]ProjectGrantConfig, len(input))
	for _, group := range slices.Sorted(maps.Keys(input)) {
		grants := input[group]
		if strings.TrimSpace(group) == "" {
			return nil, errors.New("project mapping group must not be blank")
		}
		if len(grants) == 0 {
			return nil, fmt.Errorf("project mapping for group %q must contain at least one grant", group)
		}
		seen := make(map[string]struct{}, len(grants))
		for _, grant := range grants {
			if strings.TrimSpace(grant.Project) == "" {
				return nil, fmt.Errorf("project mapping for group %q names no project", group)
			}
			key := grant.Project
			if _, ok := seen[key]; ok {
				return nil, fmt.Errorf("duplicate project %q in mapping for group %q", grant.Project, group)
			}
			seen[key] = struct{}{}
			if !grant.Role.Valid() || grant.Role == auth.RoleAdmin {
				return nil, fmt.Errorf("invalid project mapping for group %q and project %q: role %q is not a role below admin",
					group, grant.Project, grant.Role)
			}
		}
		compiled[group] = slices.Clone(grants)
	}
	return compiled, nil
}

// Map selects the global role and the project grants for groups.
func (m *Mapper) Map(ctx context.Context, groups []string) (Result, error) {
	var bestGlobal auth.Role
	// projectGrants holds the strongest grant on each project name as
	// written. Names that differ in case only meet when they resolve.
	projectGrants := make(map[string]ProjectGrantConfig)
	matchCount := 0

	for _, group := range groups {
		matched := false
		if role, ok := m.groupMappings[group]; ok {
			matched = true
			if role.Outranks(bestGlobal) {
				bestGlobal = role
			}
		}
		if grants, ok := m.projectMappings[group]; ok {
			matched = true
			for _, grant := range grants {
				current, exists := projectGrants[grant.Project]
				if !exists || grant.Role.Outranks(current.Role) {
					projectGrants[grant.Project] = grant
				}
			}
		}
		if matched {
			matchCount++
		}
	}
	return m.mapProjects(ctx, bestGlobal, projectGrants, matchCount)
}

// mapProjects selects authorization from the matched global role and
// project grants. A matched global role keeps the project grants, since a
// user's role in a project is the higher of the two. Without one, the user
// has no server-wide role: RoleViewer limited to no workspace, which project
// access reads as no role outside the grants.
func (m *Mapper) mapProjects(ctx context.Context, bestGlobal auth.Role, named map[string]ProjectGrantConfig, matchCount int) (Result, error) {
	if !bestGlobal.Valid() && len(named) == 0 && m.strict {
		return Result{MatchCount: matchCount}, ErrNoMatch
	}
	// A grant on the default project that workspace_mappings or
	// default_workspace_access gives stands for v2's view of the DAGs
	// without a workspace.
	fallback := m.workspaceNames
	if m.legacyDefault && !bestGlobal.Valid() && len(named) == 0 && m.defaultAccess == DefaultWorkspaceAccessNone {
		// v2 limited such a user to no workspace, which still showed it
		// the DAGs without a workspace.
		named = map[string]ProjectGrantConfig{project.DefaultName: {Project: project.DefaultName, Role: auth.RoleViewer}}
		fallback = true
	}
	grants, unknown, err := m.resolveProjects(ctx, named, fallback)
	if err != nil {
		return Result{}, err
	}
	result := Result{ProjectGrants: grants, UnknownProjects: unknown, MatchCount: matchCount}
	if bestGlobal.Valid() && m.workspaceNames {
		// v2 applied a matched global role in every workspace in place of
		// the workspace grants.
		result.ProjectGrants = nil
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

// resolveProjects returns the grants of named on registered projects, ordered
// by project ID, and the sorted names of the projects the registry lacks. A
// name read from workspace_mappings is first the exact name of the v2
// workspace a project was migrated from, so a renamed workspace keeps its
// groups, and no other project. Any other name is a project's exact name, and else a
// project's name without regard to case. fallback marks the grant on the
// default project as auth.ProjectGrant.Fallback.
func (m *Mapper) resolveProjects(ctx context.Context, named map[string]ProjectGrantConfig, fallback bool) ([]auth.ProjectGrant, []string, error) {
	if len(named) == 0 {
		return nil, nil, nil
	}
	projects, err := m.projects.List(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list projects for group mappings: %w", err)
	}
	exact := make(map[string]string, len(projects))
	migrated := make(map[string]string, len(projects))
	folded := make(map[string]string, len(projects))
	for _, p := range projects {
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
		case strings.EqualFold(name, project.DefaultName):
			// The default project is never a migrated workspace's, also
			// for a workspace an older release let take its name.
			id, ok = folded[project.DefaultName]
		case m.workspaceNames:
			// A v2 workspace name names only the project made of it.
			id, ok = migrated[name]
		default:
			if id, ok = exact[name]; !ok {
				id, ok = folded[strings.ToLower(name)]
			}
		}
		if !ok {
			unknown = append(unknown, grant.Project)
			continue
		}
		if current, exists := roles[id]; !exists || grant.Role.Outranks(current) {
			roles[id] = grant.Role
		}
	}
	var grants []auth.ProjectGrant
	defaultID := folded[project.DefaultName]
	for id, role := range roles {
		grants = append(grants, auth.ProjectGrant{ProjectID: id, Role: role, Fallback: fallback && id == defaultID})
	}
	slices.SortFunc(grants, func(a, b auth.ProjectGrant) int { return strings.Compare(a.ProjectID, b.ProjectID) })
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

// WorkspaceAccessPolicyActive reports whether mapping controls project
// grants.
func (m *Mapper) WorkspaceAccessPolicyActive() bool {
	return len(m.projectMappings) > 0 || m.defaultAccess == DefaultWorkspaceAccessNone
}
