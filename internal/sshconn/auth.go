// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// defaultKeyFiles are the key files in ~/.ssh that a hop without a key or a
// password offers, in this order.
var defaultKeyFiles = []string{"id_rsa", "id_ecdsa", "id_ed25519", "id_dsa"}

var (
	// errEncryptedKey reports an encrypted key that has no passphrase, and
	// no ssh-agent to sign with it instead.
	errEncryptedKey = errors.New("the key is encrypted and no passphrase is set")
	// errPublicKey reports a public key with no ssh-agent to sign with it.
	errPublicKey = errors.New("a public key needs ssh-agent to hold its private key, and SSH_AUTH_SOCK is not set")
)

// hopAuth returns how a hop authenticates in the handshake whose context is
// ctx. A request it makes to ssh-agent ends when ctx does, so an agent that
// never answers cannot hold a cancelled handshake.
type hopAuth func(ctx context.Context) ssh.AuthMethod

// newHopAuth returns how a hop authenticates: with its key, else with its
// password, else with the default key files and the keys ssh-agent holds.
// prefix names the hop's fields in errors, such as "bastion.".
func newHopAuth(ctx context.Context, auth ir.SSHAuth, prefix string) (hopAuth, error) {
	switch {
	case auth.HasKey():
		signer, err := keySigner(ctx, auth, prefix)
		if err != nil {
			return nil, withKeyHint(err)
		}
		return func(ctx context.Context) ssh.AuthMethod {
			return ssh.PublicKeys(bindSigner(ctx, signer))
		}, nil
	case auth.HasPassword():
		password, err := credentialValue(ctx, prefix+"password", auth.Password, auth.PasswordSecret)
		if err != nil {
			return nil, err
		}
		return staticAuth(ssh.Password(password)), nil
	default:
		return defaultKeys(ctx, auth, prefix)
	}
}

// staticAuth returns a hopAuth that makes no request to ssh-agent.
func staticAuth(method ssh.AuthMethod) hopAuth {
	return func(context.Context) ssh.AuthMethod { return method }
}

// withKeyHint adds to err, when it reports an encrypted key that has no
// passphrase, how to use the key.
func withKeyHint(err error) error {
	if errors.Is(err, errEncryptedKey) {
		return fmt.Errorf("%w; %s", err, encryptedKeyHint())
	}
	return err
}

// encryptedKeyHint says how to use an encrypted key that has no passphrase.
// With an agent, the key file holds no public key to ask the agent for, as
// in the legacy PEM format.
func encryptedKeyHint() string {
	if _, ok := envAgent(); ok {
		return "set passphrase, or set key to the .pub file of the key in ssh-agent"
	}
	return "set passphrase, or add the key to ssh-agent (SSH_AUTH_SOCK is not set)"
}

// defaultKeys offers the default key files, then the other keys ssh-agent
// holds. An encrypted key file without a passphrase that the agent does not
// hold is offered last. It fails when there is no key to offer.
func defaultKeys(ctx context.Context, auth ir.SSHAuth, prefix string) (hopAuth, error) {
	passphrase, err := credentialValue(ctx, prefix+"passphrase", auth.Passphrase, auth.PassphraseSecret)
	if err != nil {
		return nil, err
	}

	var files []ssh.Signer
	var problems []string
	for _, path := range defaultKeyPaths() {
		signer, err := fileSigner(ctx, path, passphrase)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: %v", path, err))
		default:
			files = append(files, signer)
		}
	}
	if len(files) == 0 && len(problems) == 0 {
		problems = append(problems, "no default key file (~/.ssh/"+strings.Join(defaultKeyFiles, ", ")+")")
	}

	sshAgent, ok := envAgent()
	if !ok {
		if len(files) == 0 {
			return nil, noKeyError(problems, "SSH_AUTH_SOCK is not set")
		}
		return staticAuth(ssh.PublicKeys(files...)), nil
	}
	// The agent is asked at each handshake, so a key added to it with
	// ssh-add after the client was made is offered too.
	return func(ctx context.Context) ssh.AuthMethod {
		return ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			held, err := sshAgent.keys(ctx)
			if err != nil && ctx.Err() != nil {
				// The agent did not answer before the handshake ended, so
				// no key can sign in on this connection.
				return nil, err
			}
			if signers := offeredKeys(ctx, files, held, sshAgent); len(signers) > 0 {
				return signers, nil
			}
			if err == nil {
				err = fmt.Errorf("ssh-agent at %s holds no keys", sshAgent.addr)
			}
			return nil, noKeyError(problems, err.Error())
		})
	}, nil
}

// offeredKeys returns the key files, then the other keys the agent holds,
// then the key files that sign through the agent but that it does not hold.
// Those go last since a failed signature ends authentication before the
// next key; one the server accepts fails with an error that says to add it.
func offeredKeys(ctx context.Context, files []ssh.Signer, held []ssh.PublicKey, sshAgent sshAgent) []ssh.Signer {
	heldKeys := make(map[string]bool, len(held))
	for _, pub := range held {
		heldKeys[string(pub.Marshal())] = true
	}
	offered := make(map[string]bool, len(files)+len(held))
	var signers []ssh.Signer
	offer := func(signer ssh.Signer) {
		key := string(signer.PublicKey().Marshal())
		if !offered[key] {
			offered[key] = true
			signers = append(signers, signer)
		}
	}
	var notHeld []ssh.Signer
	for _, signer := range files {
		if _, viaAgent := signer.(agentSigner); viaAgent && !heldKeys[string(signer.PublicKey().Marshal())] {
			notHeld = append(notHeld, signer)
			continue
		}
		offer(bindSigner(ctx, signer))
	}
	for _, pub := range held {
		offer(agentSigner{agent: sshAgent, pub: pub, ctx: ctx})
	}
	for _, signer := range notHeld {
		offer(bindSigner(ctx, signer))
	}
	return signers
}

