// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// sshAgent is the ssh-agent the environment of the Dagu process names. Each
// listing and each signature opens a connection of its own, so a client holds
// none between handshakes and concurrent handshakes share nothing.
type sshAgent struct {
	addr string
}

// envAgent returns the ssh-agent that SSH_AUTH_SOCK names. On Windows it
// falls back to the OpenSSH agent service. ok is false when there is none.
func envAgent() (sshAgent, bool) {
	addr := agentAddress()
	return sshAgent{addr: addr}, addr != ""
}

// keys returns the public keys the agent holds.
func (a sshAgent) keys(ctx context.Context) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	err := a.with(ctx, func(client agent.ExtendedAgent) error {
		held, err := client.List()
		for _, key := range held {
			keys = append(keys, key)
		}
		return err
	})
	return keys, err
}

// with calls fn with a client over a new connection to the agent. The
// connection closes when ctx ends, which ends a request the agent never
// answers, such as one waiting for a person to approve it.
func (a sshAgent) with(ctx context.Context, fn func(agent.ExtendedAgent) error) error {
	conn, err := dialAgent(ctx, a.addr)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("ssh-agent at %s: %w", a.addr, err)
	}
	contextConn := newContextConn(ctx, conn)
	defer func() { _ = contextConn.Close() }()
	if err := fn(agent.NewClient(contextConn)); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("ssh-agent at %s: %w", a.addr, err)
	}
	return nil
}

// agentSigner signs with a private key that ssh-agent holds, so Dagu never
// reads that key.
type agentSigner struct {
	agent sshAgent
	pub   ssh.PublicKey
	// encrypted marks the key of an encrypted key file that has no
	// passphrase, which Dagu could have decrypted with one.
	encrypted bool
	// file is the key file the key was read from, if any.
	file string
	// ctx is the context of the handshake the signer signs for. A parsed
	// key is cached across handshakes without one, and bindSigner sets it
	// for each handshake, since ssh.Signer takes no context.
	ctx context.Context
}

// bindSigner returns signer bound to the handshake whose context is ctx,
// when ssh-agent signs for it.
func bindSigner(ctx context.Context, signer ssh.Signer) ssh.Signer {
	if s, ok := signer.(agentSigner); ok {
		s.ctx = ctx
		return s
	}
	return signer
}

var _ ssh.AlgorithmSigner = agentSigner{}

func (s agentSigner) PublicKey() ssh.PublicKey {
	return s.pub
}

func (s agentSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	return s.SignWithAlgorithm(rand, data, "")
}

// SignWithAlgorithm asks the agent to sign. It fails when the agent does not
// hold the key, such as after ssh-add -d or once the key's lifetime ends.
func (s agentSigner) SignWithAlgorithm(rand io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	sig, err := s.sign(rand, data, algorithm)
	if err != nil && s.encrypted && s.ctx.Err() == nil {
		err = fmt.Errorf("%w; %w", errEncryptedKey, err)
		if s.file != "" {
			err = fmt.Errorf("%s: %w", s.file, err)
		}
	}
	return sig, err
}

func (s agentSigner) sign(rand io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	var sig *ssh.Signature
	held := false
	err := s.agent.with(s.ctx, func(client agent.ExtendedAgent) error {
		signers, err := client.Signers()
		if err != nil {
			return err
		}
		want := s.pub.Marshal()
		for _, signer := range signers {
			if bytes.Equal(signer.PublicKey().Marshal(), want) {
				held = true
				// The agent package's signers are AlgorithmSigners, which
				// lets an RSA key sign with SHA-2.
				sig, err = signer.(ssh.AlgorithmSigner).SignWithAlgorithm(rand, data, algorithm)
				return err
			}
		}
		return nil
	})
	if err == nil && !held {
		err = fmt.Errorf("ssh-agent at %s does not hold the key %s; add it with ssh-add", s.agent.addr, ssh.FingerprintSHA256(s.pub))
	}
	return sig, err
}
