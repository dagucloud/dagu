// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cryptossh "golang.org/x/crypto/ssh"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// An SSH key given as content authenticates without a key file.
func TestSSHKeyContentAuth(t *testing.T) {
	t.Parallel()

	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := cryptossh.MarshalPrivateKey(key, "")
	require.NoError(t, err)

	client := NewGitClient(&Config{Auth: AuthConfig{
		Type:   AuthTypeSSH,
		SSHKey: string(pem.EncodeToMemory(block)),
	}}, "")
	auth, err := client.getAuth(t.Context())
	require.NoError(t, err)
	keys, ok := auth.(*ssh.PublicKeys)
	require.True(t, ok)
	want, err := cryptossh.NewPublicKey(pub)
	require.NoError(t, err)
	assert.Equal(t, want.Marshal(), keys.Signer.PublicKey().Marshal())

	client = NewGitClient(&Config{Auth: AuthConfig{Type: AuthTypeSSH, SSHKey: "not a key"}}, "")
	_, err = client.getAuth(t.Context())
	require.Error(t, err)
}

// An SSH key authenticates as the user its repository names, as
// deploy@git.example.com:org/repo.git does, and as git when it names none.
func TestSSHKeyUser(t *testing.T) {
	t.Parallel()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := cryptossh.MarshalPrivateKey(key, "")
	require.NoError(t, err)

	for repo, user := range map[string]string{
		"git@github.com:acme/dags.git":                   "git",
		"deploy@git.example.com:acme/dags.git":           "deploy",
		"ssh://deploy@git.example.com/acme/dags.git":     "deploy",
		"ssh://deploy:pw@git.example.com:2222/acme/dags": "deploy",
		"ssh://git.example.com/acme/dags.git":            "git",
	} {
		client := NewGitClient(&Config{Repository: repo, Auth: AuthConfig{
			Type:   AuthTypeSSH,
			SSHKey: string(pem.EncodeToMemory(block)),
		}}, "")
		auth, err := client.getAuth(t.Context())
		require.NoError(t, err, repo)
		keys, ok := auth.(*ssh.PublicKeys)
		require.True(t, ok, repo)
		assert.Equal(t, user, keys.User, repo)
	}
}

// A key file that holds a public key, or an encrypted key without a
// passphrase, signs through the server's ssh-agent. Key content never does:
// any namespace can set it, and the agent's keys are the server's.
func TestSSHKeyInAgent(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	public, err := cryptossh.NewPublicKey(pub)
	require.NoError(t, err)
	block, err := cryptossh.MarshalPrivateKeyWithPassphrase(key, "", []byte("secret"))
	require.NoError(t, err)
	keys := map[string][]byte{
		"PublicKey":    cryptossh.MarshalAuthorizedKey(public),
		"EncryptedKey": pem.EncodeToMemory(block),
	}
	harness.StartSSHAgent(t, key)

	for name, content := range keys {
		t.Run(name+"File", func(t *testing.T) {
			keyPath := filepath.Join(t.TempDir(), "deploy")
			require.NoError(t, os.WriteFile(keyPath, content, 0o600))
			client := NewGitClient(&Config{Auth: AuthConfig{Type: AuthTypeSSH, SSHKeyPath: keyPath}}, "")
			auth, err := client.getAuth(t.Context())
			require.NoError(t, err)
			signer := auth.(*ssh.PublicKeys).Signer
			data := []byte("session")
			sig, err := signer.Sign(rand.Reader, data)
			require.NoError(t, err)
			require.NoError(t, public.Verify(data, sig))
		})
		t.Run(name+"Content", func(t *testing.T) {
			client := NewGitClient(&Config{Auth: AuthConfig{Type: AuthTypeSSH, SSHKey: string(content)}}, "")
			_, err := client.getAuth(t.Context())
			require.Error(t, err)
		})
	}
}

// Connection authentication sends the token that the connection's source
// hands out for the repository, as GitHub takes an app's token, and a
// network error leaves that token out, as it leaves out a configured one.
func TestConnectionAuth(t *testing.T) {
	t.Parallel()

	var asked []string
	client := NewGitClient(&Config{
		Repository: "https://github.com/acme/dags.git",
		Auth:       AuthConfig{Type: AuthTypeConnection, Connection: "github-acme"},
	}, "")
	client.tokens = func(_ context.Context, connection, repository string) (string, error) {
		asked = append(asked, connection, repository)
		return "ghs-s3cret", nil
	}
	auth, err := client.getAuth(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &http.BasicAuth{Username: "x-access-token", Password: "ghs-s3cret"}, auth)
	assert.Equal(t, []string{"github-acme", "acme/dags"}, asked)

	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs-s3cret"))
	err = client.wrapAuthError(errors.New("token ghs-s3cret is refused; Authorization: Basic "+basic), "pull")
	assert.NotContains(t, err.Error(), "s3cret")
	assert.NotContains(t, err.Error(), basic)

	client.tokens = nil
	_, err = client.getAuth(t.Context())
	require.Error(t, err)
}
