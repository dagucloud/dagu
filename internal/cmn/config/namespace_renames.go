// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// Keys renamed when projects became namespaces. An old key, and each
// variable or flag that sets it, still sets its new key. While namespaces
// are on, that comes with a warning until v3.1, and setting both keys is an
// error.
const (
	namespacesDirKey                = "paths.namespaces_dir"
	legacyNamespacesSwitchKey       = "experimental_projects"
	legacyNamespacesDirKey          = "paths.projects_dir"
	legacyNamespaceMappingsKey      = "project_mappings"
	legacyDefaultNamespaceAccessKey = "default_project_access"
	// legacyGrantField is the old name of the namespace field of a grant
	// in namespace_mappings.
	legacyGrantField = "project"
	// legacyNamespacesDirName is the folder, beside the default folder of
	// namespaces, that a release with projects made for their DAGs.
	legacyNamespacesDirName = "projects"
)

// renamedKey is a key with the old key it was renamed from.
type renamedKey struct {
	key, old string
	// flag is the flag that sets key, which a warning names when the old
	// flag sets old.
	flag string
}

// renamedKeys lists the renamed keys other than the switch.
var renamedKeys = []renamedKey{
	{key: namespacesDirKey, old: legacyNamespacesDirKey, flag: "--namespaces-dir"},
	{key: oidcRoleMappingKey + namespaceMappingsKey, old: oidcRoleMappingKey + legacyNamespaceMappingsKey},
	{key: oidcRoleMappingKey + defaultNamespaceAccessKey, old: oidcRoleMappingKey + legacyDefaultNamespaceAccessKey},
	{key: proxyRoleMappingKey + namespaceMappingsKey, old: proxyRoleMappingKey + legacyNamespaceMappingsKey},
	{key: proxyRoleMappingKey + defaultNamespaceAccessKey, old: proxyRoleMappingKey + legacyDefaultNamespaceAccessKey},
}

// isLegacyNamespaceKey reports whether key is the old name of a renamed key.
func isLegacyNamespaceKey(key string) bool {
	for _, renamed := range renamedKeys {
		if renamed.old == key {
			return true
		}
	}
	return false
}

// readNamespacesSwitch reports whether namespaces are on: what
// experimental_namespaces says, or experimental_projects in its place.
func (l *ConfigLoader) readNamespacesSwitch() (bool, error) {
	renamed := renamedKey{key: namespacesSwitchKey, old: legacyNamespacesSwitchKey}
	if !l.v.IsSet(renamed.old) {
		return l.v.GetBool(renamed.key), nil
	}
	if l.v.IsSet(renamed.key) {
		return false, l.bothSetError(renamed)
	}
	on := l.v.GetBool(renamed.old)
	l.v.Set(renamed.key, on)
	if on {
		l.warnRenamed(renamed)
	}
	return on, nil
}

// oidcRenamedKeys returns the renamed keys of the OIDC role mapping, the
// ones the OIDC policy reads.
func oidcRenamedKeys() []renamedKey {
	var keys []renamedKey
	for _, renamed := range renamedKeys {
		if strings.HasPrefix(renamed.key, oidcRoleMappingKey) {
			keys = append(keys, renamed)
		}
	}
	return keys
}

// readRenamedKeys sets each of keys that its old key gives to the old key's
// value. on reports whether namespaces are on.
func (l *ConfigLoader) readRenamedKeys(keys []renamedKey, on bool) error {
	for _, renamed := range keys {
		readOld, err := l.readsOldKey(renamed, on)
		if err != nil {
			return err
		}
		if !readOld {
			continue
		}
		l.v.Set(renamed.key, l.v.Get(renamed.old))
		if renamed.key == proxyRoleMappingKey+namespaceMappingsKey && l.trustedProxyLegacyNamespaceMappingsSet {
			l.trustedProxyNamespaceMappings = l.trustedProxyLegacyNamespaceMappings
			l.trustedProxyNamespaceMappingsSet = true
		}
		if on {
			l.warnRenamed(renamed)
		}
	}
	return nil
}

// readsOldKey reports whether the old key of renamed gives the setting: the
// configuration sets it and not the new key. Setting both is an error while
// namespaces are on, which on reports; while they are off, the new key wins,
// as nothing reads either. A path follows Viper's precedence instead, so
// Dagu Desktop's profile, which records the new key, wins over a config
// file that sets the old one.
func (l *ConfigLoader) readsOldKey(renamed renamedKey, on bool) (bool, error) {
	var oldRank, newRank int
	switch renamed.key {
	case namespacesDirKey:
		oldRank, newRank = l.pathRank(renamed.old), l.pathRank(renamed.key)
	case proxyRoleMappingKey + namespaceMappingsKey:
		oldRank = rankIf(l.trustedProxyLegacyNamespaceMappingsSet || l.v.IsSet(renamed.old))
		newRank = rankIf(l.trustedProxyNamespaceMappingsSet || l.v.IsSet(renamed.key))
	default:
		oldRank, newRank = rankIf(l.v.IsSet(renamed.old)), rankIf(l.v.IsSet(renamed.key))
	}
	switch {
	case oldRank == 0 || oldRank < newRank:
		return false, nil
	case oldRank > newRank:
		return true, nil
	case on:
		return false, l.bothSetError(renamed)
	default:
		return false, nil
	}
}

