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

	// pathPlaceholder stands for the path of a DAG. No DAG has it as its path,
	// since a sub holds no angle bracket.
	pathPlaceholder = "<path>"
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
	// Trust says what the provider must hold to accept the token. For
	// ir.IdentityScopeDAG, it says so of a DAG's token, not of the test's.
	Trust string
	// Host is the host that the trade sends the token to. It is empty when the
	// token goes nowhere, as for ir.IdentityProviderOIDC.
	Host string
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
		file := identity.DAGRef{Source: identity.DAGSourceFile, Path: pathPlaceholder}
		library := identity.DAGRef{Source: identity.DAGSourceLibrary, Path: pathPlaceholder}
		// A trust that holds the sub of the test refuses every DAG.
		ofDAG := *token
		ofDAG.Subject = strings.TrimSuffix(token.Subject, dag.String()) + file.String()
		result.Trust = fmt.Sprintf("%s Here, %s stands for the path of the DAG, and the sub of a library DAG ends in %s. "+
			"The setup for the DAG gives its exact sub.", ofDAG.RequiredTrust(), pathPlaceholder, library)
		result.Notes = append(result.Notes, fmt.Sprintf(
			"This sub names the test. A DAG has the sub %s instead, which ends in %s for a library DAG. So a trust of one DAG "+
				"refuses the test, and a test that passes does not show that a DAG would.", ofDAG.Subject, library))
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

	if err := p.trade(ctx, token, result); err != nil {
		result.Failure = err.Error()
		if errors.Is(err, exchange.ErrRefused) || errors.Is(err, vaultauth.ErrRefused) {
			result.Notes = append(result.Notes, p.newKeyNotes(ctx)...)
		}
	}
	return result, nil
}

// trade trades token with its provider and adds to result the host and who the
// provider took the token for. The credentials that the provider gives are
// dropped, and a Vault token is revoked.
func (p Prober) trade(ctx context.Context, token *identity.Token, result *Result) (err error) {
	switch settings := token.Target; settings.Provider {
	case ir.IdentityProviderAWS:
		target := exchange.AWSTarget{RoleARN: settings.AWS.RoleARN, Region: settings.AWS.Region}
		result.Host = target.Host()
		result.Principal, err = p.Clouds.AWS(ctx, target, token.Value)
	case ir.IdentityProviderGCP:
		target := exchange.GCPTarget{PoolProvider: settings.GCP.PoolProvider, ServiceAccount: settings.GCP.ServiceAccount}
		result.Host = target.Host()
		result.Principal, err = p.Clouds.GCP(ctx, target, token.Value)
	case ir.IdentityProviderAzure:
		target := exchange.AzureTarget{
			TenantID: settings.Azure.TenantID, ClientID: settings.Azure.ClientID, AuthorityHost: settings.Azure.AuthorityHost,
		}
		result.Host = target.Host()
		result.Principal, err = p.Clouds.Azure(ctx, target, token.Value)
	case ir.IdentityProviderVault:
		err = tradeVault(ctx, settings.Vault, token.Value, result)
	case ir.IdentityProviderOIDC:
		// Only the relying party knows how it takes a token.
	}
	return err
}

// tradeVault is trade for Vault, whose token it revokes at once.
func tradeVault(ctx context.Context, target *ir.VaultIdentity, token string, result *Result) error {
	if address, err := url.Parse(target.Address); err == nil {
		result.Host = address.Host
	}
	loginCtx, cancel := context.WithTimeout(ctx, vaultLoginTimeout)
	defer cancel()
	session, err := vaultauth.LoginOnce(loginCtx, vaultauth.Target{
		Address: target.Address, Mount: target.Mount, Role: target.Role, Namespace: target.Namespace, CACert: target.CACert,
	}, token)
	if err != nil {
		return err
	}
	// The Vault token is revoked also when nobody waits for the result.
	revokeCtx, cancelRevoke := context.WithTimeout(context.WithoutCancel(ctx), vaultRevokeTimeout)
	defer cancelRevoke()
	if err := session.Revoke(revokeCtx); err != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("The Vault token of this test stays valid until its own end, since it could not be revoked: %v.", err))
	}
	result.Principal = fmt.Sprintf("the role %s with the policies %s", target.Role, strings.Join(session.Policies(), ", "))
	return nil
}

// newKeyNotes says, while the key that signs is new, that a provider that
// refused its token may not have it yet. It returns none for an older key.
func (p Prober) newKeyNotes(ctx context.Context) []string {
	keys, err := p.Keys.Keys(ctx)
	if err != nil {
		return nil
	}
	current := slices.IndexFunc(keys, func(key identity.Key) bool { return key.State == identity.KeyCurrent })
	if current < 0 || time.Since(keys[current].CreatedAt) >= identity.ActivationDelay {
		return nil
	}
	return []string{fmt.Sprintf("The key that signs, %s, exists only since %s, so the provider may not have it yet. "+
		"A new key can take up to an hour to be accepted. Try again later.",
		keys[current].ID, keys[current].CreatedAt.UTC().Format(time.RFC3339))}
}
