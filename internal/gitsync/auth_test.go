// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cryptossh "golang.org/x/crypto/ssh"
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
	auth, err := client.getAuth()
	require.NoError(t, err)
	keys, ok := auth.(*ssh.PublicKeys)
	require.True(t, ok)
	want, err := cryptossh.NewPublicKey(pub)
	require.NoError(t, err)
	assert.Equal(t, want.Marshal(), keys.Signer.PublicKey().Marshal())

	client = NewGitClient(&Config{Auth: AuthConfig{Type: AuthTypeSSH, SSHKey: "not a key"}}, "")
	_, err = client.getAuth()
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
		auth, err := client.getAuth()
		require.NoError(t, err, repo)
		keys, ok := auth.(*ssh.PublicKeys)
		require.True(t, ok, repo)
		assert.Equal(t, user, keys.User, repo)
	}
}
