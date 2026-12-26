// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// Spec 116, "Secrets". A secret of aws, gcp, azure, or vault is read with a
// workload identity in place of the credentials of the process.

// maxRefusalBytes bounds a provider's message in an error. A proxy in front of
// the provider can answer with a whole HTML page.
const maxRefusalBytes = 2048

var errNoIdentitySource = errors.New("no signer of identity tokens is configured for this run")

// Identities are the workload identities that the secrets of a run can be read
// with.
type Identities struct {
	// DAG holds the DAG's own identities. A secret that names no identity uses
	// the one of its provider.
	DAG []ir.Identity
	// Connections answers the provider of an identity that is a connection.
	Connections broker.Connections
	// Source mints the tokens. Without it, every secret that uses an identity
	// fails.
	Source identity.Source
}

type identitiesKey struct{}

// WithIdentities returns ctx carrying the identities that secrets are read
// with.
func WithIdentities(ctx context.Context, identities Identities) context.Context {
	return context.WithValue(ctx, identitiesKey{}, identities)
}

// identityResolver is a Resolver that can read a secret with an identity.
type identityResolver interface {
	// resolveAs is Resolve with the credentials that the provider gives for
	// token. It uses no credential of the process, and keeps neither those it
	// gets nor the client that holds them: the next secret can have another
	// identity.
	resolveAs(ctx context.Context, token *identity.Token, ref secretref.Ref) (string, error)
}

// resolve returns the value of ref, read with its identity when it has one, and
// otherwise with the credentials of the process.
func resolve(ctx context.Context, resolver Resolver, ref secretref.Ref) (string, error) {
	withIdentity, ok := resolver.(identityResolver)
	if !ok {
		return resolver.Resolve(ctx, ref)
	}
	identities, _ := ctx.Value(identitiesKey{}).(Identities)
	req, err := identities.request(ctx, ref)
	if err != nil {
		return "", err
	}
	if req == nil {
		return resolver.Resolve(ctx, ref)
	}
	if identities.Source == nil {
		return "", errNoIdentitySource
	}
	token, err := identities.Source.Token(ctx, *req)
	if err != nil {
		return "", fmt.Errorf("get an identity token: %w", err)
	}
	// The source reads a connection anew, which can be another one by now.
	if provider := string(token.Target.Provider); provider != ref.Provider {
		return "", otherProviderError(req.Connection, provider, ref)
	}
	return withIdentity.resolveAs(ctx, token, ref)
}

// request returns the request for a token of ref's identity: the one that ref
// names, or else that of the DAG for ref's provider. It is nil when ref has
// none.
func (i Identities) request(ctx context.Context, ref secretref.Ref) (*identity.TokenRequest, error) {
	switch ref.Identity {
	case secretref.IdentityNone:
		return nil, nil
	case "":
	default:
		provider, err := i.provider(ctx, ir.Identity{Connection: ref.Identity})
		if err != nil {
			return nil, err
		}
		if provider != ref.Provider {
			return nil, otherProviderError(ref.Identity, provider, ref)
		}
		return &identity.TokenRequest{Connection: ref.Identity}, nil
	}
	for _, own := range i.DAG {
		provider, err := i.provider(ctx, own)
		if err != nil {
			return nil, err
		}
		switch {
		case provider != ref.Provider:
		case own.Connection != "":
			return &identity.TokenRequest{Connection: own.Connection}, nil
		default:
			return &identity.TokenRequest{Provider: provider}, nil
		}
	}
	return nil, nil
}

func otherProviderError(connection, provider string, ref secretref.Ref) error {
	return fmt.Errorf("the identity connection %q is for %s, and the secret is one of %s", connection, provider, ref.Provider)
}

// provider returns who accepts the tokens of named.
func (i Identities) provider(ctx context.Context, named ir.Identity) (string, error) {
	if named.Target != nil {
		return string(named.Target.Provider), nil
	}
	if i.Connections == nil {
		return "", fmt.Errorf("connection %q: %w", named.Connection, errNoConnections)
	}
	conn, err := i.Connections.Connection(ctx, named.Connection)
	if err != nil {
		return "", err
	}
	return string(conn.Provider), nil
}

// refusal is the error of a provider that gives token's bearer no access. It
// shows the provider's message on one line, and then what the provider must
// hold to accept the token and how to find out more. The provider can echo the
// token, so the message masks it.
func refusal(token *identity.Token, err error) error {
	message := strings.Join(strings.Fields(err.Error()), " ")
	message = masking.NewValueMasker([]string{token.Value}).MaskString(message)
	message = strings.TrimSuffix(stringutil.TruncUTF8Bytes(message, maxRefusalBytes), ".")
	return &refusalError{message: message + ". " + token.RequiredTrust() +
		" To find out more, test the identity with 'dagu identity test', or with Test on the DAG's page.", err: err}
}

// refusalError shows message in place of err's text, which can hold a token.
type refusalError struct {
	message string
	err     error
}

func (e *refusalError) Error() string { return e.message }

func (e *refusalError) Unwrap() error { return e.err }
