// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"log/slog"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// NewTestManager creates a Manager pre-loaded with the given features for use in tests.
// It generates an ephemeral ed25519 key pair, signs a JWT with the requested features,
// and updates the manager's internal state so Checker() returns a licensed state.
func NewTestManager(features ...string) *Manager {
	return newTestManager("pro", time.Now().Add(24*time.Hour), nil, features...)
}

// NewConnectedTestManager creates a Manager like NewTestManager whose server
// is connected to Dagu Cloud.
func NewConnectedTestManager(features ...string) *Manager {
	m := NewTestManager(features...)
	m.activation = &ActivationData{ServerID: "server-test", HeartbeatSecret: "heartbeat-test"}
	return m
}

// NewExpiredTestManager creates a Manager with a loaded license that is expired
// and outside its grace period.
func NewExpiredTestManager(features ...string) *Manager {
	zeroGraceDays := 0
	return newTestManager("pro", time.Now().Add(-time.Hour), &zeroGraceDays, features...)
}

// NewFreeTestManager creates a Manager with a valid license on the free plan
// that claims the given features.
func NewFreeTestManager(features ...string) *Manager {
	return newTestManager(PlanFree, time.Now().Add(24*time.Hour), nil, features...)
}

// TrustTestLicenses makes the process verify licenses with a new key instead of
// the one of Dagu Cloud. It returns a function that signs an activation which
// connects the server called serverID to Dagu Cloud. Call it while the package
// of a test initializes, before anything reads PublicKey.
func TrustTestLicenses() (activate func(serverID string) *ActivationData) {
	pub, priv := newTestKey()
	pubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	return func(serverID string) *ActivationData {
		_, token := signTestLicense(priv, PlanFree, time.Now().Add(24*time.Hour), nil)
		return &ActivationData{
			Token: token, HeartbeatSecret: "heartbeat-test", LicenseKey: "DAGU-TEST", ServerID: serverID,
		}
	}
}

func newTestManager(plan string, expiresAt time.Time, graceDays *int, features ...string) *Manager {
	pub, priv := newTestKey()
	claims, signed := signTestLicense(priv, plan, expiresAt, graceDays, features...)
	m := NewManager(ManagerConfig{}, pub, nil, slog.Default())
	m.state.Update(claims, signed)
	return m
}

func newTestKey() (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic("ed25519.GenerateKey: " + err.Error())
	}
	return pub, priv
}

func signTestLicense(key ed25519.PrivateKey, plan string, expiresAt time.Time, graceDays *int, features ...string) (*LicenseClaims, string) {
	claims := &LicenseClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "dagu-test",
			Subject:   "test-license",
		},
		ClaimsVersion: 1,
		Plan:          plan,
		Features:      features,
		ActivationID:  "act-test",
		GraceDays:     graceDays,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	signed, err := token.SignedString(key)
	if err != nil {
		panic("jwt sign: " + err.Error())
	}
	return claims, signed
}
