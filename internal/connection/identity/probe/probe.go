// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package probe tests a workload identity (Spec 116 §Testing an Identity). It
// mints a token as a run does, trades it with the identity's provider, and
// reports what the provider answered.
package probe

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/exchange"
	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// vaultLoginTimeout bounds a Vault login, as the exchange bounds the trade
	// with a cloud.
	vaultLoginTimeout = 30 * time.Second
	// vaultRevokeTimeout bounds the revocation that follows.
	vaultRevokeTimeout = 10 * time.Second
)

// Prober tests identities with the tokens of one server.
type Prober struct {
	Keys   identity.KeyStore
	Server identity.Server
	// Clouds trades the tokens for AWS, Google Cloud, and Azure. Its zero
	// value calls the clouds.
	Clouds exchange.Client
}

// Request names the identity to test.
type Request struct {
	Target ir.IdentityTarget
	// Name is the connection's name, or the provider of an inline identity.
	Name string
	// Namespace is the namespace of the token, as in identity.MintRequest.
	Namespace string
}

// Result is what a test found. It holds neither the token nor a credential.
type Result struct {
	Issuer   string
	Subject  string
	Audience string
	// Trust says what the provider must hold to accept the token.
	Trust string
	// Principal is who the provider took the token for. It is empty when the
	// trade failed, and for ir.IdentityProviderOIDC, which has none.
	Principal string
	// Failure says why the trade failed, in the provider's words when it
	// answered. It is empty when the provider accepted the token.
	Failure string
	// Notes are what a person needs to read the result, each a sentence or
	// more.
	Notes []string
}

// Test mints a token for the identity that req names and trades it once. A
// provider that refuses the token is no error but a Result with a Failure. An
// error says why the server cannot mint, as identity.Minter.Mint does. The
// first token of a server creates its key and pins its issuer, as that of a run
// does.
func (p Prober) Test(ctx context.Context, req Request) (*Result, error) {
	// A test is no DAG, so its token never has the sub of one.
	dag := identity.DAGRef{Source: identity.DAGSourceTest, Path: req.Name}
	token, err := identity.NewMinter(p.Keys, p.Server).Mint(ctx, identity.MintRequest{
		Target:    req.Target,
		Identity:  req.Name,
		Namespace: req.Namespace,
		DAG:       dag,
		RootDAG:   dag,
	})
	if err != nil {
		return nil, err
	}
	result := &Result{
		Issuer:   token.Issuer,
		Subject:  token.Subject,
		Audience: token.Audience,
		Trust:    token.RequiredTrust(),
	}
	if token.Target.Scope == ir.IdentityScopeDAG {
		prefix := strings.TrimSuffix(token.Subject, dag.String())
		result.Notes = append(result.Notes, fmt.Sprintf(
			"This sub names the test. A DAG has the sub %s%s:<path> instead, so a trust of one DAG refuses the test, "+
				"and a test that passes does not show that a DAG would.", prefix, identity.DAGSourceFile))
	}
	if token.Target.Provider == ir.IdentityProviderOIDC {
		result.Notes = append(result.Notes,
			"Dagu does not trade this token, since only the relying party can say whether it accepts it.")
	}
	if token.Target.Provider == ir.IdentityProviderGCP {
		if err := identity.CheckGoogleSubject(token.Subject); err != nil {
			result.Failure = err.Error()
			return result, nil
		}
	}

	principal, notes, err := p.trade(ctx, token)
	result.Principal = principal
	result.Notes = append(result.Notes, notes...)
	if err != nil {
		result.Failure = err.Error()
		if note := p.newKeyNote(ctx, err); note != "" {
			result.Notes = append(result.Notes, note)
		}
	}
	return result, nil
}

// trade trades token with its provider and returns who the provider took it
// for. The credentials that the provider gives are dropped, and a Vault token
// is revoked.
func (p Prober) trade(ctx context.Context, token *identity.Token) (principal string, notes []string, err error) {
	switch target := token.Target; target.Provider {
	case ir.IdentityProviderAWS:
		principal, err = p.Clouds.AWS(ctx, exchange.AWSTarget{RoleARN: target.AWS.RoleARN, Region: target.AWS.Region}, token.Value)
	case ir.IdentityProviderGCP:
		principal, err = p.Clouds.GCP(ctx, exchange.GCPTarget{
			PoolProvider: target.GCP.PoolProvider, ServiceAccount: target.GCP.ServiceAccount,
		}, token.Value)
	case ir.IdentityProviderAzure:
		principal, err = p.Clouds.Azure(ctx, exchange.AzureTarget{
			TenantID: target.Azure.TenantID, ClientID: target.Azure.ClientID, AuthorityHost: target.Azure.AuthorityHost,
		}, token.Value)
	case ir.IdentityProviderVault:
		return tradeVault(ctx, target.Vault, token.Value)
	case ir.IdentityProviderOIDC:
		// Only the relying party knows how it takes a token.
	}
	return principal, nil, err
}

// tradeVault logs in to Vault with token and revokes the Vault token at once.
func tradeVault(ctx context.Context, target *ir.VaultIdentity, token string) (principal string, notes []string, err error) {
	loginCtx, cancel := context.WithTimeout(ctx, vaultLoginTimeout)
	defer cancel()
	session, err := vaultauth.Login(loginCtx, vaultauth.Target{
		Address: target.Address, Mount: target.Mount, Role: target.Role, Namespace: target.Namespace, CACert: target.CACert,
	}, token)
	if err != nil {
		return "", nil, err
	}
	// The Vault token is revoked also when nobody waits for the result.
	revokeCtx, cancelRevoke := context.WithTimeout(context.WithoutCancel(ctx), vaultRevokeTimeout)
	defer cancelRevoke()
	if err := session.Revoke(revokeCtx); err != nil {
		notes = append(notes, fmt.Sprintf("The Vault token of this test stays valid until its own end, since it could not be revoked: %v.", err))
	}
	return fmt.Sprintf("the role %s with the policies %s", target.Role, strings.Join(session.Policies(), ", ")), notes, nil
}

// newKeyNote explains a trade that failed with err while the key that signs is
// new, or returns "" when that cannot be the cause. After a leaked key was
// replaced, every token fails at a verifier that does not have the new one.
func (p Prober) newKeyNote(ctx context.Context, err error) string {
	_, failed := errors.AsType[*url.Error](err)
	if failed || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// The provider did not answer.
		return ""
	}
	keys, err := p.Keys.Keys(ctx)
	if err != nil {
		return ""
	}
	current := slices.IndexFunc(keys, func(key identity.Key) bool { return key.State == identity.KeyCurrent })
	if current < 0 || time.Since(keys[current].CreatedAt) >= identity.ActivationDelay {
		return ""
	}
	return fmt.Sprintf("The key that signs, %s, exists only since %s. After 'dagu identity rotate --activate --now', "+
		"a verifier refuses every token until it has the new key: one that holds uploaded keys needs those of 'dagu identity export', "+
		"and one that caches them needs to fetch them again.", keys[current].ID, keys[current].CreatedAt.UTC().Format(time.RFC3339))
}
