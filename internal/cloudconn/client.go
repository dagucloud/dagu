// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cloudconn asks Dagu Cloud for the accounts it holds for this
// server's workspace, and for their tokens (RFC 034, RFC 037), and gives it the
// public keys of this server's identity tokens (RFC 043).
package cloudconn

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/license"
)

const (
	listPath  = "/api/v1/servers/connections/list"
	tokenPath = "/api/v1/servers/connections/token" //nolint:gosec // a URL path, not a credential
	keysPath  = "/api/v1/servers/identity/keys"
	// githubPagePath is Dagu Console's page that links GitHub accounts, and
	// githubInstallPath the address that starts linking one.
	githubPagePath    = "/settings/github"
	githubInstallPath = githubPagePath + "/install"
	// workspaceParam names the workspace that a Dagu Console link opens.
	workspaceParam = "ws"
	// githubWeb is where GitHub's pages are.
	githubWeb = "https://github.com/"
	// replyLimit bounds what is read of Dagu Cloud's answer.
	replyLimit = 1 << 20
	// requestTimeout bounds each request to Dagu Cloud.
	requestTimeout = 30 * time.Second
)

// Codes of Dagu Cloud's refusals.
const (
	// CodeNotConnected: the workspace holds no such account.
	CodeNotConnected = "not_connected"
	// CodeReconnect: the provider refused the account's access, or the
	// account is suspended, until someone connects it again in Dagu Console.
	CodeReconnect = "reconnect"
	// CodeResourceNotGranted: the account does not reach the resource.
	CodeResourceNotGranted = "resource_not_granted"
	// CodeScopeNotGranted: the account was not granted a scope asked for.
	CodeScopeNotGranted = "scope_not_granted"
	// CodeNeedsPlan: the workspace has neither a plan nor a trial.
	CodeNeedsPlan = "needs_plan"
	// CodeIssuerElsewhere: another workspace published keys for this server's
	// ID first, so its identity issuer is that workspace's.
	CodeIssuerElsewhere = "issuer_elsewhere"
	// CodeKeyProofRequired: Dagu Cloud has other keys for this server than the
	// ones sent, and replaces them only with a proof signed by one of them.
	CodeKeyProofRequired = "key_proof_required"
	// CodeClockSkew: that proof has expired or is not valid yet, since the clock
	// of this server is wrong.
	CodeClockSkew = "clock_skew"
)

// ErrNotConnected means this server is not connected to Dagu Cloud.
var ErrNotConnected = errors.New("this server is not connected to Dagu Cloud; connect it in the license settings")

// Account is an account that Dagu Cloud holds for the workspace.
type Account struct {
	Provider connection.Provider `json:"provider"`
	// Account is the account's name: an address, or a GitHub login.
	Account string `json:"account"`
	// AccountID is the ID Dagu Cloud keys the account by.
	AccountID string   `json:"account_id"`
	Scopes    []string `json:"scopes"`
	// Status is "connected" or "needs_reconnect", with Reason.
	Status      string `json:"status"`
	Reason      string `json:"reason"`
	ConnectedBy string `json:"connected_by"`
	// ConfigureURL is GitHub's page where a GitHub account's owner chooses
	// the repositories that the GitHub App reaches, or empty.
	ConfigureURL string `json:"configure_url"`
}

// TokenRequest asks for a token of one account.
type TokenRequest struct {
	Provider  connection.Provider
	AccountID string
	// Resource names what the token is for: for GitHub, one repository as
	// owner/name, or empty for a token that only lists repositories.
	Resource string
	Scopes   []string
	// MinTTL is how long the token must stay valid.
	MinTTL time.Duration
	// Rejected is a token the provider refused, which Dagu Cloud replaces.
	Rejected string
}

// Token is an access token that Dagu Cloud handed out.
type Token struct {
	AccessToken string   `json:"access_token"`
	ExpiresIn   int64    `json:"expires_in"`
	Scopes      []string `json:"scopes"`
	Account     string   `json:"account"`
	AccountID   string   `json:"account_id"`
}

// IdentityIssuer is what Dagu Cloud serves for a server's identity tokens.
type IdentityIssuer struct {
	Issuer string        `json:"issuer"`
	JWKS   identity.JWKS `json:"jwks"`
}

// RefusalError is Dagu Cloud's refusal of a request.
type RefusalError struct {
	Status  int
	Code    string
	Message string
	// ConnectURL is the Dagu Console page that fixes the refusal, if any.
	ConnectURL string
	// KeyIDs are the keys that can sign the proof that Dagu Cloud asks for with
	// CodeKeyProofRequired.
	KeyIDs []string
}

func (e *RefusalError) Error() string {
	message := cmp.Or(e.Message, http.StatusText(e.Status))
	if e.ConnectURL != "" {
		return fmt.Sprintf("Dagu Cloud: %s (%s)", message, e.ConnectURL)
	}
	return "Dagu Cloud: " + message
}

// AccountGone reports whether the refusal is about the account itself, which
// someone fixes in Dagu Console, rather than about one request.
func (e *RefusalError) AccountGone() bool {
	return e.Code == CodeNotConnected || e.Code == CodeReconnect
}

// Client asks Dagu Cloud with this server's license credentials.
type Client struct {
	credentials func() (license.CloudCredentials, bool)
	http        *http.Client
	// githubAPI is GitHub's REST API, or a fake's; empty is GitHub's.
	githubAPI string
}

