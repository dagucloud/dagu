// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package exchange

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
)

const (
	callEntra = "Microsoft Entra ID token request"

	entraEndpoint = "https://login.microsoftonline.com"

	graphResource      = "https://graph.microsoft.com"
	graphResourceUSGov = "https://graph.microsoft.us"
	graphResourceChina = "https://microsoftgraph.chinacloudapi.cn"
)

// nationalGraphs holds the Microsoft Graph resource of each national cloud
// by its authority host. A token request must name a resource of its cloud.
var nationalGraphs = map[string]string{
	"login.microsoftonline.us":         graphResourceUSGov,
	"login.chinacloudapi.cn":           graphResourceChina,
	"login.partner.microsoftonline.cn": graphResourceChina,
}

// AzureTarget is an app registration or a user-assigned managed identity
// with a federated identity credential.
type AzureTarget struct {
	TenantID string
	ClientID string
	// AuthorityHost is the URL of the cloud's Microsoft Entra ID, which must
	// be HTTPS. Empty is the global cloud's.
	AuthorityHost string
}

// Host returns the host that Azure sends the token to, or "" when
// AuthorityHost is not a URL.
func (t AzureTarget) Host() string { return hostOf(cmp.Or(t.AuthorityHost, entraEndpoint)) }

// Azure trades token at Microsoft Entra ID for an access token of the
// target's client. It returns the client ID, which the token is issued to,
// since Entra ID's answer names no identity.
//
// The access token is for Microsoft Graph, which every tenant has, and
// needs no permission there.
func (c Client) Azure(ctx context.Context, target AzureTarget, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	authority := cmp.Or(target.AuthorityHost, entraEndpoint)
	host, err := url.Parse(authority)
	if err != nil {
		return "", fmt.Errorf("authority host: %w", err)
	}
	if host.Scheme != "https" || host.Hostname() == "" {
		return "", fmt.Errorf("authority host %q: it must be an HTTPS URL", host.Redacted())
	}
	endpoint, err := url.JoinPath(cmp.Or(c.Endpoints.Entra, authority),
		url.PathEscape(target.TenantID), "oauth2/v2.0/token")
	if err != nil {
		return "", err
	}
	resource := cmp.Or(nationalGraphs[strings.ToLower(host.Hostname())], graphResource)
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {target.ClientID},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {token},
		"scope":                 {resource + "/.default"},
	}
	if _, err := c.requestToken(ctx, callEntra, endpoint, form, masking.NewValueMasker([]string{token})); err != nil {
		return "", err
	}
	return target.ClientID, nil
}
