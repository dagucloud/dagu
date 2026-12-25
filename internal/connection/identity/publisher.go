// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ActivationDelay is how long a next key is published before it may be
// activated. A verifier that caches the server's keys has read the key by then,
// so it accepts the first token that the key signs.
const ActivationDelay = time.Hour

// RotationStep is a change of the server's keys that an admin asks for.
type RotationStep string

const (
	// AddNextKey publishes a new key, which does not sign yet.
	AddNextKey RotationStep = "add"
	// ActivateNextKey makes the next key sign, once it was published for
	// ActivationDelay, and retires the current one.
	ActivateNextKey RotationStep = "activate"
	// ReplaceKeys replaces every key with a new one at once, for a key that
	// leaked. A verifier with a copy of the old keys trusts them until the copy
	// is replaced or expires.
	ReplaceKeys RotationStep = "replace"
)

// Publisher shows and rotates the keys that a server publishes. It is safe for
// concurrent use.
type Publisher struct{ minter *Minter }

// NewPublisher returns the publisher of the keys that minter signs with.
func NewPublisher(minter *Minter) *Publisher {
	return &Publisher{minter: minter}
}

// IssuerURL returns the iss of the server's tokens as Server.IssuerURL does.
func (p *Publisher) IssuerURL() (string, error) {
	return p.minter.server.IssuerURL()
}

// Subject returns the sub of a token as Server.Subject does.
func (p *Publisher) Subject(scope ir.IdentityScope, namespaceName string, dag DAGRef) (string, error) {
	return p.minter.server.Subject(scope, namespaceName, dag)
}

// EnsureKeys returns the published keys, and creates the server's key set when
// it has none, for a verifier that is set up before the server's first token.
func (p *Publisher) EnsureKeys(ctx context.Context) (KeySet, error) {
	now := time.Now()
	keys, err := EnsureKeys(ctx, p.minter.store, now)
	return keys.Published(now), err
}

// Rotate changes the server's keys by step and returns the keys that are
// published since. It fails with ErrRotationRefused when the key set does not
// allow the step, with ErrNoKeySet before the server's first token, and with
// ErrNoIssuer while the server ID cannot be opened.
func (p *Publisher) Rotate(ctx context.Context, step RotationStep) (KeySet, error) {
	if _, err := p.minter.server.openID(); err != nil {
		return nil, err
	}
	set, err := p.minter.store.UpdateKeys(ctx, func(set KeySet) (KeySet, error) {
		now := time.Now()
		switch step {
		case AddNextKey:
			return set.AddNext(now)
		case ActivateNextKey:
			return set.ActivateNext(now, ActivationDelay)
		case ReplaceKeys:
			return set.ReplaceCurrent(now)
		}
		return nil, fmt.Errorf("unknown step %q of a key rotation", step)
	})
	if err != nil {
		return nil, err
	}
	return set.Published(time.Now()), nil
}

// Status is the state of a server's identity.
type Status struct {
	// ServerID is empty when Err says why the server has none.
	ServerID string
	// Issuer is what the server's tokens name, as Server.IssuerURL tells. It is
	// empty when the server has none.
	Issuer string
	// Keys are the published keys, oldest first. There are none before the
	// first token.
	Keys KeySet
	// Err is why the server cannot sign a token, or nil when it can.
	Err error
}

// Status reads the state of the server's identity.
func (p *Publisher) Status(ctx context.Context) Status {
	server := p.minter.server
	keys, keysErr := p.minter.store.Keys(ctx)
	if errors.Is(keysErr, ErrNoKeySet) {
		// The next token creates it.
		keysErr = nil
	}
	_, issuerErr := server.Issuer(ctx)
	status := Status{Keys: keys.Published(time.Now()), Err: errors.Join(issuerErr, keysErr)}
	// Both are known before the server is connected.
	status.ServerID, _ = server.ID()
	status.Issuer, _ = server.IssuerURL()
	return status
}
