// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// nodeConfig returns a password connection to the node web01 at port, with
// its host key checked against trusted.
func nodeConfig(port string, trusted trustedKeys) Config {
	return Config{
		Host:        "127.0.0.1",
		Port:        port,
		User:        testUser,
		SSHAuth:     ir.SSHAuth{Password: testPassword},
		Timeout:     10 * time.Second,
		NodeHostKey: &NodeHostKey{Node: "web01", Trusted: trusted},
	}
}

// throughBastion adds the bastion node jump at port to cfg.
func throughBastion(cfg Config, port string, trusted trustedKeys) Config {
	cfg.Bastion = &BastionConfig{
		Host:        "127.0.0.1",
		Port:        port,
		User:        testUser,
		SSHAuth:     ir.SSHAuth{Password: testPassword},
		NodeHostKey: &NodeHostKey{Node: "jump", Trusted: trusted},
	}
	return cfg
}

// A test reports the fingerprint each hop presented, and runs true once it
// has authenticated.
func TestConnectionReportsEachHop(t *testing.T) {
	t.Parallel()

	bastion := startTestServer(t)
	target := startTestServer(t)
	trusted := trustedKeys{"jump": bastion.HostKey, "web01": target.HostKey}

	test, err := TestConnection(context.Background(), throughBastion(nodeConfig(target.Port, trusted), bastion.Port, trusted))
	require.NoError(t, err)

	assert.Equal(t, gossh.FingerprintSHA256(target.HostKey), test.Fingerprint)
	assert.Equal(t, gossh.FingerprintSHA256(bastion.HostKey), test.BastionFingerprint)
	assert.Len(t, target.Commands(), 1)
}

// A test runs true as a run's command step runs, through the node's shell,
// so a shell the node lacks fails the test as it fails every run.
func TestConnectionUsesNodeShell(t *testing.T) {
	t.Parallel()

	target := startTestServer(t)
	cfg := nodeConfig(target.Port, trustedKeys{"web01": target.HostKey})
	cfg.Shell = "dagu-missing-shell"

	_, err := TestConnection(context.Background(), cfg)
	require.ErrorContains(t, err, "dagu-missing-shell")
}

// A node's shell reaches the server as written, so its quotes, escapes, and
// variables mean what they mean in the server's shell. Each argument a step
// adds with shell_args reaches the shell whole.
func TestConnectionRunsNodeShellAsWritten(t *testing.T) {
	// Not parallel: the server's shell reads a variable set here.
	t.Setenv("DAGU_TEST_SHELL_VALUE", "from the server")

	dir := filepath.Join(t.TempDir(), "my dir")
	require.NoError(t, os.Mkdir(dir, 0o750))
	argv := filepath.Join(dir, "argv")
	rcFile := filepath.Join(dir, "my rc")
	// The recorder writes its arguments, one per line, then hands stdin, which
	// holds the script, to a shell.
	recorder := filepath.Join(dir, "record args")
	script := "printf '%s\\n' \"$@\" > " + cmdutil.ShellQuote(argv) + "\nexec sh\n"
	require.NoError(t, os.WriteFile(recorder, []byte(script), 0o600))

	target := startTestServer(t)
	port, err := strconv.Atoi(target.Port)
	require.NoError(t, err)
	cfg := NodeConfig(inventory.ResolvedNode{
		Name:          "web01",
		Host:          "127.0.0.1",
		Port:          port,
		User:          testUser,
		Auth:          ir.SSHAuth{Password: testPassword},
		StrictHostKey: true,
		Timeout:       10 * time.Second,
		Shell:         "sh " + cmdutil.ShellQuote(recorder) + " --rcfile " + cmdutil.ShellQuote(rcFile) + ` two\ words "--value=$DAGU_TEST_SHELL_VALUE"`,
	}, nil, trustedKeys{"web01": target.HostKey})
	cfg.ShellArgs = []string{"one argument"}

	_, err = TestConnection(context.Background(), cfg)
	require.NoError(t, err)

	got, err := os.ReadFile(argv)
	require.NoError(t, err)
	want := []string{"--rcfile", rcFile, "two words", "--value=from the server", "one argument"}
	assert.Equal(t, strings.Join(want, "\n")+"\n", string(got))
}

