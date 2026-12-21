// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The tests below set SSH_AUTH_SOCK and the home directory, so none runs in
// parallel.

// agentKey is a key for the test agent to hold.
type agentKey struct {
	private ed25519.PrivateKey
	public  gossh.PublicKey
}

func newAgentKey(t *testing.T) agentKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	public, err := gossh.NewPublicKey(pub)
	require.NoError(t, err)
	return agentKey{private: priv, public: public}
}

// withoutAgent unsets SSH_AUTH_SOCK. Windows then falls back to the OpenSSH
// agent service, so there the test is skipped.
func withoutAgent(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows falls back to the OpenSSH agent service")
	}
	t.Setenv("SSH_AUTH_SOCK", "")
}

// useHome points the home directory at a new one whose .ssh holds files, so
// the only default key files are those the test writes. It returns .ssh.
func useHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(sshDir, 0700))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(sshDir, name), []byte(content), 0600))
	}
	return sshDir
}

func startKeyServer(t *testing.T, authorized ...gossh.PublicKey) *harness.SSHServer {
	t.Helper()
	return harness.StartSSHServer(t, harness.SSHServerOptions{User: testUser, AuthorizedKeys: authorized})
}

func hopConfig(server *harness.SSHServer, auth ir.SSHAuth) Config {
	return Config{
		Host:    "127.0.0.1",
		Port:    server.Port,
		User:    testUser,
		SSHAuth: auth,
		Timeout: 10 * time.Second,
	}
}

// open opens a session over cfg and closes it.
func open(t *testing.T, cfg Config) error {
	t.Helper()
	return openContext(context.Background(), cfg)
}

func openContext(ctx context.Context, cfg Config) error {
	client, err := NewClient(ctx, &cfg)
	if err != nil {
		return err
	}
	conn, session, err := client.NewSession(ctx)
	if err != nil {
		return err
	}
	_ = session.Close()
	return conn.Close()
}

// A hop that sets neither a key nor a password authenticates with a key that
// ssh-agent holds, directly and through a bastion.
func TestAgentKeysWithoutCredentials(t *testing.T) {
	useHome(t, nil)
	other, deploy := newAgentKey(t), newAgentKey(t)
	harness.StartSSHAgent(t, other.private, deploy.private)
	target := startKeyServer(t, deploy.public)

	require.NoError(t, open(t, hopConfig(target, ir.SSHAuth{})))

	bastion := startKeyServer(t, deploy.public)
	cfg := hopConfig(target, ir.SSHAuth{})
	cfg.Bastion = &BastionConfig{Host: "127.0.0.1", Port: bastion.Port, User: testUser}
	require.NoError(t, open(t, cfg))
}

// A key given as a public key file signs through ssh-agent, and is the only
// key offered, so an agent holding many keys does not exhaust the server's
// authentication attempts.
func TestAgentPublicKeyFile(t *testing.T) {
	deploy := newAgentKey(t)
	harness.StartSSHAgent(t, newAgentKey(t).private, newAgentKey(t).private, deploy.private)
	pubPath := filepath.Join(t.TempDir(), "deploy.pub")
	require.NoError(t, os.WriteFile(pubPath, gossh.MarshalAuthorizedKey(deploy.public), 0600))
	server := startKeyServer(t, deploy.public)

	require.NoError(t, open(t, hopConfig(server, ir.SSHAuth{Key: pubPath})))
	assert.Equal(t, 1, server.AuthAttempts())
}

// An encrypted key file without a passphrase signs through ssh-agent when the
// agent holds the key. Otherwise the error names both ways to fix it.
func TestAgentEncryptedKeyFile(t *testing.T) {
	key := newTestKey(t)
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(keyPath, []byte(key.encrypted), 0600))
	server := startKeyServer(t, key.public)

	t.Run("Held", func(t *testing.T) {
		private, err := gossh.ParseRawPrivateKey([]byte(key.plain))
		require.NoError(t, err)
		harness.StartSSHAgent(t, private)
		require.NoError(t, open(t, hopConfig(server, ir.SSHAuth{Key: keyPath})))
	})
	t.Run("NotHeld", func(t *testing.T) {
		harness.StartSSHAgent(t, newAgentKey(t).private)
		err := open(t, hopConfig(server, ir.SSHAuth{Key: keyPath}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the key is encrypted and no passphrase is set; ssh-agent at ")
		assert.Contains(t, err.Error(), "does not hold the key "+gossh.FingerprintSHA256(key.public)+"; add it with ssh-add")
	})
}

// Default key files are offered before the agent's keys, so a hop that
// authenticated with a default key file still offers that key first.
func TestDefaultKeyFilesBeforeAgentKeys(t *testing.T) {
	key := newTestKey(t)
	useHome(t, map[string]string{"id_ed25519": key.plain})
	harness.StartSSHAgent(t, newAgentKey(t).private)
	server := startKeyServer(t, key.public)

	require.NoError(t, open(t, hopConfig(server, ir.SSHAuth{})))
	assert.Equal(t, 1, server.AuthAttempts())
}

// An encrypted default key file that the agent does not hold is offered
// after the agent's keys, so they still sign in. A server that accepts that
// key fails the sign-in with an error that names the file.
func TestDefaultKeyNotInAgent(t *testing.T) {
	key := newTestKey(t)
	keyPath := filepath.Join(useHome(t, map[string]string{"id_ed25519": key.encrypted}), "id_ed25519")
	other := newAgentKey(t)

	t.Run("AgentKeySignsIn", func(t *testing.T) {
		harness.StartSSHAgent(t, other.private)
		server := startKeyServer(t, key.public, other.public)
		require.NoError(t, open(t, hopConfig(server, ir.SSHAuth{})))
	})

	tests := []struct {
		name  string
		agent []any
	}{
		{name: "EmptyAgent"},
		{name: "OtherKeys", agent: []any{other.private}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			socket := harness.StartSSHAgent(t, tt.agent...)
			server := startKeyServer(t, key.public)
			err := open(t, hopConfig(server, ir.SSHAuth{}))
			require.ErrorContains(t, err, keyPath+": the key is encrypted and no passphrase is set; ssh-agent at "+socket+
				" does not hold the key "+gossh.FingerprintSHA256(key.public)+"; add it with ssh-add")
		})
	}
}

