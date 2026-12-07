// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Keys of the role mappings of OIDC and proxy authentication. While projects
// are on, each workspace key is read as its project key until v3.1.
const (
	oidcRoleMappingKey        = "auth.oidc.role_mapping."
	proxyRoleMappingKey       = "auth.proxy.role_mapping."
	workspaceMappingsKey      = "workspace_mappings"
	projectMappingsKey        = "project_mappings"
	defaultWorkspaceAccessKey = "default_workspace_access"
	defaultProjectAccessKey   = "default_project_access"
)

// Values of default_project_access.
const (
	projectAccessAll  = "all"
	projectAccessNone = "none"
)

// readProjectAccess sets the project mappings and default project access of
// OIDC and proxy authentication. While projects are off, both stay empty.
// While they are on, a workspace key that is set is read as its project
// key, with a warning, and setting both keys is an error.
func (l *ConfigLoader) readProjectAccess(cfg *Config) error {
	oidc := &cfg.Server.Auth.OIDC.RoleMapping
	proxy := &cfg.Server.Auth.Proxy.RoleMapping
	if !cfg.ProjectsEnabled {
		oidc.ProjectMappings, oidc.DefaultProjectAccess, oidc.DefaultAccessFromWorkspaceKey = nil, "", false
		proxy.ProjectMappings, proxy.DefaultProjectAccess, proxy.DefaultAccessFromWorkspaceKey = nil, "", false
		proxy.DefaultAccessBuiltIn = false
		return nil
	}

	warnings, err := l.readOIDCProjectAccess(oidc)
	if err != nil {
		return err
	}
	l.warnings = append(l.warnings, warnings...)

	aliases, err := workspaceAliases(proxyRoleMappingKey, func(key string) bool {
		switch key {
		case proxyRoleMappingKey + workspaceMappingsKey:
			return l.trustedProxyWorkspaceMappingsSet || l.v.IsSet(key)
		case proxyRoleMappingKey + projectMappingsKey:
			return l.trustedProxyProjectMappingsSet || l.v.IsSet(key)
		default:
			return l.v.IsSet(key)
		}
	})
	if err != nil {
		return err
	}
	l.warnings = append(l.warnings, emptyMappingsWarnings(aliases.warnings, proxyRoleMappingKey, aliases.mappings &&
		len(proxy.WorkspaceMappings) == 0)...)
	if aliases.defaultAccess {
		l.warnings = append(l.warnings, defaultAccessWarning(proxyRoleMappingKey, proxy.DefaultWorkspaceAccess))
	}
	if !aliases.defaultAccess && !aliases.projectDefault && len(proxy.WorkspaceMappings) > 0 {
		// The built-in default keeps v2's meaning only beside
		// workspace_mappings, so renaming them alone would drop it.
		l.warnings = append(l.warnings, fmt.Sprintf("%s keeps v2's built-in default, which gives a user no mapping "+
			"matches viewer on the default project; when renaming it to %s, also set %s: none",
			proxyRoleMappingKey+workspaceMappingsKey, proxyRoleMappingKey+projectMappingsKey,
			proxyRoleMappingKey+defaultWorkspaceAccessKey))
	}
	if aliases.mappings {
		proxy.ProjectMappings = projectMappingsFrom(proxy.WorkspaceMappings, func(grant TrustedProxyWorkspaceGrant) (string, string) {
			return grant.Workspace, grant.Role
		})
	}
	if aliases.defaultAccess {
		proxy.DefaultProjectAccess = proxy.DefaultWorkspaceAccess
	}
	proxy.DefaultAccessFromWorkspaceKey = aliases.legacyDefault(len(proxy.WorkspaceMappings) > 0)
	proxy.DefaultAccessBuiltIn = !aliases.defaultAccess && !aliases.projectDefault && !aliases.projectMappings &&
		len(proxy.WorkspaceMappings) == 0 && len(proxy.ProjectMappings) == 0
	return nil
}

// readOIDCProjectAccess sets the project mappings and default project access
// of OIDC authentication while projects are on, and returns a warning for
// each workspace key read in place of its project key.
func (l *ConfigLoader) readOIDCProjectAccess(mapping *OIDCRoleMapping) ([]string, error) {
	aliases, err := workspaceAliases(oidcRoleMappingKey, l.v.IsSet)
	if err != nil {
		return nil, err
	}
	if aliases.mappings {
		mapping.ProjectMappings = projectMappingsFrom(mapping.WorkspaceMappings, func(grant OIDCWorkspaceGrant) (string, string) {
			return grant.Workspace, grant.Role
		})
	}
	if aliases.defaultAccess {
		mapping.DefaultProjectAccess = mapping.DefaultWorkspaceAccess
	}
	mapping.DefaultAccessFromWorkspaceKey = aliases.legacyDefault(len(mapping.WorkspaceMappings) > 0)
	if mapping.DefaultProjectAccess == "" && len(mapping.ProjectMappings) == 0 {
		mapping.DefaultProjectAccess = projectAccessAll
	}
	warnings := emptyMappingsWarnings(aliases.warnings, oidcRoleMappingKey, aliases.mappings &&
		len(mapping.WorkspaceMappings) == 0)
	if aliases.defaultAccess {
		warnings = append(warnings, defaultAccessWarning(oidcRoleMappingKey, mapping.DefaultWorkspaceAccess))
	}
	return warnings, nil
}

