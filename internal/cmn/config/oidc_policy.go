// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/spf13/viper"
)

// OIDCPolicyLoader loads the effective login-time OIDC policy.
type OIDCPolicyLoader struct {
	configFiles []string
	fallback    OIDCPolicy
	namespaces  bool
}

// NewOIDCPolicyLoader creates a loader for the files used at startup.
// namespaces reports whether namespaces are on, which decides the mapping keys
// the loader reads.
func NewOIDCPolicyLoader(configFiles []string, fallback OIDCPolicy, namespaces bool) *OIDCPolicyLoader {
	return &OIDCPolicyLoader{
		configFiles: append([]string(nil), configFiles...),
		fallback:    fallback,
		namespaces:  namespaces,
	}
}

// Load returns the current effective OIDC policy.
func (l *OIDCPolicyLoader) Load() (OIDCPolicy, error) {
	if len(l.configFiles) == 0 {
		return l.fallback, nil
	}

	v := viper.New()
	v.SetConfigType("yaml")
	bindOIDCPolicyEnvironment(v)

	for i, filename := range l.configFiles {
		data, err := os.ReadFile(filename) //nolint:gosec // the config files the server loaded at startup
		if err != nil {
			return OIDCPolicy{}, fmt.Errorf("read OIDC policy config %q: %w", filename, err)
		}
		if i == 0 {
			if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
				return OIDCPolicy{}, fmt.Errorf("read OIDC policy config %q: %w", filename, err)
			}
			continue
		}
		if err := v.MergeConfig(bytes.NewReader(data)); err != nil {
			return OIDCPolicy{}, fmt.Errorf("merge OIDC policy config %q: %w", filename, err)
		}
	}

	if err := checkForLegacyKeys(v); err != nil {
		return OIDCPolicy{}, err
	}

	configLoader := NewConfigLoader(v, WithService(ServiceServer))
	if err := configLoader.loadOIDCWorkspaceMappingsEnv(); err != nil {
		return OIDCPolicy{}, err
	}
	if l.namespaces {
		if err := configLoader.loadOIDCNamespaceMappingsEnv(); err != nil {
			return OIDCPolicy{}, err
		}
		if err := configLoader.readRenamedKeys(oidcRenamedKeys(), true); err != nil {
			return OIDCPolicy{}, err
		}
	}

	var def Definition
	if err := v.Unmarshal(&def); err != nil {
		return OIDCPolicy{}, fmt.Errorf("unmarshal OIDC policy config: %w", err)
	}
	if l.namespaces {
		// Startup already warned about each old key and grant field.
		if err := configLoader.readLegacyGrants(&def); err != nil {
			return OIDCPolicy{}, err
		}
	}

	cfg := Config{Server: Server{Auth: Auth{OIDC: AuthOIDC{AutoSignup: true}}}}
	if def.Auth != nil {
		configLoader.loadOIDCAuth(&cfg, def.Auth)
	}
	configLoader.setAuthDefaults(&cfg)
	roleMapping := &cfg.Server.Auth.OIDC.RoleMapping
	if l.namespaces {
		// Startup already warned about each workspace key read in place.
		if _, err := configLoader.readOIDCNamespaceAccess(roleMapping); err != nil {
			return OIDCPolicy{}, err
		}
	} else {
		roleMapping.NamespaceMappings, roleMapping.DefaultNamespaceAccess, roleMapping.DefaultAccessFromWorkspaceKey = nil, "", false
	}

	policy := cfg.Server.Auth.OIDC.Policy()
	if _, err := auth.ParseRole(policy.RoleMapping.DefaultRole); err != nil {
		return OIDCPolicy{}, fmt.Errorf("OIDC roleMapping.defaultRole: %w", err)
	}
	if err := validateOIDCMappings(policy.RoleMapping, l.namespaces); err != nil {
		return OIDCPolicy{}, err
	}
	return policy, nil
}

func bindOIDCPolicyEnvironment(v *viper.Viper) {
	prefix := strings.ToUpper(AppSlug) + "_"
	for _, binding := range envBindings {
		if !strings.HasPrefix(binding.key, "auth.oidc.") {
			continue
		}
		_ = v.BindEnv(binding.key, prefix+binding.env)
	}
}