// New returns a client that reads the server's credentials from
// credentials. A nil credentials means the server is never connected.
func New(credentials func() (license.CloudCredentials, bool)) *Client {
	return &Client{credentials: credentials, http: license.NewHTTPClient(requestTimeout)}
}

// ForServer returns a client that reads the credentials which the server's
// license activation keeps in store. Without the license's public key, the
// client is never connected and the error says why.
func ForServer(store license.ActivationStore, cloudURL string) (*Client, error) {
	key, err := license.PublicKey()
	if err != nil {
		return New(nil), fmt.Errorf("load the license public key: %w", err)
	}
	return New(license.StoredCloudCredentials(store, key, cloudURL)), nil
}

// Connected reports whether the server is connected to Dagu Cloud.
func (c *Client) Connected() bool {
	_, ok := c.creds()
	return ok
}

// LicenseID returns the ID of the license that the server is connected to Dagu
// Cloud with, or "" while it is not connected.
func (c *Client) LicenseID() string {
	creds, _ := c.creds()
	return creds.LicenseID
}

// GitHubPage returns the URL of Dagu Console's page that links GitHub
// accounts to the workspace, or "" while the server is not connected.
func (c *Client) GitHubPage() string {
	return c.consolePage(githubPagePath)
}

// GitHubInstall returns the URL that starts linking a GitHub account to the
// workspace in Dagu Console, or "" while the server is not connected.
func (c *Client) GitHubInstall() string {
	return c.consolePage(githubInstallPath)
}

// consolePage returns the URL of path in Dagu Console, naming the
// workspace, so that a session in another workspace is asked to switch.
func (c *Client) consolePage(path string) string {
	creds, ok := c.creds()
	if !ok {
		return ""
	}
	page := strings.TrimRight(creds.CloudURL, "/") + path
	if creds.WorkspaceID != "" {
		page += "?" + url.Values{workspaceParam: {creds.WorkspaceID}}.Encode()
	}
	return page
}

// List returns the accounts that Dagu Cloud holds for the workspace. A
// configure URL is kept only on GitHub, as the admin follows it as one.
func (c *Client) List(ctx context.Context) ([]Account, error) {
	var accounts []Account
	if err := c.post(ctx, listPath, map[string]any{}, &accounts); err != nil {
		return nil, err
	}
	for i := range accounts {
		if !strings.HasPrefix(accounts[i].ConfigureURL, githubWeb) {
			accounts[i].ConfigureURL = ""
		}
	}
	return accounts, nil
}

// Token returns a token of the account that req names.
func (c *Client) Token(ctx context.Context, req TokenRequest) (Token, error) {
	body := map[string]any{
		"provider":   req.Provider,
		"account_id": req.AccountID,
		"scopes":     req.Scopes,
		"min_ttl":    int64(req.MinTTL / time.Second),
	}
	if req.Resource != "" {
		body["resource"] = req.Resource
	}
	if req.Rejected != "" {
		body["rejected"] = req.Rejected
	}
	var token Token
	if err := c.post(ctx, tokenPath, body, &token); err != nil {
		return Token{}, err
	}
	if token.AccessToken == "" {
		return Token{}, errors.New("the access token from Dagu Cloud is empty")
	}
	return token, nil
}

// PublishIdentityKeys replaces the public keys that Dagu Cloud serves for this
// server's identity tokens with keys, and returns what it serves from then on.
// Unless it is empty, proof tells that keys are this server's, as
// identity.KeySet.ProveUpload does. Dagu Cloud needs it to replace keys that it
// has for the server, and refuses with CodeKeyProofRequired without it.
func (c *Client) PublishIdentityKeys(ctx context.Context, keys identity.JWKS, proof string) (IdentityIssuer, error) {
	body := map[string]any{"jwks": keys}
	if proof != "" {
		body["proof"] = proof
	}
	var served IdentityIssuer
	if err := c.post(ctx, keysPath, body, &served); err != nil {
		return IdentityIssuer{}, err
	}
	return served, nil
}

func (c *Client) creds() (license.CloudCredentials, bool) {
	if c.credentials == nil {
		return license.CloudCredentials{}, false
	}
	return c.credentials()
}

// post sends body, with the server's license and server IDs, to path, and
// decodes Dagu Cloud's answer into out.
func (c *Client) post(ctx context.Context, path string, body map[string]any, out any) error {
	creds, ok := c.creds()
	if !ok {
		return ErrNotConnected
	}
	body["license_id"] = creds.LicenseID
	body["server_id"] = creds.ServerID
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(creds.CloudURL, "/")+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+creds.HeartbeatSecret)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("reaching Dagu Cloud: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	reply, err := io.ReadAll(io.LimitReader(res.Body, replyLimit))
	if err != nil {
		return fmt.Errorf("reading Dagu Cloud's answer: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		refusal := &RefusalError{Status: res.StatusCode}
		var fields struct {
			Code       string   `json:"code"`
			Message    string   `json:"message"`
			ConnectURL string   `json:"connect_url"`
			KeyIDs     []string `json:"key_ids"`
		}
		if json.Unmarshal(reply, &fields) == nil {
			refusal.Code, refusal.Message, refusal.ConnectURL, refusal.KeyIDs = fields.Code, fields.Message, fields.ConnectURL, fields.KeyIDs
		}
		return refusal
	}
	if err := json.Unmarshal(reply, out); err != nil {
		return fmt.Errorf("reading Dagu Cloud's answer: %w", err)
	}
	return nil
}
