// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

const (
	// tokenLifetime is how long after it was minted a token expires.
	tokenLifetime = 15 * time.Minute
	// tokenBackdate moves a token's nbf into the past, for verifiers whose
	// clock runs behind.
	tokenBackdate = time.Minute
)

// Source mints the tokens of one run. On the server's host it signs them, and
// on a worker it asks the coordinator.
type Source interface {
	// Token returns a new token for the identity that req names. It fails
	// when the run's DAG does not name that identity for the step or
	// secret, or when the server cannot mint. No error holds a token.
	Token(ctx context.Context, req TokenRequest) (*Token, error)
}

// TokenRequest names an identity of a run and what uses it. It names no claim:
// the source takes those from the run's records.
type TokenRequest struct {
	// Connection is the name of an identity connection. It is empty for an
	// inline identity.
	Connection string
	// Provider is the provider of an inline identity, such as aws. It is
	// ignored when Connection is set.
	Provider string
	// Step is the name of the step that gets the token. It is empty for a
	// secret.
	Step string
	// StepRetry is the step's retry count.
	StepRetry int
}

// Token is a signed identity token, with the claims that a trust policy names
// and the target that accepts it.
type Token struct {
	// Value is the signed token. Whoever holds it is the DAG to a verifier
	// until it expires, so it must not reach a log, an error, or a record.
	Value string
	// Lifetime is how long the token was still good when it was returned. It
	// is relative, so the clock of a worker does not matter.
	Lifetime time.Duration
	// ID is the token's jti.
	ID       string
	Issuer   string
	Subject  string
	Audience string
	// Target is the settings of the identity that the token was minted for.
	// Its scope, audience, and Vault mount are never left to a default.
	Target ir.IdentityTarget
}

// MintRequest is what a token says about a run. Its values come from the run's
// records, never from what a step or a worker sends.
type MintRequest struct {
	// Target is the identity's settings. Its scope and audience decide the
	// subject and the audience of the token, and default as WithDefaults
	// says.
	Target ir.IdentityTarget
	// Identity is the connection's name, or the provider of an inline
	// identity.
	Identity string
	// Namespace is the run's namespace, or, while namespaces are off, the
	// DAG's workspace. Empty means the default namespace.
	Namespace string
	DAG       DAGRef
	RunID     string
	AttemptID string
	// RootDAG and RootRunID are those of the root run, which is the run
	// itself unless it is a child run.
	RootDAG   DAGRef
	RootRunID string
	// Step and StepRetry are the step's name and retry count. They are zero
	// for a secret.
	Step      string
	StepRetry int
}

// claims is the payload of a token. Every claim is always present, so a
// verifier may map any of them.
type claims struct {
	jwt.RegisteredClaims
	// Audience replaces the registered claim's list form: every verifier
	// takes a single audience as a string.
	Audience  string    `json:"aud"`
	ServerID  string    `json:"server_id"`
	Namespace string    `json:"namespace"`
	DAG       string    `json:"dag"`
	DAGSource DAGSource `json:"dag_source"`
	RunID     string    `json:"run_id"`
	AttemptID string    `json:"attempt_id"`
	// RootDAG holds the source too, so a policy that pins the root DAG does
	// not match an inline one of the same name.
	RootDAG   string `json:"root_dag"`
	RootRunID string `json:"root_run_id"`
	Step      string `json:"step"`
	StepRetry int    `json:"step_retry"`
	Identity  string `json:"identity"`
}

// supportedClaims returns the name of each claim of a token, for the
// discovery document.
func supportedClaims() []string {
	return []string{
		"iss", "sub", "aud", "iat", "nbf", "exp", "jti",
		"server_id", "namespace", "dag", "dag_source",
		"run_id", "attempt_id", "root_dag", "root_run_id",
		"step", "step_retry", "identity",
	}
}

// Minter signs a server's tokens. It makes no network call and is safe for
// concurrent use.
type Minter struct {
	store  KeyStore
	server Server
}

// NewMinter returns the minter of server, whose key set and pinned issuer are
// in store.
func NewMinter(store KeyStore, server Server) *Minter {
	return &Minter{store: store, server: server}
}

// Issuer returns the issuer that the next token names, and pins nothing. It
// fails as Mint would for the issuer: with ErrNoIssuer, with
// ErrIssuerMismatch, or with another error when the pin or the license cannot
// be read or, beside a pin, identity.issuer gives no issuer.
func (m *Minter) Issuer(ctx context.Context) (string, error) {
	pinned, err := m.store.Issuer(ctx)
	if err != nil {
		return "", err
	}
	return m.server.ChooseIssuer(ctx, pinned)
}