// A hop with no key to offer, or a key it cannot use, fails with an error
// that says why and how to fix it.
func TestAuthErrorsWithoutAgent(t *testing.T) {
	key := newTestKey(t)
	dir := t.TempDir()
	encryptedPath := filepath.Join(dir, "id_ed25519")
	pubPath := filepath.Join(dir, "id_ed25519.pub")
	require.NoError(t, os.WriteFile(encryptedPath, []byte(key.encrypted), 0600))
	require.NoError(t, os.WriteFile(pubPath, gossh.MarshalAuthorizedKey(key.public), 0600))
	ctx := WithSecretValues(context.Background(), map[string]string{"ssh/encrypted-key": key.encrypted})
	withoutAgent(t)

	tests := []struct {
		name  string
		files map[string]string
		auth  ir.SSHAuth
		// wantErr is the error, with {ssh} for the .ssh directory.
		wantErr string
	}{
		{
			name:    "NoDefaultKey",
			wantErr: "no SSH key to offer: no default key file (~/.ssh/id_rsa, id_ecdsa, id_ed25519, id_dsa); SSH_AUTH_SOCK is not set; set key or password, or add a key to ssh-agent",
		},
		{
			name:    "EncryptedDefaultKey",
			files:   map[string]string{"id_ed25519": key.encrypted},
			wantErr: "no SSH key to offer: {ssh}/id_ed25519: the key is encrypted and no passphrase is set; SSH_AUTH_SOCK is not set; set key or password, or add a key to ssh-agent",
		},
		{
			name:    "EncryptedKeyFile",
			auth:    ir.SSHAuth{Key: encryptedPath},
			wantErr: "failed to load SSH key from " + encryptedPath + ": the key is encrypted and no passphrase is set; set passphrase, or add the key to ssh-agent (SSH_AUTH_SOCK is not set)",
		},
		{
			name:    "EncryptedSecretKey",
			auth:    ir.SSHAuth{KeySecret: "ssh/encrypted-key"},
			wantErr: `key: secret "ssh/encrypted-key": the key is encrypted and no passphrase is set; set passphrase, or add the key to ssh-agent (SSH_AUTH_SOCK is not set)`,
		},
		{
			name:    "PublicKeyFile",
			auth:    ir.SSHAuth{Key: pubPath},
			wantErr: "failed to load SSH key from " + pubPath + ": a public key needs ssh-agent to hold its private key, and SSH_AUTH_SOCK is not set",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sshDir := useHome(t, tt.files)
			_, err := NewClient(ctx, &Config{Host: "app.example.com", SSHAuth: tt.auth})
			assert.EqualError(t, err, strings.ReplaceAll(tt.wantErr, "{ssh}", sshDir))
		})
	}
}

// A hop without credentials whose agent holds no keys fails when it connects,
// naming the agent.
func TestAgentHoldsNoKeys(t *testing.T) {
	useHome(t, nil)
	socket := harness.StartSSHAgent(t)
	server := startKeyServer(t, newAgentKey(t).public)

	err := open(t, hopConfig(server, ir.SSHAuth{}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no SSH key to offer: no default key file (~/.ssh/id_rsa, id_ecdsa, id_ed25519, id_dsa); ssh-agent at "+socket+" holds no keys; set key or password, or add a key to ssh-agent")
}

// A request to an agent that never answers ends with the handshake that
// made it, both when the agent is asked for its keys and when it is asked
// to sign, so cancelling a step or a node test does not wait on the agent.
// The error names the agent that did not answer.
func TestAgentRequestsEndWithHandshake(t *testing.T) {
	deploy := newAgentKey(t)
	pubPath := filepath.Join(t.TempDir(), "deploy.pub")
	require.NoError(t, os.WriteFile(pubPath, gossh.MarshalAuthorizedKey(deploy.public), 0600))
	socket := harness.StartSilentSSHAgent(t)
	server := startKeyServer(t, deploy.public)

	tests := []struct {
		name string
		home map[string]string
		auth ir.SSHAuth
	}{
		{name: "List", auth: ir.SSHAuth{}},
		{name: "ListWithKeyFile", home: map[string]string{"id_ed25519": newTestKey(t).plain}, auth: ir.SSHAuth{}},
		{name: "Sign", auth: ir.SSHAuth{Key: pubPath}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useHome(t, tt.home)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- openContext(ctx, hopConfig(server, tt.auth)) }()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorContains(t, err, "ssh-agent at "+socket+" did not answer")
			case <-time.After(10 * time.Second):
				t.Fatal("the handshake waited on the agent past its context")
			}
		})
	}
}
