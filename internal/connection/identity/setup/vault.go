// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"regexp"
	"strings"
)

// VaultTarget is the role of a Vault JWT auth mount that a DAG logs in with.
type VaultTarget struct {
	// Address is Vault's URL.
	Address string
	// Mount is the path of the JWT auth mount. The mount serves this server
	// alone, since a Vault mount has one list of keys.
	Mount string
	// Role is the name of the role to write.
	Role string
	// Namespace is the Vault Enterprise namespace of the mount, or empty.
	Namespace string
}

var (
	addressPattern   = regexp.MustCompile(`^https?` + urlAfterScheme)
	vaultPathPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)
	// vaultRolePattern is the pattern of Vault's own route.
	vaultRolePattern = regexp.MustCompile(`^\w(?:[\w.-]*\w)?$`)
)

type vaultData struct {
	Trust
	VaultTarget
	// PublicKeys holds one PEM block per key.
	PublicKeys []string
	Config     vaultConfig
	RoleConfig vaultRole
}

type vaultConfig struct {
	BoundIssuer          string   `json:"bound_issuer"`
	JWTSupportedAlgs     []string `json:"jwt_supported_algs"`
	JWTValidationPubKeys []string `json:"jwt_validation_pubkeys"`
}

type vaultRole struct {
	RoleType       string            `json:"role_type"`
	BoundAudiences []string          `json:"bound_audiences"`
	BoundSubject   string            `json:"bound_subject"`
	BoundClaims    map[string]string `json:"bound_claims"`
	UserClaim      string            `json:"user_claim"`
}

// Vault returns the setup of a JWT auth mount for the trust's issuer, and of
// a role that a token with its subject and audience may log in with. jwks is
// the JSON Web Key Set that the server publishes, which Vault verifies tokens
// with.
func Vault(trust Trust, target VaultTarget, jwks []byte) (*Setup, error) {
	data, err := newVaultData(trust, target, jwks)
	if err != nil {
		return nil, err
	}
	terraform, err := render("vault.tf.tmpl", data)
	if err != nil {
		return nil, err
	}
	cli, err := render("vault.sh.tmpl", data)
	if err != nil {
		return nil, err
	}
	return &Setup{Terraform: terraform, CLI: cli}, nil
}

func newVaultData(trust Trust, target VaultTarget, jwks []byte) (*vaultData, error) {
	// Vault prints a mount and a namespace with a trailing slash.
	target.Address = strings.TrimRight(target.Address, "/")
	target.Mount = strings.Trim(target.Mount, "/")
	target.Namespace = strings.Trim(target.Namespace, "/")

	if err := trust.validate(); err != nil {
		return nil, err
	}
	if err := checkSetting("address", target.Address, addressPattern, "an http or https URL without a query"); err != nil {
		return nil, err
	}
	if err := checkSetting("mount", target.Mount, vaultPathPattern, "the path of an auth mount"); err != nil {
		return nil, err
	}
	if err := checkSetting("role", target.Role, vaultRolePattern,
		"letters, digits, and any of _.-, starting and ending with a letter, a digit, or _"); err != nil {
		return nil, err
	}
	if target.Namespace != "" {
		if err := checkSetting("vault_namespace", target.Namespace, vaultPathPattern,
			"the path of a namespace"); err != nil {
			return nil, err
		}
	}
	set, err := parseJWKS(jwks)
	if err != nil {
		return nil, err
	}
	keys, err := set.pems()
	if err != nil {
		return nil, err
	}
	return &vaultData{
		Trust:       trust,
		VaultTarget: target,
		PublicKeys:  keys,
		Config: vaultConfig{
			BoundIssuer:          trust.Issuer,
			JWTSupportedAlgs:     []string{signingAlgorithm},
			JWTValidationPubKeys: keys,
		},
		RoleConfig: vaultRole{
			RoleType:       "jwt",
			BoundAudiences: []string{trust.Audience},
			BoundSubject:   trust.Subject,
			BoundClaims:    map[string]string{"iss": trust.Issuer},
			UserClaim:      "sub",
		},
	}, nil
}