// Check fails as Mint would for the target, the DAG, the namespace, and the
// issuer of req. It signs nothing, reads no key, and pins no issuer.
func (m *Minter) Check(ctx context.Context, req MintRequest) error {
	if _, err := m.subject(req.Target.WithDefaults(), req); err != nil {
		return err
	}
	_, err := m.Issuer(ctx)
	return err
}

// subject returns the sub of a token for target, which has its defaults.
func (m *Minter) subject(target ir.IdentityTarget, req MintRequest) (string, error) {
	if target.Audience == "" {
		return "", errors.New("an identity token needs an audience")
	}
	// The dag and namespace claims are in the tokens of every scope, so they
	// follow the rules of a subject even where the subject leaves them out.
	if _, err := m.server.Subject(ir.IdentityScopeDAG, req.Namespace, req.DAG); err != nil {
		return "", err
	}
	subject, err := m.server.Subject(target.Scope, req.Namespace, req.DAG)
	if err != nil {
		return "", err
	}
	if target.Provider == ir.IdentityProviderGCP {
		if err := CheckGoogleSubject(subject); err != nil {
			return "", err
		}
	}
	return subject, nil
}

// Mint returns a new token, good for 15 minutes. The first token of a server
// creates its key set and pins its issuer. Mint reads the key set and the pin
// each time, so a change by another process counts at once.
//
// Mint fails when a character of the DAG or the namespace is not allowed in a
// subject, whatever the scope, when the subject of a gcp target is longer than
// Google Cloud accepts, when the key set cannot be read, and as Issuer does.
// None of these failures pins an issuer, and no error holds a token.
func (m *Minter) Mint(ctx context.Context, req MintRequest) (*Token, error) {
	target := req.Target.WithDefaults()
	subject, err := m.subject(target, req)
	if err != nil {
		return nil, err
	}

	pinned, err := m.store.Issuer(ctx)
	if err != nil {
		return nil, err
	}
	issuer, err := m.server.ChooseIssuer(ctx, pinned)
	if err != nil {
		return nil, err
	}
	keys, err := EnsureKeys(ctx, m.store, time.Now())
	if err != nil {
		return nil, err
	}
	key, err := keys.current()
	if err != nil {
		return nil, err
	}
	if pinned == "" {
		if issuer, err = m.pin(ctx, issuer); err != nil {
			return nil, err
		}
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate the ID of an identity token: %w", err)
	}
	issuedAt := time.Now().Truncate(time.Second)
	expiresAt := issuedAt.Add(tokenLifetime)
	value, err := sign(key, claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   subject,
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			NotBefore: jwt.NewNumericDate(issuedAt.Add(-tokenBackdate)),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        id.String(),
		},
		Audience:  target.Audience,
		ServerID:  m.server.ID,
		Namespace: cmp.Or(req.Namespace, namespace.DefaultName),
		DAG:       req.DAG.Path,
		DAGSource: req.DAG.Source,
		RunID:     req.RunID,
		AttemptID: req.AttemptID,
		RootDAG:   req.RootDAG.String(),
		RootRunID: req.RootRunID,
		Step:      req.Step,
		StepRetry: req.StepRetry,
		Identity:  req.Identity,
	})
	if err != nil {
		return nil, err
	}
	return &Token{
		Value:    value,
		Lifetime: time.Until(expiresAt),
		ID:       id.String(),
		Issuer:   issuer,
		Subject:  subject,
		Audience: target.Audience,
		Target:   target,
	}, nil
}

// pin pins issuer and returns the issuer in effect, which is another one when
// another process pinned its choice first.
func (m *Minter) pin(ctx context.Context, issuer string) (string, error) {
	pinned, err := m.store.PinIssuer(ctx, issuer)
	if err != nil {
		return "", err
	}
	return m.server.ChooseIssuer(ctx, pinned)
}

// sign returns the RS256 token of payload, signed by key. It signs through
// the key's signer, since a key's custody may keep the private key.
func sign(key Key, payload claims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, payload)
	token.Header["kid"] = key.ID
	input, err := token.SigningString()
	if err != nil {
		return "", fmt.Errorf("encode an identity token: %w", err)
	}
	digest := sha256.Sum256([]byte(input))
	signature, err := key.Signer.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("sign an identity token with the key %s: %w", key.ID, err)
	}
	return input + "." + token.EncodeSegment(signature), nil
}