// emptyMappingsWarnings returns warnings with the one for workspace_mappings
// under prefix replaced, when empty reports that it maps no group: an empty
// project_mappings would make the default access the project key's, so the
// key is removed rather than renamed.
func emptyMappingsWarnings(warnings []string, prefix string, empty bool) []string {
	if !empty {
		return warnings
	}
	workspaceKey := prefix + workspaceMappingsKey
	out := slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return strings.HasPrefix(w, workspaceKey+" ") })
	return append(out, fmt.Sprintf("%s maps no group; remove it rather than renaming it to %s", workspaceKey,
		prefix+projectMappingsKey))
}

// defaultAccessWarning tells how to replace default_workspace_access under
// prefix, whose value is value. Its none gives a user no mapping matches
// viewer on the default project, which default_project_access: none does
// not, so that value is kept rather than renamed.
func defaultAccessWarning(prefix, value string) string {
	workspaceKey, projectKey := prefix+defaultWorkspaceAccessKey, prefix+defaultProjectAccessKey
	if value != projectAccessNone {
		return fmt.Sprintf("%s is read as %s until v3.1; replace %s: %s with %s: %s",
			workspaceKey, projectKey, workspaceKey, value, projectKey, value)
	}
	return fmt.Sprintf("%s: none gives a user no mapping matches viewer on the default project, as on v2; "+
		"keep it until v3.1, since %s: none gives that user no role", workspaceKey, projectKey)
}

// workspaceAliasing reports which project keys of a role mapping are read
// from their workspace keys, with a warning for each.
type workspaceAliasing struct {
	mappings      bool
	defaultAccess bool
	// projectDefault reports that default_project_access is set.
	projectDefault bool
	// projectMappings reports that project_mappings is set, even empty.
	projectMappings bool
	warnings        []string
}

// legacyDefault reports that the default access keeps the meaning v2 gave
// it: it was read from default_workspace_access, or is the built-in default
// beside workspace mappings, which hasMappings reports there are, that v2
// applied it to.
func (a workspaceAliasing) legacyDefault(hasMappings bool) bool {
	return a.defaultAccess || (hasMappings && !a.projectDefault)
}

// workspaceAliases reports whether the project mappings and the default
// project access under prefix are read from their workspace keys. It returns
// an error when a workspace key and its project key are both set.
func workspaceAliases(prefix string, isSet func(key string) bool) (workspaceAliasing, error) {
	var aliases workspaceAliasing
	read := func(workspaceKey, projectKey string) (bool, error) {
		workspaceKey, projectKey = prefix+workspaceKey, prefix+projectKey
		if !isSet(workspaceKey) {
			return false, nil
		}
		if isSet(projectKey) {
			return false, fmt.Errorf("%s and %s are both set; remove %s", workspaceKey, projectKey, workspaceKey)
		}
		// The default access key's warning depends on its value; the
		// caller adds it.
		if !strings.HasSuffix(workspaceKey, defaultWorkspaceAccessKey) {
			// Each group also gets viewer on the default project, which a
			// renamed mapping must list itself.
			roles := "group_mappings role"
			if prefix == oidcRoleMappingKey {
				roles = "group_mappings or role_attribute_path role"
			}
			aliases.warnings = append(aliases.warnings, fmt.Sprintf(
				"%s is read as %s until v3.1, gives each group viewer on the default project, and yields "+
					"to a matched %s; when renaming it to %s, add {project: default, role: viewer} "+
					"to each group, write each workspace as the name of the project migration made of it "+
					"(dagu project list shows it), and first check each user in a mapped group who also gets a "+
					"%s, since that user then gets the higher of the two, and settle each DAG file that migration "+
					"logged as hidden for its workspace label, since that viewer grant then shows it",
				workspaceKey, projectKey, roles, projectKey, roles))
		}
		return true, nil
	}
	var err error
	if aliases.mappings, err = read(workspaceMappingsKey, projectMappingsKey); err != nil {
		return workspaceAliasing{}, err
	}
	if aliases.defaultAccess, err = read(defaultWorkspaceAccessKey, defaultProjectAccessKey); err != nil {
		return workspaceAliasing{}, err
	}
	aliases.projectDefault = isSet(prefix + defaultProjectAccessKey)
	aliases.projectMappings = isSet(prefix + projectMappingsKey)
	return aliases, nil
}

