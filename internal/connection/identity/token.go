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
	"strings"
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
	// tokenType is the typ of a token.
	tokenType = "JWT"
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
	// CloudLacksKey reports that Dagu Cloud did not have the key that signed
	// the token when it was minted. A verifier that fetches the keys there then
	// refuses it, whatever it trusts.
	CloudLacksKey bool
}

// DAGRun returns the DAG's path and the run ID that the token names, in its
// claims dag and run_id. On a worker, no other record holds the path. It does
// not verify the token, which comes from a Source.
func (t *Token) DAGRun() (dag, runID string, err error) {
	var payload claims
	if _, _, err := jwt.NewParser().ParseUnverified(t.Value, &payload); err != nil {
		return "", "", fmt.Errorf("read the claims of an identity token: %w", err)
	}
	_, path, _ := strings.Cut(payload.DAG, ":")
	return path, payload.RunID, nil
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
	// DAG is zero only for a test of a scope whose subject names no DAG.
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
	Audience  string `json:"aud"`
	ServerID  string `json:"server_id"`
	Namespace string `json:"namespace"`
	// DAG and RootDAG name a DAG as a subject does, with its source, so a
	// policy that pins one does not match an inline DAG of the same name.
	DAG       string `json:"dag"`
	RunID     string `json:"run_id"`
	AttemptID string `json:"attempt_id"`
	RootDAG   string `json:"root_dag"`
	RootRunID string `json:"root_run_id"`
	Step      string `json:"step"`
	StepRetry int    `json:"step_retry"`
	Identity  string `json:"identity"`
}

// Minter signs a server's tokens. It makes no network call and is safe for
// concurrent use.
type Minter struct {
	store  KeyStore
	server Server
}

// NewMinter returns the minter of server, whose key set is in store.
func NewMinter(store KeyStore, server Server) *Minter {
	return &Minter{store: store, server: server}
}

// Mint returns a new token, good for 15 minutes. The first token of a server
// creates its key set. Mint reads the key set each time, so a change by another
// process counts at once.
//
// Mint fails when a character of the DAG or the namespace is not allowed in a
// subject, whatever the scope, when the key set cannot be read, and as
// Server.Issuer does. No error holds a token.
func (m *Minter) Mint(ctx context.Context, req MintRequest) (*Token, error) {
	target := req.Target.WithDefaults()
	if target.Audience == "" {
		return nil, errors.New("an identity token needs an audience")
	}
	// The dag and namespace claims are in the tokens of every scope, so they
	// follow the rules of a subject even where the subject leaves them out.
	claimed := ir.IdentityScopeDAG
	if req.DAG == (DAGRef{}) {
		claimed = ir.IdentityScopeNamespace
	}
	if _, err := m.server.Subject(claimed, req.Namespace, req.DAG); err != nil {
		return nil, err
	}
	subject, err := m.server.Subject(target.Scope, req.Namespace, req.DAG)
	if err != nil {
		return nil, err
	}

	issuer, err := m.server.Issuer(ctx)
	if err != nil {
		return nil, err
	}
	serverID, err := m.server.validID()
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

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate the ID of an identity token: %w", err)
	}
	issuedAt := time.Now().Truncate(time.Second)
	expiresAt := issuedAt.Add(tokenLifetime)
	value, err := sign(key, tokenType, claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   subject,
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			NotBefore: jwt.NewNumericDate(issuedAt.Add(-tokenBackdate)),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        id.String(),
		},
		Audience:  target.Audience,
		ServerID:  serverID,
		Namespace: cmp.Or(req.Namespace, namespace.DefaultName),
		DAG:       req.DAG.String(),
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

		CloudLacksKey: m.server.CloudLacksKey != nil && m.server.CloudLacksKey(ctx, issuer, key.ID),
	}, nil
}

// sign returns the RS256 JWT of payload with the header typ, signed by key. It
// signs through the key's signer, since a key's custody may keep the private key.
func sign(key Key, typ string, payload jwt.Claims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, payload)
	token.Header["typ"] = typ
	token.Header["kid"] = key.ID
	input, err := token.SigningString()
	if err != nil {
		return "", fmt.Errorf("encode a JWT of an identity key: %w", err)
	}
	digest := sha256.Sum256([]byte(input))
	signature, err := key.Signer.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("sign with the identity key %s: %w", key.ID, err)
	}
	return input + "." + token.EncodeSegment(signature), nil
}