// A test that meets an unknown key reports the hop and the key it presented,
// and sends that hop no credential.
func TestConnectionRefusesUnknownKey(t *testing.T) {
	t.Parallel()

	bastion := startTestServer(t)
	target := startTestServer(t)
	trusted := trustedKeys{"jump": bastion.HostKey}

	test, err := TestConnection(context.Background(), throughBastion(nodeConfig(target.Port, trusted), bastion.Port, trusted))

	refused, ok := AsHostKeyRefusal(err)
	require.True(t, ok, "want a host key refusal, got %v", err)
	assert.Equal(t, HostKeyRefusal{Hop: hopNode, Node: "web01", Presented: gossh.FingerprintSHA256(target.HostKey)}, refused)
	assert.Equal(t, refused.Presented, test.Fingerprint)
	assert.Zero(t, target.AuthAttempts(), "credentials sent to the target")
	assert.Empty(t, target.Commands())
}

// A changed key's refusal names, among the expected keys, the one trusted
// for the node, which a trust of the new key must replace.
func TestConnectionRefusesChangedKey(t *testing.T) {
	t.Parallel()

	target := startTestServer(t)
	pinned, trustedKey := newPublicKey(t), newPublicKey(t)
	cfg := nodeConfig(target.Port, trustedKeys{"web01": trustedKey})
	cfg.NodeHostKey.Pinned = authorizedKey(pinned)

	_, err := TestConnection(context.Background(), cfg)

	refused, ok := AsHostKeyRefusal(err)
	require.True(t, ok, "want a host key refusal, got %v", err)
	assert.Equal(t, HostKeyRefusal{
		Hop:       hopNode,
		Node:      "web01",
		Presented: gossh.FingerprintSHA256(target.HostKey),
		Expected:  []string{gossh.FingerprintSHA256(pinned), gossh.FingerprintSHA256(trustedKey)},
		Trusted:   gossh.FingerprintSHA256(trustedKey),
	}, refused)
	assert.Zero(t, target.AuthAttempts(), "credentials sent to the target")
}

// FindHostKey finds whichever of a server's keys has the fingerprint, and
// sends the server no credential.
func TestFindHostKey(t *testing.T) {
	t.Parallel()

	ed25519Host := newEd25519Signer(t)
	ecdsaHost := newECDSASigner(t)
	server := startHandshakeServer(t, ecdsaHost, ed25519Host)
	cfg := nodeConfig(server.port, nil)

	for _, want := range []gossh.PublicKey{ed25519Host.PublicKey(), ecdsaHost.PublicKey()} {
		key, err := FindHostKey(context.Background(), cfg, gossh.FingerprintSHA256(want))
		require.NoError(t, err)
		assert.Equal(t, want.Marshal(), key.Marshal())
	}

	_, err := FindHostKey(context.Background(), cfg, gossh.FingerprintSHA256(newPublicKey(t)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), gossh.FingerprintSHA256(ed25519Host.PublicKey()))
	assert.Contains(t, err.Error(), gossh.FingerprintSHA256(ecdsaHost.PublicKey()))
	assert.Zero(t, server.authAttempts.Load(), "credentials sent to the server")
}

// Through a bastion, FindHostKey checks the bastion's key before it sends
// the bastion its credentials.
func TestFindHostKeyThroughBastion(t *testing.T) {
	t.Parallel()

	targetHost := newEd25519Signer(t)
	target := startHandshakeServer(t, targetHost)
	targetKey := gossh.FingerprintSHA256(targetHost.PublicKey())
	t.Cleanup(func() { assert.Zero(t, target.authAttempts.Load(), "credentials sent to the target") })

	t.Run("BastionTrusted", func(t *testing.T) {
		t.Parallel()
		bastion := startTestServer(t)
		trusted := trustedKeys{"jump": bastion.HostKey}

		key, err := FindHostKey(context.Background(), throughBastion(nodeConfig(target.port, trusted), bastion.Port, trusted), targetKey)
		require.NoError(t, err)
		assert.Equal(t, targetKey, gossh.FingerprintSHA256(key))
		assert.Equal(t, 1, bastion.AuthAttempts())
	})
	t.Run("BastionUnknown", func(t *testing.T) {
		t.Parallel()
		bastion := startTestServer(t)

		_, err := FindHostKey(context.Background(), throughBastion(nodeConfig(target.port, nil), bastion.Port, nil), targetKey)
		refused, ok := AsHostKeyRefusal(err)
		require.True(t, ok, "want a host key refusal, got %v", err)
		assert.Equal(t, hopBastion, refused.Hop)
		assert.Equal(t, "jump", refused.Node)
		assert.Zero(t, bastion.AuthAttempts(), "credentials sent to the bastion")
	})
}