// pathRank ranks the source that gives the path key by the precedence Load
// applies: a flag, Dagu Desktop's profile, a variable, a config file. It is
// zero for a default.
func (l *ConfigLoader) pathRank(key string) int {
	source := l.valueSource(key)
	switch source.Kind {
	case SourceKindFlag:
		return 4
	case SourceKindFile:
		if l.desktop != nil && source.Name == l.desktop.settingsFile {
			return 3
		}
		return 1
	case SourceKindEnv:
		return 2
	case SourceKindDefault:
	}
	return 0
}

// rankIf ranks a key that the configuration sets above an unset one.
func rankIf(set bool) int {
	if set {
		return 1
	}
	return 0
}

// warnRenamed warns that the old key of renamed is read as its new key and
// has Settings report the old key's value.
func (l *ConfigLoader) warnRenamed(renamed renamedKey) {
	l.reportLegacyKey(renamed.key, renamed.old)
	newName := l.keyName(renamed.key)
	if _, ok := l.flags[renamed.old]; ok && renamed.flag != "" {
		newName = renamed.flag
	}
	l.warnings = append(l.warnings, fmt.Sprintf("%s is read as %s until v3.1; rename it",
		l.keyName(renamed.old), newName))
}

func (l *ConfigLoader) bothSetError(renamed renamedKey) error {
	oldName := l.keyName(renamed.old)
	return fmt.Errorf("%s and %s are both set; remove %s", oldName, l.keyName(renamed.key), oldName)
}

// keyName names key as the configuration sets it: the flag or variable that
// sets it, else the key.
func (l *ConfigLoader) keyName(key string) string {
	if source := l.valueSource(key); source.Kind == SourceKindFlag || source.Kind == SourceKindEnv {
		return source.Name
	}
	return key
}

// readLegacyGrants moves the project field of each grant of the namespace
// mappings of def to its namespace field, with a warning for each mapping
// that has one. A grant that sets both is an error.
func (l *ConfigLoader) readLegacyGrants(def *Definition) error {
	if def.Auth == nil {
		return nil
	}
	mappings := make(map[string]map[string][]NamespaceMappingGrant)
	if def.Auth.OIDC != nil && def.Auth.OIDC.RoleMapping != nil {
		mappings[oidcRoleMappingKey+namespaceMappingsKey] = def.Auth.OIDC.RoleMapping.NamespaceMappings
	}
	if def.Auth.Proxy != nil && def.Auth.Proxy.RoleMapping != nil {
		mappings[proxyRoleMappingKey+namespaceMappingsKey] = def.Auth.Proxy.RoleMapping.NamespaceMappings
	}
	for _, key := range []string{oidcRoleMappingKey + namespaceMappingsKey, proxyRoleMappingKey + namespaceMappingsKey} {
		moved, err := moveLegacyGrants(key, mappings[key])
		if err != nil {
			return err
		}
		if moved {
			l.warnings = append(l.warnings, fmt.Sprintf(
				"%s: the %s field of a grant is read as namespace until v3.1; rename it", key, legacyGrantField))
		}
	}
	return nil
}

// moveLegacyGrants moves the project field of each grant of mappings, the
// value of key, to its namespace field, and reports whether one had it.
func moveLegacyGrants(key string, mappings map[string][]NamespaceMappingGrant) (bool, error) {
	moved := false
	for group, grants := range mappings {
		for i := range grants {
			grant := &grants[i]
			if grant.LegacyNamespace == "" {
				continue
			}
			if grant.Namespace != "" {
				return false, fmt.Errorf("%s: a grant of group %q sets namespace and %s; remove %s",
					key, group, legacyGrantField, legacyGrantField)
			}
			grant.Namespace, grant.LegacyNamespace = grant.LegacyNamespace, ""
			moved = true
		}
	}
	return moved, nil
}

// readLegacyNamespacesDir keeps the DAGs of namespaces where a release with
// projects put them by default, since steps and scripts may name their
// files: while paths.namespaces_dir is not set and its default folder does
// not exist, the projects folder beside it is the folder of namespaces when
// it exists and is not a state folder of paths.data_dir.
func (l *ConfigLoader) readLegacyNamespacesDir(cfg *Config) {
	paths := &cfg.Paths
	if paths.Explicit.NamespacesDir || paths.NamespacesDir == "" || fileutil.FileExists(paths.NamespacesDir) {
		return
	}
	legacy := filepath.Join(filepath.Dir(paths.NamespacesDir), legacyNamespacesDirName)
	if legacy == filepath.Join(paths.DataDir, legacyNamespacesDirName) || !fileutil.IsDir(legacy) {
		return
	}
	if cfg.NamespacesEnabled {
		l.warnings = append(l.warnings, fmt.Sprintf(
			"the DAGs of namespaces stay in %s, where a release with projects put them; "+
				"before v3.1, rename that folder to %s or set %s to it", legacy, paths.NamespacesDir, namespacesDirKey))
	}
	paths.NamespacesDir = legacy
}
