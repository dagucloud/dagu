// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package vaultauth logs in to HashiCorp Vault with a workload identity token
// (Spec 116 §Files and Variables).
package vaultauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hashicorp/vault/api"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
)

// maxMessageBytes bounds the server's message in an error. A proxy in front of
// Vault can answer with a whole HTML page.
const maxMessageBytes = 2048

// notVaultMessage replaces the page of a server or proxy that is not Vault.
const notVaultMessage = "the answer is not one of Vault"

// ErrRefused reports that Vault refused the request. An error of a server that
// is unreachable, overloaded, sealed, or not Vault is not one.
var ErrRefused = errors.New("vault refused the request")

// Target is a role of a JWT auth method on a Vault server.
type Target struct {
	// Address is the server's URL.
	Address string
	// Mount is the path of the JWT auth method, such as "jwt".
	Mount string
	// Role is the role to log in to.
	Role string
	// Namespace is the Vault Enterprise namespace of the auth method. Empty
	// means the root namespace.
	Namespace string
	// CACert is the path of a PEM file with the certificate authority of the
	// server. Empty means the authorities that the process trusts.
	CACert string
}

// Session is a login to Vault. Its token works until Revoke, or until the
// token's lifetime ends.
type Session struct {
	client   *api.Client
	policies []string
}

// Login trades token, a signed JWT, for a Vault token of target's role. Only
// target decides the server, the namespace, and the role: the process's own
// VAULT_ADDR, VAULT_AGENT_ADDR, VAULT_NAMESPACE, and VAULT_TOKEN have no
// effect. Login always verifies the server's certificate, whatever
// VAULT_SKIP_VERIFY says. The text of an error holds Vault's message and never
// a token.
func Login(ctx context.Context, target Target, token string) (*Session, error) {
	client, err := newClient(target)
	if err != nil {
		return nil, fmt.Errorf("vault login: %w", err)
	}
	return login(ctx, client, target, token)
}

// LoginOnce is Login that does not repeat the login. Login repeats one that the
// server fails to answer, or answers with a 5xx status. The session repeats its
// own requests as one of Login does.
func LoginOnce(ctx context.Context, target Target, token string) (*Session, error) {
	client, err := newClient(target)
	if err != nil {
		return nil, fmt.Errorf("vault login: %w", err)
	}
	retries := client.MaxRetries()
	client.SetMaxRetries(0)
	defer client.SetMaxRetries(retries)
	return login(ctx, client, target, token)
}

// login is Login with client, which it gives the Vault token.
func login(ctx context.Context, client *api.Client, target Target, token string) (*Session, error) {
	recording, status := recordStatus(client)
	path := "auth/" + strings.Trim(target.Mount, "/") + "/login"
	secret, err := recording.Logical().WriteWithContext(ctx, path, map[string]any{
		"role": target.Role,
		"jwt":  token,
	})
	if err == nil && (secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "") {
		err = errors.New("the server returned no token")
	}
	if err != nil {
		return nil, fmt.Errorf("vault login to role %q at %s: %w", target.Role, path, serverError(err, *status, token))
	}

	client.SetToken(secret.Auth.ClientToken)
	return &Session{client: client, policies: secret.Auth.Policies}, nil
}

// Token returns the session's Vault token.
func (s *Session) Token() string {
	return s.client.Token()
}

// Policies returns the names of the policies that Vault gave the token.
func (s *Session) Policies() []string {
	return slices.Clone(s.policies)
}

// Read returns the data of the secret at path, or nil when Vault has none
// there. It refuses a secret with a lease, such as a database account that
// Vault makes for the read: Revoke would end it. The text of an error holds
// Vault's message and never a token.
func (s *Session) Read(ctx context.Context, path string) (map[string]any, error) {
	recording, status := recordStatus(s.client)
	secret, err := recording.Logical().ReadWithContext(ctx, path)
	if err == nil && *status != http.StatusNotFound {
		err = redirectError(*status)
	}
	if err == nil && secret != nil && secret.LeaseID != "" {
		err = errors.New("the secret is leased and ends with the token that read it; read it in a step that has the identity")
	}
	if err != nil {
		return nil, fmt.Errorf("vault read of %s: %w", path, serverError(err, *status, s.Token()))
	}
	if secret == nil {
		return nil, nil
	}
	return secret.Data, nil
}