// projectMappingsFrom reads workspace mappings as project mappings, taking
// each workspace name as a project name. Each group also gets viewer on the
// default project, since v2 showed the DAGs without a workspace to a user
// limited to workspaces.
func projectMappingsFrom[G any](mappings map[string][]G, nameAndRole func(G) (string, string)) map[string][]ProjectMappingGrant {
	if mappings == nil {
		return nil
	}
	converted := make(map[string][]ProjectMappingGrant, len(mappings))
	for group, grants := range mappings {
		projectGrants := make([]ProjectMappingGrant, 0, len(grants)+1)
		for _, grant := range grants {
			name, role := nameAndRole(grant)
			projectGrants = append(projectGrants, ProjectMappingGrant{Project: name, Role: role})
		}
		projectGrants = append(projectGrants, ProjectMappingGrant{Project: project.DefaultName, Role: string(auth.RoleViewer)})
		converted[group] = projectGrants
	}
	return converted
}

func cloneProjectMappings(mappings map[string][]ProjectMappingGrant) map[string][]ProjectMappingGrant {
	cloned := make(map[string][]ProjectMappingGrant, len(mappings))
	for group, grants := range mappings {
		cloned[group] = slices.Clone(grants)
	}
	return cloned
}

// validateOIDCMappings checks the workspace mappings while projects are off,
// and the project mappings, which hold any workspace mappings read in their
// place, while projects are on.
func validateOIDCMappings(mapping OIDCRoleMapping, projects bool) error {
	if !projects {
		return validateOIDCWorkspaceMappings(mapping)
	}
	return validateOIDCProjectMappings(mapping)
}

func validateOIDCProjectMappings(mapping OIDCRoleMapping) error {
	const path = "auth.oidc.role_mapping."
	if mapping.DefaultProjectAccess == "" && len(mapping.ProjectMappings) > 0 {
		return fmt.Errorf("%s%s must be set to all or none when %s is set", path, defaultProjectAccessKey, projectMappingsKey)
	}
	switch mapping.DefaultProjectAccess {
	case "", projectAccessAll, projectAccessNone:
	default:
		return fmt.Errorf("%s%s must be one of: all, none (got: %q)", path, defaultProjectAccessKey, mapping.DefaultProjectAccess)
	}
	return validateProjectMappings(path+projectMappingsKey, mapping.ProjectMappings, func(groupPath, group string) error {
		if strings.TrimSpace(group) == "" {
			return fmt.Errorf("%s must not use a blank group name", groupPath)
		}
		return nil
	})
}

func validateTrustedProxyProjectMappings(mapping TrustedProxyRoleMapping) error {
	switch mapping.DefaultProjectAccess {
	case projectAccessAll, projectAccessNone:
	default:
		return fmt.Errorf("%s%s must be one of: all, none (got: %q)", proxyRoleMappingKey, defaultProjectAccessKey, mapping.DefaultProjectAccess)
	}
	return validateProjectMappings(proxyRoleMappingKey+projectMappingsKey, mapping.ProjectMappings, validateTrustedProxyMappingGroup)
}

// validateProjectMappings checks the grants of each group, and each group
// name with checkGroup. A group names a project once, by its exact
// spelling: v2 workspace names that differ in case only name two projects,
// and spellings of one project resolve to its strongest role.
func validateProjectMappings(path string, mappings map[string][]ProjectMappingGrant, checkGroup func(groupPath, group string) error) error {
	for _, group := range slices.Sorted(maps.Keys(mappings)) {
		groupPath := fmt.Sprintf("%s[%q]", path, group)
		if err := checkGroup(groupPath, group); err != nil {
			return err
		}
		grants := mappings[group]
		if len(grants) == 0 {
			return fmt.Errorf("%s must contain at least one grant", groupPath)
		}
		seen := make(map[string]struct{}, len(grants))
		for i, grant := range grants {
			grantPath := fmt.Sprintf("%s[%d]", groupPath, i)
			if !isProjectMappingName(grant.Project) {
				return fmt.Errorf("%s.project %q is not a project name", grantPath, grant.Project)
			}
			key := grant.Project
			if _, ok := seen[key]; ok {
				return fmt.Errorf("%s contains duplicate project %q", groupPath, grant.Project)
			}
			seen[key] = struct{}{}
			role, err := auth.ParseRole(grant.Role)
			if err != nil {
				return fmt.Errorf("%s.role: %w", grantPath, err)
			}
			if role == auth.RoleAdmin {
				return fmt.Errorf("%s.role must not be admin", grantPath)
			}
		}
	}
	return nil
}

// isProjectMappingName reports whether name can name a project: the default
// project, any other project, or a v2 workspace that a workspace_mappings
// entry names.
func isProjectMappingName(name string) bool {
	return strings.EqualFold(name, project.DefaultName) ||
		project.ValidateName(name) == nil ||
		workspace.ValidateName(name) == nil
}
