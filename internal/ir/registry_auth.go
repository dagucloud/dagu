// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"maps"
	"slices"

	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// AuthConfig is the login for a container registry. The password and the
// encoded login are each given either as a literal or as a secret registry
// ref, never both.
type AuthConfig struct {
	// Username is the user name.
	Username string `json:"username,omitempty"`
	// Password is the password or access token.
	Password string `json:"password,omitempty"`
	// PasswordSecret is the secret registry ref of the password.
	PasswordSecret string `json:"passwordSecret,omitempty"`
	// Auth is the user name and the password in one, as
	// base64(username:password) or as a JSON object.
	Auth string `json:"auth,omitempty"`
	// AuthSecret is the secret registry ref of Auth.
	AuthSecret string `json:"authSecret,omitempty"`
}

// ParseAuthConfig parses the login at path. The password and auth are a
// string or {secret: <ref>}. Errors name the field and never include a
// literal credential.
func ParseAuthConfig(path string, username string, password, auth any) (*AuthConfig, error) {
	cfg := &AuthConfig{Username: username}
	var errs ErrorList
	var err error
	if cfg.Password, cfg.PasswordSecret, err = parseCredential(path+".password", password, false); err != nil {
		errs = append(errs, err)
	}
	if cfg.Auth, cfg.AuthSecret, err = parseCredential(path+".auth", auth, false); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return cfg, nil
}

// Override returns c with the fields that other sets. A credential of other
// replaces that of c whatever the form of either.
func (c AuthConfig) Override(other AuthConfig) AuthConfig {
	if other.Username != "" {
		c.Username = other.Username
	}
	if other.Password != "" || other.PasswordSecret != "" {
		c.Password, c.PasswordSecret = other.Password, other.PasswordSecret
	}
	if other.Auth != "" || other.AuthSecret != "" {
		c.Auth, c.AuthSecret = other.Auth, other.AuthSecret
	}
	return c
}

// WithSecrets returns c with the values of its secret refs, which values
// holds by ref, in the place of the refs.
func (c AuthConfig) WithSecrets(values map[string]string) AuthConfig {
	if c.PasswordSecret != "" {
		c.Password, c.PasswordSecret = values[c.PasswordSecret], ""
	}
	if c.AuthSecret != "" {
		c.Auth, c.AuthSecret = values[c.AuthSecret], ""
	}
	return c
}

// RegistryAuthSecretRefs returns the secret refs that the logins of auths, by
// registry, use, each named by its field path under path.
func RegistryAuthSecretRefs(path string, auths map[string]*AuthConfig) []secretref.Ref {
	var refs []secretref.Ref
	for _, registry := range slices.Sorted(maps.Keys(auths)) {
		auth := auths[registry]
		if auth.PasswordSecret != "" {
			refs = append(refs, secretref.Ref{Name: path + "." + registry + ".password", Ref: auth.PasswordSecret})
		}
		if auth.AuthSecret != "" {
			refs = append(refs, secretref.Ref{Name: path + "." + registry + ".auth", Ref: auth.AuthSecret})
		}
	}
	return refs
}

// cloneRegistryAuths returns a copy that shares no pointers with auths.
func cloneRegistryAuths(auths map[string]*AuthConfig) map[string]*AuthConfig {
	cloned := make(map[string]*AuthConfig, len(auths))
	for registry, auth := range auths {
		copied := *auth
		cloned[registry] = &copied
	}
	return cloned
}