// noKeyError reports why a hop without a key or a password has no key to
// offer, and how to give it one.
func noKeyError(problems []string, last string) error {
	reasons := append(slices.Clone(problems), last)
	return fmt.Errorf("no SSH key to offer: %s; set key or password, or add a key to ssh-agent", strings.Join(reasons, "; "))
}

// defaultKeyPaths returns the paths of the default key files.
func defaultKeyPaths() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	paths := make([]string, len(defaultKeyFiles))
	for i, name := range defaultKeyFiles {
		paths[i] = filepath.Join(home, ".ssh", name)
	}
	return paths
}

// keySigner loads the key of auth from its path or its secret. prefix names
// the hop in errors, which never include a secret value.
func keySigner(ctx context.Context, auth ir.SSHAuth, prefix string) (ssh.Signer, error) {
	passphrase, err := credentialValue(ctx, prefix+"passphrase", auth.Passphrase, auth.PassphraseSecret)
	if err != nil {
		return nil, err
	}

	if auth.KeySecret != "" {
		pem, err := secretValue(ctx, prefix+"key", auth.KeySecret)
		if err != nil {
			return nil, err
		}
		signer, err := cachedSigner(ctx, []byte(pem), passphrase)
		if err != nil {
			return nil, fmt.Errorf("%skey: secret %q: %w", prefix, auth.KeySecret, secretKeyError(err))
		}
		return signer, nil
	}

	resolvedPath, err := cmnvalue.ResolvePath(auth.Key)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve %skey path: %w", prefix, err)
	}
	signer, err := fileSigner(ctx, resolvedPath, passphrase)
	if err != nil {
		return nil, fmt.Errorf("failed to load SSH key from %s: %w", resolvedPath, err)
	}
	return signer, nil
}

// KeyFileSigner returns the signer of the SSH key in the file at path,
// unlocked with passphrase when it is encrypted. A public key file, and an
// encrypted key file without a passphrase, sign through the ssh-agent that
// the environment names, which must hold the private key. A request to the
// agent ends when ctx does.
func KeyFileSigner(ctx context.Context, path, passphrase string) (ssh.Signer, error) {
	signer, err := fileSigner(ctx, path, passphrase)
	if err != nil {
		return nil, withKeyHint(err)
	}
	return bindSigner(ctx, signer), nil
}

// fileSigner loads the key in the file at path.
func fileSigner(ctx context.Context, path, passphrase string) (ssh.Signer, error) {
	pem, err := fileutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	signer, err := cachedSigner(ctx, pem, passphrase)
	if s, ok := signer.(agentSigner); ok {
		// The cache is keyed by content, so the path is set on each copy.
		s.file = path
		return s, nil
	}
	return signer, err
}

// cachedSigner parses a key once per run (see WithSecretValues), or on every
// call outside a run.
func cachedSigner(ctx context.Context, pem []byte, passphrase string) (ssh.Signer, error) {
	if creds := credentialsFromContext(ctx); creds != nil {
		return creds.signers.signer(pem, passphrase, parseSigner)
	}
	return parseSigner(pem, passphrase)
}

// parseSigner parses a private key, unlocking it with the passphrase when it
// is encrypted. An encrypted key without a passphrase, and a public key, sign
// through ssh-agent, which must hold the private key.
func parseSigner(pem []byte, passphrase string) (ssh.Signer, error) {
	signer, err := ssh.ParsePrivateKey(pem)
	var missing *ssh.PassphraseMissingError
	switch {
	case err == nil:
		return signer, nil
	case errors.As(err, &missing) && passphrase != "":
		return ssh.ParsePrivateKeyWithPassphrase(pem, []byte(passphrase))
	case errors.As(err, &missing):
		// An OpenSSH key file holds its public key in the clear, which
		// names the key to ask the agent for.
		sshAgent, ok := envAgent()
		if !ok || missing.PublicKey == nil {
			return nil, errEncryptedKey
		}
		return agentSigner{agent: sshAgent, pub: missing.PublicKey, encrypted: true}, nil
	}
	pub, _, _, _, pubErr := ssh.ParseAuthorizedKey(pem)
	if pubErr != nil {
		return nil, err
	}
	sshAgent, ok := envAgent()
	if !ok {
		return nil, errPublicKey
	}
	return agentSigner{agent: sshAgent, pub: pub}, nil
}

// secretKeyError describes why a key read from a secret failed to parse
// without repeating any part of the value.
func secretKeyError(err error) error {
	switch {
	case errors.Is(err, errEncryptedKey), errors.Is(err, errPublicKey):
		return err
	case errors.Is(err, x509.IncorrectPasswordError):
		return errors.New("the passphrase does not unlock the key")
	default:
		return errors.New("the value is not a private key; check that its line breaks were kept")
	}
}
