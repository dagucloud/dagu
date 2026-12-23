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
	// KeyWithdrawn is a key that is not published and signs no token. Dagu
	// Cloud may still have it, and then replaces it only with a proof that it
	// signed, as ProveUpload returns.
	KeyWithdrawn KeyState = "withdrawn"
)

// Key is one RSA signing key.
type Key struct {
	// ID is the key's kid: its JWK thumbprint (RFC 7638).
	ID    string
	State KeyState
	// CreatedAt is when the key joined the set, and so was published.
	CreatedAt time.Time
	// RetiredAt is when the key became KeyRetired. It is zero for a key that
	// never did.
	RetiredAt time.Time
	Public    *rsa.PublicKey
	// Signer signs with the private key, which it does not need to reveal.
	Signer crypto.Signer
}

// published reports whether verifiers accept the key at now.
func (k Key) published(now time.Time) bool {
	return k.State != KeyWithdrawn && (k.State != KeyRetired || now.Before(k.publishedUntil()))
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

// Published returns the keys that verifiers accept at now: all but the withdrawn
// ones and those that retired 20 minutes ago or earlier.
func (s KeySet) Published(now time.Time) KeySet {
	return slices.DeleteFunc(slices.Clone(s), func(k Key) bool { return !k.published(now) })
}

// DropUnpublished returns the keys that verifiers accept at now, and those of
// held, the IDs of the keys that Dagu Cloud has. The others serve no purpose.
func (s KeySet) DropUnpublished(now time.Time, held []string) KeySet {
	return slices.DeleteFunc(slices.Clone(s), func(k Key) bool {
		return !k.published(now) && !slices.Contains(held, k.ID)
	})
}

// withdrawUnpublished returns a copy of the set in which every key that
// verifiers do not accept at now is withdrawn.
func (s KeySet) withdrawUnpublished(now time.Time) KeySet {
	set := slices.Clone(s)
	for i := range set {
		if !set[i].published(now) {
			set[i].State = KeyWithdrawn
		}
	}
	return set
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

// AddNext returns the set with a new next key. It fails with ErrRotationRefused
// when the set has a next key. Keys that are not published any more are
// withdrawn, as is the key that retired first when more than three would be
// published.
func (s KeySet) AddNext(now time.Time) (KeySet, error) {
	if s.index(KeyNext) >= 0 {
		return nil, fmt.Errorf("%w: the key set already has a next key; activate it first", ErrRotationRefused)
	}
	key, err := generateKey(KeyNext, now)
	if err != nil {
		return nil, err
	}
	return append(s.withdrawUnpublished(now), key).capped(now), nil
}

// ActivateNext returns the set with the next key current and the current one
// retired. It fails with ErrRotationRefused when the set has no next key, or
// when that key was published for less than minPublished. Keys that are not
// published any more are withdrawn.
func (s KeySet) ActivateNext(now time.Time, minPublished time.Duration) (KeySet, error) {
	set := s.withdrawUnpublished(now)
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

// ReplaceCurrent returns the set with a new current key and every other one
// withdrawn, for a current key that leaked: whoever read the leaked key could
// read the others too. So the tokens that the old keys signed stop verifying.
func (s KeySet) ReplaceCurrent(now time.Time) (KeySet, error) {
	key, err := generateKey(KeyCurrent, now)
	if err != nil {
		return nil, err
	}
	set := slices.Clone(s)
	for i := range set {
		set[i].State = KeyWithdrawn
	}
	return append(set, key), nil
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

// capped withdraws, in place, the keys that retired first until at most maxKeys
// are published. A set outgrows that only when keys are rotated several times
// within retiredKeyLifetime. A verifier that Dagu Cloud serves would otherwise
// never learn of the newest key.
func (s KeySet) capped(now time.Time) KeySet {
	for len(s.Published(now)) > maxKeys {
		s[s.index(KeyRetired)].State = KeyWithdrawn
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
