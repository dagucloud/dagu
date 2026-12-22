// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"regexp"
	"strings"
)

// AzureTarget is the Microsoft Entra ID application or the managed identity
// that a DAG signs in as.
type AzureTarget struct {
	// TenantID is the tenant to apply the setup in.
	TenantID string
	// ClientID is the client ID of the application or managed identity.
	ClientID string
	// ManagedIdentity locates the user-assigned managed identity of
	// ClientID. It is nil for an application.
	ManagedIdentity *AzureManagedIdentity
}

// AzureManagedIdentity is the resource of a user-assigned managed identity
// in the subscription that the Azure CLI or the azurerm provider uses.
type AzureManagedIdentity struct {
	ResourceGroup string
	Name          string
}

const (
	credentialNamePrefix = "dagu-"
	// maxCredentialSlug keeps the name of a federated credential, with its
	// prefix and hash, within Azure's 120 characters.
	maxCredentialSlug = 100
	// maxCredentialField is Azure's limit of each claim in a credential.
	maxCredentialField = 600
)

var (
	guidPattern   = regexp.MustCompile(`^[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	// resourceGroupPattern covers the ASCII names that Azure takes.
	resourceGroupPattern   = regexp.MustCompile(`^[A-Za-z0-9_().-]{0,89}[A-Za-z0-9_()-]$`)
	managedIdentityPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{2,127}$`)
	notCredentialNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

type azureData struct {
	Trust
	AzureTarget
	TerraformName  string
	CredentialName string
	// Credential is the body that az ad app federated-credential takes.
	Credential azureCredential
}

type azureCredential struct {
	Name      string   `json:"name"`
	Issuer    string   `json:"issuer"`
	Subject   string   `json:"subject"`
	Audiences []string `json:"audiences"`
}

// Azure returns the setup of a federated identity credential for the trust on
// the application or managed identity.
func Azure(trust Trust, target AzureTarget) (*Setup, error) {
	data, err := newAzureData(trust, target)
	if err != nil {
		return nil, err
	}
	return renderSetup("azure", data)
}

func newAzureData(trust Trust, target AzureTarget) (*azureData, error) {
	if err := trust.validate(); err != nil {
		return nil, err
	}
	for _, field := range [][2]string{{"issuer", trust.Issuer}, {"sub", trust.Subject}, {"audience", trust.Audience}} {
		if n := len(field[1]); n > maxCredentialField {
			return nil, fmt.Errorf("%s has %d characters, and Azure accepts at most %d", field[0], n, maxCredentialField)
		}
	}
	settings := []setting{
		{"tenant_id", target.TenantID, tenantPattern, "a tenant's ID or domain"},
		{"client_id", target.ClientID, guidPattern, "a UUID"},
	}
	if identity := target.ManagedIdentity; identity != nil {
		settings = append(settings,
			setting{"resource group", identity.ResourceGroup, resourceGroupPattern, "the name of a resource group"},
			setting{"managed identity", identity.Name, managedIdentityPattern, "the name of a managed identity"})
	}
	if err := checkSettings(settings...); err != nil {
		return nil, err
	}
	// Azure prints a client ID in lower case, and the documents compare it.
	target.ClientID = strings.ToLower(target.ClientID)
	name := credentialName(trust)
	return &azureData{
		Trust:          trust,
		AzureTarget:    target,
		TerraformName:  terraformName(trust.scope(), target.ClientID, trust.Issuer, trust.Subject),
		CredentialName: name,
		Credential: azureCredential{
			Name:      name,
			Issuer:    trust.Issuer,
			Subject:   trust.Subject,
			Audiences: []string{trust.Audience},
		},
	}, nil
}

// credentialName returns a name that is the same for each setup of the trust
// and differs between trusts, since a name is unique in an application.
func credentialName(trust Trust) string {
	slug := notCredentialNameChars.ReplaceAllString(trust.scope(), "-")
	if len(slug) > maxCredentialSlug {
		slug = slug[:maxCredentialSlug]
	}
	return credentialNamePrefix + slug + "-" + shortHash(trust.Issuer+"\n"+trust.Subject)
}