// Revoke ends the session and every lease made with its token. It fails when
// the token has already ended, and for a batch token, which Vault cannot
// revoke. The text of an error holds Vault's message and never a token.
func (s *Session) Revoke(ctx context.Context) error {
	var status int
	response, err := s.client.Logical().WriteRawWithContext(ctx, "auth/token/revoke-self", nil)
	if response != nil {
		defer func() { _ = response.Body.Close() }()
		status = response.StatusCode
	}
	if err == nil {
		err = redirectError(status)
	}
	if err != nil {
		return fmt.Errorf("vault token revocation: %w", serverError(err, status, s.Token()))
	}
	return nil
}

// redirectError returns an error when status is not a success. The client
// reports none for a redirect that it does not follow.
func redirectError(status int) error {
	if status < http.StatusMultipleChoices {
		return nil
	}
	return errors.New(http.StatusText(status))
}

// recordStatus returns a copy of client, and the status of the last answer
// that the copy got. The client drops the status of some answers, such as a
// page that is not Vault's, which an error should name.
func recordStatus(client *api.Client) (*api.Client, *int) {
	status := new(int)
	return client.WithResponseCallbacks(func(response *api.Response) { *status = response.StatusCode }), status
}

// newClient returns a client for target that holds no token. Settings that
// target does not have, such as a proxy or a client certificate, come from the
// VAULT_* variables of the process.
func newClient(target Target) (*api.Client, error) {
	cfg := api.DefaultConfig()
	cfg.Address = target.Address
	// The client prefers an agent's address to Address.
	cfg.AgentAddress = ""
	transport, ok := cfg.HttpClient.Transport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("unsupported HTTP transport %T", cfg.HttpClient.Transport)
	}
	// A session makes a few requests, some at its start and one at its end, so
	// no connection stays open between them.
	transport.DisableKeepAlives = true
	// VAULT_SKIP_VERIFY would send the token to a server that nothing proves
	// to be target's.
	transport.TLSClientConfig.InsecureSkipVerify = false
	if target.CACert != "" {
		if err := cfg.ConfigureTLS(&api.TLSConfig{CACert: target.CACert}); err != nil {
			return nil, fmt.Errorf("CA certificate: %w", err)
		}
	}

	client, err := api.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	client.ClearToken()
	client.ClearNamespace()
	// VAULT_WRAP_TTL would make Vault answer with a wrapping token.
	client.SetWrappingLookupFunc(func(string, string) string { return "" })
	if target.Namespace != "" {
		client.SetNamespace(target.Namespace)
	}
	return client, nil
}

// serverError returns err with Vault's own message on one line, after status
// when a server answered, and with token masked in case the server echoes it.
// It leaves out the page of a server that is not Vault, since whoever reads the
// error may have no access to that server. The result wraps err.
func serverError(err error, status int, token string) error {
	message, refused := err.Error(), false
	if response, ok := errors.AsType[*api.ResponseError](err); ok {
		message = strings.Join(response.Errors, "; ")
		if response.RawError {
			message = notVaultMessage
		} else {
			// The JSON of a gateway has no errors of Vault.
			refused = len(response.Errors) > 0 && status/100 == 4 && status != http.StatusTooManyRequests
		}
		if message == "" {
			message = http.StatusText(status)
		}
	}
	if status != 0 {
		message = fmt.Sprintf("%d: %s", status, message)
	}
	message = strings.Join(strings.Fields(message), " ")
	message = masking.NewValueMasker([]string{token}).MaskString(message)
	return &maskedError{
		message: stringutil.TruncUTF8Bytes(message, maxMessageBytes),
		refused: refused,
		err:     err,
	}
}

// maskedError is an error of a login, a read, or a revocation. It shows
// message in place of err's text, which can hold a token.
type maskedError struct {
	message string
	// refused makes the error an ErrRefused.
	refused bool
	err     error
}

func (e *maskedError) Error() string { return e.message }

func (e *maskedError) Unwrap() error { return e.err }

func (e *maskedError) Is(target error) bool { return e.refused && target == ErrRefused }
