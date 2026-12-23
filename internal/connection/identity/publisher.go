// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ActivationDelay is how long a next key is published before it may be
// activated. A verifier that caches the server's documents has read the key by
// then, so it accepts the first token that the key signs.
const ActivationDelay = time.Hour

const (
	// publishedMaxAge is how long a Publisher answers from memory. Another
	// process of the server can change what it read: the first token creates
	// the key set and the pin, and a command moves the pin.
	publishedMaxAge = time.Minute
	// failedMaxAge is publishedMaxAge after a read that failed, as it does
	// before the first token. A verifier asks for the keys right after it.
	failedMaxAge = time.Second
	// unconfirmedMaxAge is how long a Publisher goes on answering what it
	// read last while it cannot read the store. The tokens signed by then
	// have expired, and another process may have withdrawn a leaked key.
	unconfirmedMaxAge = retiredKeyLifetime
	// failureLogInterval is how often a read that keeps failing is logged.
	failureLogInterval = time.Minute
)

// RotationStep is a change of the server's keys that an admin asks for.
type RotationStep int

const (
	// AddNextKey publishes a new key, which does not sign yet.
	AddNextKey RotationStep = iota
	// ActivateNextKey makes the next key sign, once it was published for
	// ActivationDelay, and retires the current one.
	ActivateNextKey
	// ReplaceKeys replaces every key with a new one at once, for a key that
	// leaked. Tokens already signed stop verifying.
	ReplaceKeys
)

// Publisher answers a running server's public documents and rotates its keys.
// It reads the KeyStore at most once a minute, however often it is asked, and
// at once after a rotation of its own. It is safe for concurrent use.
type Publisher struct {
	minter *Minter

	mu     sync.Mutex
	keys   remembered[KeySet]
	issuer remembered[string]
}

// NewPublisher returns the publisher of the keys that minter signs with.
func NewPublisher(minter *Minter) *Publisher {
	return &Publisher{minter: minter}
}

// JWKS returns the published keys. It fails with ErrNoKeySet before the
// server's first token.
func (p *Publisher) JWKS(ctx context.Context) (JWKS, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	keys, err := p.keys.get(ctx, "the identity key set", func() (KeySet, error) { return p.minter.store.Keys(ctx) })
	if err != nil {
		return JWKS{}, err
	}
	return keys.JWKS(time.Now()), nil
}

// Discovery returns the discovery document of the pinned issuer or, while none
// is pinned, of the one that the next token pins. It fails with ErrNoIssuer
// when the settings give none. A setting that contradicts the pin does not
// matter here: tokens that name the pinned issuer can still be valid.
func (p *Publisher) Discovery(ctx context.Context) (Discovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	issuer, err := p.issuer.get(ctx, "the identity issuer", func() (string, error) {
		pinned, err := p.minter.store.Issuer(ctx)
		if err != nil || pinned != "" {
			return pinned, err
		}
		return p.minter.server.ChooseIssuer(ctx, "")
	})
	if err != nil {
		return Discovery{}, err
	}
	return NewDiscovery(issuer), nil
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
// allow the step, and with ErrNoKeySet before the server's first token.
func (p *Publisher) Rotate(ctx context.Context, step RotationStep) (KeySet, error) {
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
		return nil, fmt.Errorf("unknown step %d of a key rotation", step)
	})
	if errors.Is(err, ErrRotationRefused) || errors.Is(err, ErrNoKeySet) {
		return nil, err
	}
	// The next request reads the store, so of rotations at the same time the
	// last one is published. The keys from before are forgotten, since one of
	// them may have leaked, also after an error: the store may hold the new
	// ones all the same.
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = remembered[KeySet]{}
	return set.Published(time.Now()), err
}

// Status is the state of a server's identity.
type Status struct {
	ServerID string
	// Issuer is the pinned issuer or, while none is pinned, the one that the
	// next token pins. It is empty when the settings give none.
	Issuer string
	// IssuerSource is who publishes the keys at Issuer, as
	// Server.IssuerSource tells.
	IssuerSource string
	IssuerPinned bool
	// Keys are the published keys, oldest first. There are none before the
	// first token.
	Keys KeySet
	// Err is why the server cannot sign a token, or nil when it can.
	Err error
}

// Status reads the state of the server's identity from the KeyStore.
func (p *Publisher) Status(ctx context.Context) Status {
	store, server := p.minter.store, p.minter.server
	status := Status{ServerID: server.ID}
	pinned, issuerErr := store.Issuer(ctx)
	if issuerErr == nil {
		status.Issuer, issuerErr = server.ChooseIssuer(ctx, pinned)
	}
	if pinned != "" {
		// A setting that contradicts the pin does not move it.
		status.Issuer, status.IssuerPinned = pinned, true
	}
	if status.Issuer != "" {
		status.IssuerSource = server.IssuerSource(status.Issuer)
	}
	keys, keysErr := store.Keys(ctx)
	if errors.Is(keysErr, ErrNoKeySet) {
		// The next token creates it.
		keysErr = nil
	}
	status.Keys = keys.Published(time.Now())
	status.Err = errors.Join(issuerErr, keysErr)
	return status
}

// remembered holds the last answer of a read that is repeated once the answer
// is old.
type remembered[T any] struct {
	value T
	err   error
	// readAt is when value was read. It is zero before a read succeeded.
	readAt    time.Time
	readAgain time.Time
	loggedAt  time.Time
}

// get returns the last answer, from read when it is old. While read fails, the
// last value it gave stays the answer for unconfirmedMaxAge. The failure is
// logged here, where it happens once for however many requests, and what names
// the value in the log.
func (r *remembered[T]) get(ctx context.Context, what string, read func() (T, error)) (T, error) {
	now := time.Now()
	if now.Before(r.readAgain) {
		return r.value, r.err
	}
	value, err := read()
	if err == nil {
		*r = remembered[T]{value: value, readAt: now, readAgain: now.Add(publishedMaxAge)}
		return value, nil
	}
	r.readAgain = now.Add(failedMaxAge)
	if now.Sub(r.readAt) >= unconfirmedMaxAge {
		var none T
		r.value, r.err = none, err
	}
	r.log(ctx, what, now, err)
	return r.value, r.err
}

// log reports a failed read, at most once per failureLogInterval. A server
// that has no keys or no issuer yet has not failed.
func (r *remembered[T]) log(ctx context.Context, what string, now time.Time, err error) {
	notYet := r.readAt.IsZero() && (errors.Is(err, ErrNoKeySet) || errors.Is(err, ErrNoIssuer))
	if notYet || now.Sub(r.loggedAt) < failureLogInterval {
		return
	}
	r.loggedAt = now
	if r.err == nil {
		logger.Error(ctx, "Failed to read "+what+" again; the last one read stays published for now",
			tag.Error(err), slog.Time("last_read", r.readAt))
		return
	}
	logger.Error(ctx, "Failed to read "+what+"; it is not published", tag.Error(err))
}
