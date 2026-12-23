// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"
)

const (
	// keyBits is the size of every key. Microsoft Entra ID and Dagu Cloud
	// take 2048-bit RSA keys.
	keyBits = 2048
	// retiredKeyLifetime is how long a retired key stays published: the
	// longest life of a token it signed, and five minutes of clock skew.
	retiredKeyLifetime = tokenLifetime + 5*time.Minute
	// maxKeys is the most keys Dagu Cloud accepts from a server.
	maxKeys = 3
)

// ErrRotationRefused reports a rotation that the state of the key set does
// not allow. The error says why.
var ErrRotationRefused = errors.New("the identity keys cannot be rotated")

// KeyState is where a key is in its life.
type KeyState string

const (
	// KeyNext is a key that is published and does not sign yet.
	KeyNext KeyState = "next"
	// KeyCurrent is the key that signs.
	KeyCurrent KeyState = "current"
	// KeyRetired is a key that no longer signs and stays published until
	// the tokens it signed have expired.
	KeyRetired KeyState = "retired"
)

// Key is one RSA signing key.
type Key struct {
	// ID is the key's kid: its JWK thumbprint (RFC 7638).
	ID    string
	State KeyState
	// CreatedAt is when the key joined the set, and so was published.
	CreatedAt time.Time
	// RetiredAt is when the key stopped signing. It is zero unless State is
	// KeyRetired.
	RetiredAt time.Time
	Public    *rsa.PublicKey
	// Signer signs with the private key, which it does not need to reveal.
	Signer crypto.Signer
}

// publishedUntil returns when a retired key leaves the published keys.
func (k Key) publishedUntil() time.Time {
	return k.RetiredAt.Add(retiredKeyLifetime)
}

// NewKey returns the key that signer signs with, without a state. It fails
// when that is not a 2048-bit RSA key.
func NewKey(signer crypto.Signer) (Key, error) {
	public, ok := signer.Public().(*rsa.PublicKey)
	if !ok || public.N.BitLen() != keyBits {
		return Key{}, fmt.Errorf("an identity key must be a %d-bit RSA key", keyBits)
	}
	return Key{ID: thumbprint(public), Public: public, Signer: signer}, nil
}

// KeySet holds a server's keys, oldest first. One of them is current. Its
// methods return a new set and leave the receiver as it is.
type KeySet []Key

// NewKeySet returns a set with one new key, which is current.
func NewKeySet(now time.Time) (KeySet, error) {
	key, err := generateKey(KeyCurrent, now)
	if err != nil {
		return nil, err
	}
	return KeySet{key}, nil
}

// Published returns the keys that verifiers accept at now: all but those
// that retired 20 minutes ago or earlier.
func (s KeySet) Published(now time.Time) KeySet {
	return slices.DeleteFunc(slices.Clone(s), func(k Key) bool {
		return k.State == KeyRetired && !now.Before(k.publishedUntil())
	})
}

// NextExpiry returns when the next retired key leaves the keys published at
// now. It is zero when no key will, unless the set is rotated.
func (s KeySet) NextExpiry(now time.Time) time.Time {
	var next time.Time
	for _, key := range s.Published(now) {
		if key.State == KeyRetired && (next.IsZero() || key.publishedUntil().Before(next)) {
			next = key.publishedUntil()
		}
	}
	return next
}

// AddNext returns the published keys and a new next key. It fails with
// ErrRotationRefused when the set has a next key.
func (s KeySet) AddNext(now time.Time) (KeySet, error) {
	if s.index(KeyNext) >= 0 {
		return nil, fmt.Errorf("%w: the key set already has a next key; activate it first", ErrRotationRefused)
	}
	key, err := generateKey(KeyNext, now)
	if err != nil {
		return nil, err
	}
	return append(s.Published(now), key).capped(), nil
}

// ActivateNext returns the published keys with the next key current and the
// current one retired. It fails with ErrRotationRefused when the set has no
// next key, or when that key was published for less than minPublished.
func (s KeySet) ActivateNext(now time.Time, minPublished time.Duration) (KeySet, error) {
	set := s.Published(now)
	next := set.index(KeyNext)
	if next < 0 {
		return nil, fmt.Errorf("%w: the key set has no next key; add one first", ErrRotationRefused)
	}
	if allowed := set[next].CreatedAt.Add(minPublished); now.Before(allowed) {
		return nil, fmt.Errorf("%w: verifiers may not know the next key yet; it can be activated from %s",
			ErrRotationRefused, allowed.UTC().Format(time.RFC3339))
	}
	set.retireCurrent(now)
	set[next].State = KeyCurrent
	return set, nil
}

// ReplaceCurrent returns a set with one new key, for a current key that
// leaked. No other key stays published: whoever read the leaked key could read
// the others too. So the tokens that the old keys signed stop verifying.
func (KeySet) ReplaceCurrent(now time.Time) (KeySet, error) {
	return NewKeySet(now)
}

// current returns the key that signs.
func (s KeySet) current() (Key, error) {
	i := s.index(KeyCurrent)
	if i < 0 {
		return Key{}, errors.New("the identity key set has no current key")
	}
	return s[i], nil
}

// retireCurrent retires the current key in place.
func (s KeySet) retireCurrent(now time.Time) {
	if i := s.index(KeyCurrent); i >= 0 {
		s[i].State, s[i].RetiredAt = KeyRetired, now
	}
}

// capped drops the keys that retired first until the set fits in maxKeys. A
// set outgrows it only when keys are rotated several times within
// retiredKeyLifetime. A verifier that Dagu Cloud serves would otherwise never
// learn of the newest key.
func (s KeySet) capped() KeySet {
	for len(s) > maxKeys {
		oldest := s.index(KeyRetired)
		s = slices.Delete(s, oldest, oldest+1)
	}
	return s
}

// index returns the position of the first key in state, or -1.
func (s KeySet) index(state KeyState) int {
	return slices.IndexFunc(s, func(k Key) bool { return k.State == state })
}

func generateKey(state KeyState, now time.Time) (Key, error) {
	private, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return Key{}, fmt.Errorf("generate an identity key: %w", err)
	}
	key, err := NewKey(private)
	if err != nil {
		return Key{}, err
	}
	key.State, key.CreatedAt = state, now
	return key, nil
}

// thumbprint returns the RFC 7638 thumbprint of key: the hash of the JSON
// that holds the required JWK members in lexical order.
func thumbprint(key *rsa.PublicKey) string {
	n, e := jwkNumbers(key)
	sum := sha256.Sum256(fmt.Appendf(nil, `{"e":"%s","kty":"RSA","n":"%s"}`, e, n))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// jwkNumbers returns the modulus and exponent of key as a JWK encodes them.
func jwkNumbers(key *rsa.PublicKey) (n, e string) {
	encode := base64.RawURLEncoding.EncodeToString
	return encode(key.N.Bytes()), encode(big.NewInt(int64(key.E)).Bytes())
}
