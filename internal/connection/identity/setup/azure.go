// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	credentialNamePrefix = "dagu-"
	// maxCredentialSlug keeps the name of a federated credential, with its
	// prefix and hash, within Azure's 120 characters.
	maxCredentialSlug = 100
	// maxCredentialField is Azure's limit of each claim in a credential.
	maxCredentialField = 600
)

var (
	guidPattern            = regexp.MustCompile(`^[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
	tenantPattern          = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	notCredentialNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

type azureData struct {
	trust
	ir.AzureIdentity
	TerraformName  string
	CredentialName string
	// Credential is what az ad app federated-credential update takes. Only
	// create takes CredentialName too, since the name cannot change.
	Credential azureCredential
}

type azureCredential struct {
	Issuer    string   `json:"issuer"`
	Subject   string   `json:"subject"`
	Audiences []string `json:"audiences"`
}

// azure returns the setup of a federated identity credential for the trust on
// the application or managed identity of the target.
func azure(t trust, target ir.AzureIdentity) (*Setup, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	for _, field := range [][2]string{{"issuer", t.Issuer}, {"sub", t.Subject}, {"audience", t.Audience}} {
		if n := len(field[1]); n > maxCredentialField {
			return nil, fmt.Errorf("%s has %d characters, and Azure accepts at most %d", field[0], n, maxCredentialField)
		}
	}
	if err := checkSettings(
		setting{"tenant_id", target.TenantID, tenantPattern, "a tenant's ID or domain"},
		setting{"client_id", target.ClientID, guidPattern, "a UUID"},
	); err != nil {
		return nil, err
	}
	// Azure prints a client ID in lower case.
	target.ClientID = strings.ToLower(target.ClientID)
	return renderSetup("azure", &azureData{
		trust:          t,
		AzureIdentity:  target,
		TerraformName:  terraformName(t.scope(), target.ClientID, t.Issuer, t.Subject),
		CredentialName: credentialName(t),
		Credential: azureCredential{
			Issuer:    t.Issuer,
			Subject:   t.Subject,
			Audiences: []string{t.Audience},
		},
	})
}

// credentialName returns a name that is the same for each setup of the trust
// and differs between trusts, since a name is unique in an application.
func credentialName(t trust) string {
	slug := notCredentialNameChars.ReplaceAllString(t.scope(), "-")
	if len(slug) > maxCredentialSlug {
		slug = slug[:maxCredentialSlug]
	}
	return credentialNamePrefix + slug + "-" + shortHash(t.Issuer+"\n"+t.Subject)
}
