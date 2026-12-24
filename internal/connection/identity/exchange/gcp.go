// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package exchange

import (
	"cmp"
	"context"
	"net/url"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
)

const (
	callGoogleSTS           = "Google STS token exchange"
	callGenerateAccessToken = "Google IAM generateAccessToken" //nolint:gosec // the name of a call

	googleSTSEndpoint            = "https://sts.googleapis.com"
	googleIAMCredentialsEndpoint = "https://iamcredentials.googleapis.com" //nolint:gosec // a fixed endpoint, not a credential

	// googleScope covers both the STS exchange and generateAccessToken. IAM
	// decides what the token may do.
	googleScope = "https://www.googleapis.com/auth/cloud-platform"
)

// GCPTarget is a provider of a workload identity pool.
type GCPTarget struct {
	// PoolProvider is the provider's resource name, as in
	// projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>.
	PoolProvider string
	// ServiceAccount is the email of the service account to impersonate, or
	// empty for direct access by the pool's principal.
	ServiceAccount string
}

// Host returns the host that GCP sends the token to.
func (GCPTarget) Host() string { return hostOf(googleSTSEndpoint) }

// GCP trades token at Google's Security Token Service and, for a target
// with a service account, trades the result for a token of that account. It
// returns the service account. Without one it returns "", since the service
// answers alike whether or not the pool's principal has a role.
func (c Client) GCP(ctx context.Context, target GCPTarget, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	secrets := masking.NewValueMasker([]string{token})

	endpoint, err := url.JoinPath(cmp.Or(c.Endpoints.GoogleSTS, googleSTSEndpoint), "v1/token")
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"audience":             {"//iam.googleapis.com/" + target.PoolProvider},
		"scope":                {googleScope},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:jwt"},
		"subject_token":        {token},
	}
	federated, err := c.requestToken(ctx, callGoogleSTS, endpoint, form, secrets)
	if err != nil {
		return "", err
	}
	if target.ServiceAccount == "" {
		return "", nil
	}
	secrets.Add(federated)
	if err := c.impersonate(ctx, target.ServiceAccount, federated, secrets); err != nil {
		return "", err
	}
	return target.ServiceAccount, nil
}

// impersonate gets a token of the service account account with bearer, a
// token of the pool's principal.
func (c Client) impersonate(ctx context.Context, account, bearer string, secrets *masking.Masker) error {
	endpoint, err := url.JoinPath(cmp.Or(c.Endpoints.GoogleIAMCredentials, googleIAMCredentialsEndpoint),
		"v1/projects/-/serviceAccounts", url.PathEscape(account)+":generateAccessToken")
	if err != nil {
		return err
	}
	req, err := newRequest(ctx, endpoint, "application/json", `{"scope":["`+googleScope+`"]}`)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	var granted struct {
		AccessToken string `json:"accessToken"`
	}
	if err := c.do(callGenerateAccessToken, req, secrets, &granted); err != nil {
		return err
	}
	if granted.AccessToken == "" {
		return errNoAccessToken(callGenerateAccessToken)
	}
	return nil
}
