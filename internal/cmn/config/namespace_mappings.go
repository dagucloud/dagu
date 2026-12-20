// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Keys of the role mappings of OIDC and proxy authentication. While namespaces
// are on, each workspace key is read as its namespace key until v3.1.
const (
	oidcRoleMappingKey        = "auth.oidc.role_mapping."
	proxyRoleMappingKey       = "auth.proxy.role_mapping."
	workspaceMappingsKey      = "workspace_mappings"
	namespaceMappingsKey      = "namespace_mappings"
	defaultWorkspaceAccessKey = "default_workspace_access"
	defaultNamespaceAccessKey = "default_namespace_access"
)

// Values of default_namespace_access.
const (
	namespaceAccessAll  = "all"
	namespaceAccessNone = "none"
)

// readNamespaceAccess sets the namespace mappings and default namespace access of
// OIDC and proxy authentication. While namespaces are off, both stay empty.
// While they are on, a workspace key that is set is read as its namespace
// key, with a warning, and setting both keys is an error.
func (l *ConfigLoader) readNamespaceAccess(cfg *Config) error {
	oidc := &cfg.Server.Auth.OIDC.RoleMapping
	proxy := &cfg.Server.Auth.Proxy.RoleMapping
	if !cfg.NamespacesEnabled {
		oidc.NamespaceMappings, oidc.DefaultNamespaceAccess, oidc.DefaultAccessFromWorkspaceKey = nil, "", false
		proxy.NamespaceMappings, proxy.DefaultNamespaceAccess, proxy.DefaultAccessFromWorkspaceKey = nil, "", false
		proxy.DefaultAccessBuiltIn = false
		return nil
	}

	warnings, err := l.readOIDCNamespaceAccess(oidc)
	if err != nil {
		return err
	}
	l.warnings = append(l.warnings, warnings...)

	aliases, err := workspaceAliases(proxyRoleMappingKey, func(key string) bool {
		switch key {
		case proxyRoleMappingKey + workspaceMappingsKey:
			return l.trustedProxyWorkspaceMappingsSet || l.v.IsSet(key)
		case proxyRoleMappingKey + namespaceMappingsKey:
			return l.trustedProxyNamespaceMappingsSet || l.v.IsSet(key)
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
	if !aliases.defaultAccess && !aliases.namespaceDefault && len(proxy.WorkspaceMappings) > 0 {
		// The built-in default keeps v2's meaning only beside
		// workspace_mappings, so renaming them alone would drop it.
		l.warnings = append(l.warnings, fmt.Sprintf("%s keeps v2's built-in default, which gives a user no mapping "+
			"matches viewer on the default namespace; when renaming it to %s, also set %s: none",
			proxyRoleMappingKey+workspaceMappingsKey, proxyRoleMappingKey+namespaceMappingsKey,
			proxyRoleMappingKey+defaultWorkspaceAccessKey))
	}
	if aliases.mappings {
		proxy.NamespaceMappings = namespaceMappingsFrom(proxy.WorkspaceMappings, func(grant TrustedProxyWorkspaceGrant) (string, string) {
			return grant.Workspace, grant.Role
		})
	}
	if aliases.defaultAccess {
		proxy.DefaultNamespaceAccess = proxy.DefaultWorkspaceAccess
	}
	proxy.DefaultAccessFromWorkspaceKey = aliases.legacyDefault(len(proxy.WorkspaceMappings) > 0)
	proxy.DefaultAccessBuiltIn = !aliases.defaultAccess && !aliases.namespaceDefault && !aliases.namespaceMappings &&
		len(proxy.WorkspaceMappings) == 0 && len(proxy.NamespaceMappings) == 0
	return nil
}

// readOIDCNamespaceAccess sets the namespace mappings and default namespace access
// of OIDC authentication while namespaces are on, and returns a warning for
// each workspace key read in place of its namespace key.
func (l *ConfigLoader) readOIDCNamespaceAccess(mapping *OIDCRoleMapping) ([]string, error) {
	aliases, err := workspaceAliases(oidcRoleMappingKey, l.v.IsSet)
	if err != nil {
		return nil, err
	}
	if aliases.mappings {
		mapping.NamespaceMappings = namespaceMappingsFrom(mapping.WorkspaceMappings, func(grant OIDCWorkspaceGrant) (string, string) {
			return grant.Workspace, grant.Role
		})
	}
	if aliases.defaultAccess {
		mapping.DefaultNamespaceAccess = mapping.DefaultWorkspaceAccess
	}
	mapping.DefaultAccessFromWorkspaceKey = aliases.legacyDefault(len(mapping.WorkspaceMappings) > 0)
	if mapping.DefaultNamespaceAccess == "" && len(mapping.NamespaceMappings) == 0 {
		mapping.DefaultNamespaceAccess = namespaceAccessAll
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
// namespace_mappings would make the default access the namespace key's, so the
// key is removed rather than renamed.
func emptyMappingsWarnings(warnings []string, prefix string, empty bool) []string {
	if !empty {
		return warnings
	}
	workspaceKey := prefix + workspaceMappingsKey
	out := slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return strings.HasPrefix(w, workspaceKey+" ") })
	return append(out, fmt.Sprintf("%s maps no group; remove it rather than renaming it to %s", workspaceKey,
		prefix+namespaceMappingsKey))
}

// defaultAccessWarning tells how to replace default_workspace_access under
// prefix, whose value is value. Its none gives a user no mapping matches
// viewer on the default namespace, which default_namespace_access: none does
// not, so that value is kept rather than renamed.
func defaultAccessWarning(prefix, value string) string {
	workspaceKey, namespaceKey := prefix+defaultWorkspaceAccessKey, prefix+defaultNamespaceAccessKey
	if value != namespaceAccessNone {
		return fmt.Sprintf("%s is read as %s until v3.1; replace %s: %s with %s: %s",
			workspaceKey, namespaceKey, workspaceKey, value, namespaceKey, value)
	}
	return fmt.Sprintf("%s: none gives a user no mapping matches viewer on the default namespace, as on v2; "+
		"keep it until v3.1, since %s: none gives that user no role", workspaceKey, namespaceKey)
}

// workspaceAliasing reports which namespace keys of a role mapping are read
// from their workspace keys, with a warning for each.
type workspaceAliasing struct {
	mappings      bool
	defaultAccess bool
	// namespaceDefault reports that default_namespace_access is set.
	namespaceDefault bool
	// namespaceMappings reports that namespace_mappings is set, even empty.
	namespaceMappings bool
	warnings          []string
}

// legacyDefault reports that the default access keeps the meaning v2 gave
// it: it was read from default_workspace_access, or is the built-in default
// beside workspace mappings, which hasMappings reports there are, that v2
// applied it to.
func (a workspaceAliasing) legacyDefault(hasMappings bool) bool {
	return a.defaultAccess || (hasMappings && !a.namespaceDefault)
}

// workspaceAliases reports whether the namespace mappings and the default
// namespace access under prefix are read from their workspace keys. It returns
// an error when a workspace key and its namespace key are both set.
func workspaceAliases(prefix string, isSet func(key string) bool) (workspaceAliasing, error) {
	var aliases workspaceAliasing
	read := func(workspaceKey, namespaceKey string) (bool, error) {
		workspaceKey, namespaceKey = prefix+workspaceKey, prefix+namespaceKey
		if !isSet(workspaceKey) {
			return false, nil
		}
		if isSet(namespaceKey) {
			return false, fmt.Errorf("%s and %s are both set; remove %s", workspaceKey, namespaceKey, workspaceKey)
		}
		// The default access key's warning depends on its value; the
		// caller adds it.
		if !strings.HasSuffix(workspaceKey, defaultWorkspaceAccessKey) {
			// Each group also gets viewer on the default namespace, which a
			// renamed mapping must list itself.
			roles := "group_mappings role"
			if prefix == oidcRoleMappingKey {
				roles = "group_mappings or role_attribute_path role"
			}
			aliases.warnings = append(aliases.warnings, fmt.Sprintf(
				"%s is read as %s until v3.1, gives each group viewer on the default namespace, and yields "+
					"to a matched %s; when renaming it to %s, add {namespace: default, role: viewer} "+
					"to each group, write each workspace as the name of the namespace migration made of it "+
					"(dagu namespace list shows it), and first check each user in a mapped group who also gets a "+
					"%s, since that user then gets the higher of the two, and settle each DAG file that migration "+
					"logged as hidden for its workspace label, since that viewer grant then shows it",
				workspaceKey, namespaceKey, roles, namespaceKey, roles))
		}
		return true, nil
	}
	var err error
	if aliases.mappings, err = read(workspaceMappingsKey, namespaceMappingsKey); err != nil {
		return workspaceAliasing{}, err
	}
	if aliases.defaultAccess, err = read(defaultWorkspaceAccessKey, defaultNamespaceAccessKey); err != nil {
		return workspaceAliasing{}, err
	}
	aliases.namespaceDefault = isSet(prefix + defaultNamespaceAccessKey)
	aliases.namespaceMappings = isSet(prefix + namespaceMappingsKey)
	return aliases, nil
}

// namespaceMappingsFrom reads workspace mappings as namespace mappings, taking
// each workspace name as a namespace name. Each group also gets viewer on the
// default namespace, since v2 showed the DAGs without a workspace to a user
// limited to workspaces.
func namespaceMappingsFrom[G any](mappings map[string][]G, nameAndRole func(G) (string, string)) map[string][]NamespaceMappingGrant {
	if mappings == nil {
		return nil
	}
	converted := make(map[string][]NamespaceMappingGrant, len(mappings))
	for group, grants := range mappings {
		namespaceGrants := make([]NamespaceMappingGrant, 0, len(grants)+1)
		for _, grant := range grants {
			name, role := nameAndRole(grant)
			namespaceGrants = append(namespaceGrants, NamespaceMappingGrant{Namespace: name, Role: role})
		}
		namespaceGrants = append(namespaceGrants, NamespaceMappingGrant{Namespace: namespace.DefaultName, Role: string(auth.RoleViewer)})
		converted[group] = namespaceGrants
	}
	return converted
}

func cloneNamespaceMappings(mappings map[string][]NamespaceMappingGrant) map[string][]NamespaceMappingGrant {
	cloned := make(map[string][]NamespaceMappingGrant, len(mappings))
	for group, grants := range mappings {
		cloned[group] = slices.Clone(grants)
	}
	return cloned
}

// validateOIDCMappings checks the workspace mappings while namespaces are off,
// and the namespace mappings, which hold any workspace mappings read in their
// place, while namespaces are on.
func validateOIDCMappings(mapping OIDCRoleMapping, namespaces bool) error {
	if !namespaces {
		return validateOIDCWorkspaceMappings(mapping)
	}
	return validateOIDCNamespaceMappings(mapping)
}

func validateOIDCNamespaceMappings(mapping OIDCRoleMapping) error {
	const path = "auth.oidc.role_mapping."
	if mapping.DefaultNamespaceAccess == "" && len(mapping.NamespaceMappings) > 0 {
		return fmt.Errorf("%s%s must be set to all or none when %s is set", path, defaultNamespaceAccessKey, namespaceMappingsKey)
	}
	switch mapping.DefaultNamespaceAccess {
	case "", namespaceAccessAll, namespaceAccessNone:
	default:
		return fmt.Errorf("%s%s must be one of: all, none (got: %q)", path, defaultNamespaceAccessKey, mapping.DefaultNamespaceAccess)
	}
	return validateNamespaceMappings(path+namespaceMappingsKey, mapping.NamespaceMappings, func(groupPath, group string) error {
		if strings.TrimSpace(group) == "" {
			return fmt.Errorf("%s must not use a blank group name", groupPath)
		}
		return nil
	})
}

func validateTrustedProxyNamespaceMappings(mapping TrustedProxyRoleMapping) error {
	switch mapping.DefaultNamespaceAccess {
	case namespaceAccessAll, namespaceAccessNone:
	default:
		return fmt.Errorf("%s%s must be one of: all, none (got: %q)", proxyRoleMappingKey, defaultNamespaceAccessKey, mapping.DefaultNamespaceAccess)
	}
	return validateNamespaceMappings(proxyRoleMappingKey+namespaceMappingsKey, mapping.NamespaceMappings, validateTrustedProxyMappingGroup)
}

// validateNamespaceMappings checks the grants of each group, and each group
// name with checkGroup. A group names a namespace once, by its exact
// spelling: v2 workspace names that differ in case only name two namespaces,
// and spellings of one namespace resolve to its strongest role.
func validateNamespaceMappings(path string, mappings map[string][]NamespaceMappingGrant, checkGroup func(groupPath, group string) error) error {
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
			if !isNamespaceMappingName(grant.Namespace) {
				return fmt.Errorf("%s.namespace %q is not a namespace name", grantPath, grant.Namespace)
			}
			key := grant.Namespace
			if _, ok := seen[key]; ok {
				return fmt.Errorf("%s contains duplicate namespace %q", groupPath, grant.Namespace)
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

// isNamespaceMappingName reports whether name can name a namespace: the default
// namespace, any other namespace, or a v2 workspace that a workspace_mappings
// entry names.
func isNamespaceMappingName(name string) bool {
	return strings.EqualFold(name, namespace.DefaultName) ||
		namespace.ValidateName(name) == nil ||
		workspace.ValidateName(name) == nil
}
