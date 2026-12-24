// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// vaultPathSegment is a segment of a mount or a namespace. Not every
	// character is a dot, since the Vault CLI resolves a segment .. to
	// another path.
	vaultPathSegment = `[A-Za-z0-9_.-]*[A-Za-z0-9_-][A-Za-z0-9_.-]*`
	vaultPath        = vaultPathSegment + `(?:/` + vaultPathSegment + `)*`
)

var (
	vaultPathPattern      = regexp.MustCompile(`^` + vaultPath + `$`)
	vaultNamespacePattern = regexp.MustCompile(`^(?:` + vaultPath + `)?$`)
	// vaultRolePattern is the pattern of Vault's own route.
	vaultRolePattern = regexp.MustCompile(`^\w(?:[\w.-]*\w)?$`)
)

type vaultData struct {
	trust
	ir.VaultIdentity
	Config     vaultConfig
	RoleConfig vaultRole
	// ServerName names the Terraform block that a server needs once in the
	// mount, and TerraformName that of the role.
	ServerName    string
	TerraformName string
}

type vaultConfig struct {
	BoundIssuer          string   `json:"bound_issuer"`
	JWTSupportedAlgs     []string `json:"jwt_supported_algs"`
	JWTValidationPubKeys []string `json:"jwt_validation_pubkeys"`
}

type vaultRole struct {
	RoleType       string           `json:"role_type"`
	UserClaim      string           `json:"user_claim"`
	BoundAudiences []string         `json:"bound_audiences"`
	BoundClaims    vaultBoundClaims `json:"bound_claims"`
}

// vaultBoundClaims are the claims that a role requires. A claim with a list
// must have one of its values, so a role takes the subs of several DAGs, for
// which bound_subject has no room.
type vaultBoundClaims struct {
	Issuer   string   `json:"iss"`
	Subjects []string `json:"sub"`
}

// vault returns the setup of a JWT auth mount for the trust's issuer, and of
// a role that a token with its subject and audience may log in with. The mount
// serves this server alone, since a Vault mount has one list of keys. jwks is
// the JSON Web Key Set that the server publishes, which Vault verifies tokens
// with.
func vault(t trust, target ir.VaultIdentity, jwks []byte) (*Setup, error) {
	// Vault prints a mount and a namespace with a trailing slash.
	target.Address = strings.TrimRight(target.Address, "/")
	target.Mount = strings.Trim(target.Mount, "/")
	target.Namespace = strings.Trim(target.Namespace, "/")

	if err := t.validate(); err != nil {
		return nil, err
	}
	if err := checkSettings(
		setting{"address", target.Address, httpsURLPattern, "an https URL without user, query, and fragment"},
		setting{"mount", target.Mount, vaultPathPattern, "the path of an auth mount"},
		setting{"role", target.Role, vaultRolePattern,
			"letters, digits, and any of _.-, starting and ending with a letter, a digit, or _"},
		setting{"vault_namespace", target.Namespace, vaultNamespacePattern, "empty or the path of a namespace"},
	); err != nil {
		return nil, err
	}
	_, keys, err := parseJWKS(jwks)
	if err != nil {
		return nil, err
	}
	return renderSetup("vault", &vaultData{
		trust:         t,
		VaultIdentity: target,
		Config: vaultConfig{
			BoundIssuer:          t.Issuer,
			JWTSupportedAlgs:     []string{signingAlgorithm},
			JWTValidationPubKeys: keys,
		},
		RoleConfig: vaultRole{
			RoleType:       "jwt",
			UserClaim:      "sub",
			BoundAudiences: []string{t.Audience},
			BoundClaims:    vaultBoundClaims{Issuer: t.Issuer, Subjects: []string{t.Subject}},
		},
		ServerName:    terraformName("server", target.Address, target.Namespace, target.Mount),
		TerraformName: terraformName(target.Role, target.Address, target.Namespace, target.Mount, target.Role),
	})
}
