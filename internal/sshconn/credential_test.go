// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// testKey is an ed25519 key in plain and passphrase-protected OpenSSH PEM
// form. The protected form takes one bcrypt round (ssh-keygen -a 1), which
// the parser reads from the key, so decrypting it stays cheap under the race
// detector.
type testKey struct {
	public    gossh.PublicKey
	plain     string
	encrypted string
}

const testPassphrase = "correct horse"

const testKeyPlain = `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACD7OQFguatRwgvQpyihqU5WWjd9ouBqNzMLMp+FwkuaEAAAAIhCfLC3Qnyw
twAAAAtzc2gtZWQyNTUxOQAAACD7OQFguatRwgvQpyihqU5WWjd9ouBqNzMLMp+FwkuaEA
AAAEAjLXemuvPNRbjs0cEGvGknnfz774xIgPSUOXad03SGMfs5AWC5q1HCC9CnKKGpTlZa
N32i4Go3Mwsyn4XCS5oQAAAAAAECAwQF
-----END OPENSSH PRIVATE KEY-----
`

const testKeyEncrypted = `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAACmFlczI1Ni1jdHIAAAAGYmNyeXB0AAAAGAAAABAFRME2pQ
5dS0ejUySYRCOqAAAAAQAAAAEAAAAzAAAAC3NzaC1lZDI1NTE5AAAAIPs5AWC5q1HCC9Cn
KKGpTlZaN32i4Go3Mwsyn4XCS5oQAAAAkKx9oxYDyGG7IGKjjo6Yw3pABxtLcdZb4kNO9z
qJJDuaRhiQVDuO+ohAUO6TuV9XNcwzJomd/dIYOFVS3eoge/qHPegNlPO/Z+sakMCaDFfk
aFyPJ5XjyASt3TxU9FL3l5F1+nDJjiaQTWujSqGRsPLvLTAaIokGoQy1IyWXriJCiMqwO5
ERWQms36fBGpLRkw==
-----END OPENSSH PRIVATE KEY-----
`

func newTestKey(t *testing.T) testKey {
	t.Helper()

	signer, err := gossh.ParsePrivateKey([]byte(testKeyPlain))
	require.NoError(t, err)
	return testKey{public: signer.PublicKey(), plain: testKeyPlain, encrypted: testKeyEncrypted}
}

func TestKeySigner(t *testing.T) {
	t.Parallel()

	key := newTestKey(t)
	encryptedPath := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(encryptedPath, []byte(key.encrypted), 0600))

	ctx := WithSecretValues(context.Background(), map[string]string{
		"ssh/key":            key.plain,
		"ssh/encrypted-key":  key.encrypted,
		"ssh/passphrase":     testPassphrase,
		"ssh/bad-passphrase": "wrong",
		"ssh/not-a-key":      "-----BEGIN OPENSSH PRIVATE KEY----- flattened onto one line",
	})

	tests := []struct {
		name    string
		auth    ir.SSHAuth
		wantErr string
	}{
		{name: "SecretKey", auth: ir.SSHAuth{KeySecret: "ssh/key"}},
		{
			name: "SecretKeyIgnoresPassphraseWhenUnencrypted",
			auth: ir.SSHAuth{KeySecret: "ssh/key", Passphrase: "unused"},
		},
		{
			name: "EncryptedSecretKeyWithSecretPassphrase",
			auth: ir.SSHAuth{KeySecret: "ssh/encrypted-key", PassphraseSecret: "ssh/passphrase"},
		},
		{
			name: "EncryptedPathKeyWithLiteralPassphrase",
			auth: ir.SSHAuth{Key: encryptedPath, Passphrase: testPassphrase},
		},
		{
			name:    "EncryptedWithoutPassphrase",
			auth:    ir.SSHAuth{KeySecret: "ssh/encrypted-key"},
			wantErr: `key: secret "ssh/encrypted-key": the key is encrypted and no passphrase is set`,
		},
		{
			name:    "WrongPassphrase",
			auth:    ir.SSHAuth{KeySecret: "ssh/encrypted-key", PassphraseSecret: "ssh/bad-passphrase"},
			wantErr: `key: secret "ssh/encrypted-key": the passphrase does not unlock the key`,
		},
		{
			name:    "NotAKey",
			auth:    ir.SSHAuth{KeySecret: "ssh/not-a-key"},
			wantErr: `key: secret "ssh/not-a-key": the value is not a private key; check that its line breaks were kept`,
		},
		{
			name:    "UnresolvedRef",
			auth:    ir.SSHAuth{KeySecret: "ssh/missing"},
			wantErr: `key: secret "ssh/missing" was not resolved at run start`,
		},
		{
			name:    "UnresolvedPassphraseRef",
			auth:    ir.SSHAuth{KeySecret: "ssh/key", PassphraseSecret: "ssh/missing"},
			wantErr: `passphrase: secret "ssh/missing" was not resolved at run start`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			signer, err := keySigner(ctx, tt.auth, "")
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, key.public.Marshal(), signer.PublicKey().Marshal())
		})
	}
}

// A client reads credentials given as secret refs from the values resolved
// at run start, for the target and for its bastion.
func TestNewClientReadsSecretCredentials(t *testing.T) {
	t.Parallel()

	key := newTestKey(t)
	ctx := WithSecretValues(context.Background(), map[string]string{
		"ssh/key":     key.encrypted,
		"ssh/phrase":  testPassphrase,
		"ssh/jump-pw": "jump-password",
	})

	client, err := NewClient(ctx, &Config{
		Host:    "app.example.com",
		User:    "deploy",
		SSHAuth: ir.SSHAuth{KeySecret: "ssh/key", PassphraseSecret: "ssh/phrase"},
		Bastion: &BastionConfig{
			Host:    "jump.example.com",
			User:    "ops",
			SSHAuth: ir.SSHAuth{PasswordSecret: "ssh/jump-pw"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, client.bastionCfg)

	_, err = NewClient(context.Background(), &Config{
		Host:    "app.example.com",
		SSHAuth: ir.SSHAuth{PasswordSecret: "ssh/password"},
	})
	require.EqualError(t, err, `password: secret "ssh/password" was not resolved at run start`)
}
