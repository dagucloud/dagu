// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type Client struct {
	hostPort string
	// cfg holds no auth methods: each handshake binds auth to its context.
	cfg  *ssh.ClientConfig
	auth hopAuth
	// hostKey chooses the host key algorithms each handshake offers.
	hostKey    hostKeyPolicy
	Shell      string   // Shell for remote command execution
	ShellArgs  []string // Shell arguments for remote command execution
	bastionCfg *bastionClientConfig
}

// bastionClientConfig holds bastion connection configuration
type bastionClientConfig struct {
	hostPort string
	cfg      *ssh.ClientConfig
	auth     hopAuth
	hostKey  hostKeyPolicy
}

// NewClient creates a client for cfg. Credentials given as secret refs are
// read from the values resolved at run start (see WithSecretValues).
func NewClient(ctx context.Context, cfg *Config) (*Client, error) {
	auth, err := newHopAuth(ctx, cfg.SSHAuth, "")
	if err != nil {
		return nil, err
	}

	hostKey, err := targetHostKeyPolicy(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to setup host key verification: %w", err)
	}

	timeout := defaultIfZero(cfg.Timeout, DefaultTimeout)
	port := defaultIfEmpty(cfg.Port, "22")

	var bastionCfg *bastionClientConfig
	if cfg.Bastion != nil {
		bastionHostKey, err := bastionHostKeyPolicy(ctx, cfg, hostKey)
		if err != nil {
			return nil, fmt.Errorf("failed to setup bastion host key verification: %w", err)
		}
		bastionCfg, err = newBastionClientConfig(ctx, cfg.Bastion, timeout, bastionHostKey)
		if err != nil {
			return nil, fmt.Errorf("failed to setup bastion client: %w", err)
		}
	}

	return &Client{
		hostPort: net.JoinHostPort(cfg.Host, port),
		cfg: &ssh.ClientConfig{
			User:            cfg.User,
			HostKeyCallback: hostKey.callback,
			Timeout:         timeout,
		},
		auth:       auth,
		hostKey:    hostKey,
		Shell:      cfg.Shell,
		ShellArgs:  slices.Clone(cfg.ShellArgs),
		bastionCfg: bastionCfg,
	}, nil
}

// defaultIfZero returns val if non-zero, otherwise returns defaultVal.
func defaultIfZero(val, defaultVal time.Duration) time.Duration {
	if val == 0 {
		return defaultVal
	}
	return val
}

// defaultIfEmpty returns val if non-empty and not "0", otherwise returns defaultVal.
func defaultIfEmpty(val, defaultVal string) string {
	if val == "" || val == "0" {
		return defaultVal
	}
	return val
}

func (c *Client) NewSession(ctx context.Context) (*ssh.Client, *ssh.Session, error) {
	conn, err := c.Dial(ctx)
	if err != nil {
		return nil, nil, err
	}

	session, err := conn.NewSession()
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		return nil, nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = session.Close()
		_ = conn.Close()
		return nil, nil, ctxErr
	}

	return conn, session, nil
}

// Dial connects to the server, through the bastion when there is one.
func (c *Client) Dial(ctx context.Context) (*ssh.Client, error) {
	if c.bastionCfg != nil {
		return c.dialViaBastion(ctx)
	}
	return c.hostKey.handshake(ctx, withAuth(ctx, c.cfg, c.auth), func(cfg *ssh.ClientConfig) (*ssh.Client, error) {
		return dialContext(ctx, c.hostPort, cfg)
	})
}

// withAuth returns cfg with auth bound to ctx, so a request to ssh-agent
// ends when the handshake that makes it does.
func withAuth(ctx context.Context, cfg *ssh.ClientConfig, auth hopAuth) *ssh.ClientConfig {
	bound := *cfg
	bound.Auth = []ssh.AuthMethod{auth(ctx)}
	return &bound
}

// dialViaBastion establishes an SSH connection through a bastion/jump host.
func (c *Client) dialViaBastion(ctx context.Context) (*ssh.Client, error) {
	// Connect to bastion host first
	bastionConn, err := c.bastionCfg.hostKey.handshake(ctx, withAuth(ctx, c.bastionCfg.cfg, c.bastionCfg.auth), func(cfg *ssh.ClientConfig) (*ssh.Client, error) {
		return dialContext(ctx, c.bastionCfg.hostPort, cfg)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to bastion host: %w", err)
	}

	client, err := c.hostKey.handshake(ctx, withAuth(ctx, c.cfg, c.auth), func(cfg *ssh.ClientConfig) (*ssh.Client, error) {
		return c.dialThroughBastion(bastionConn, cfg)
	})
	if err != nil {
		_ = bastionConn.Close()
		return nil, handshakeError(ctx, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = client.Close()
		return nil, ctxErr
	}
	return client, nil
}

// dialThroughBastion connects to the target through bastionConn, and leaves
// bastionConn open when it fails.
func (c *Client) dialThroughBastion(bastionConn *ssh.Client, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	// Create a tunnel through bastion to the target host
	targetConn, err := bastionConn.Dial("tcp", c.hostPort)
	if err != nil {
		return nil, fmt.Errorf("failed to dial target through bastion: %w", err)
	}

	// Perform SSH handshake over the tunnel
	ncc, chans, reqs, err := ssh.NewClientConn(targetConn, c.hostPort, cfg)
	if err != nil {
		_ = targetConn.Close()
		return nil, fmt.Errorf("failed to establish SSH connection through bastion: %w", err)
	}

	// Wrap the connection to ensure bastion is closed when target is closed
	wrappedConn := &bastionWrappedConn{
		Conn:    ncc,
		bastion: bastionConn,
	}
	return ssh.NewClient(wrappedConn, chans, reqs), nil
}

func dialContext(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	dialer := net.Dialer{Timeout: cfg.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}

	contextConn := newContextConn(ctx, conn)
	ncc, chans, reqs, err := ssh.NewClientConn(contextConn, addr, cfg)
	if err != nil {
		_ = contextConn.Close()
		return nil, handshakeError(ctx, err)
	}

	client := ssh.NewClient(ncc, chans, reqs)
	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = client.Close()
		return nil, ctxErr
	}
	return client, nil
}

// handshakeError returns err, or the error that ended ctx when it ended
// during the handshake. An err that wraps it, such as one that names the
// ssh-agent the handshake waited on, is kept.
func handshakeError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return ctxErr
	}
	return err
}

type contextConn struct {
	net.Conn
	stop     func() bool
	closeErr error
	close    sync.Once
}

func newContextConn(ctx context.Context, conn net.Conn) *contextConn {
	ret := &contextConn{Conn: conn}
	ret.stop = context.AfterFunc(ctx, ret.closeConn)
	return ret
}

func (c *contextConn) Close() error {
	c.stop()
	c.closeConn()
	return c.closeErr
}

func (c *contextConn) closeConn() {
	c.close.Do(func() {
		c.closeErr = c.Conn.Close()
	})
}

// bastionWrappedConn wraps an SSH client connection and ensures the bastion
// connection is closed when the target connection is closed.
type bastionWrappedConn struct {
	ssh.Conn
	bastion *ssh.Client
}

// Close closes both the target connection and the bastion connection.
func (c *bastionWrappedConn) Close() error {
	targetErr := c.Conn.Close()
	bastionErr := c.bastion.Close()
	return errors.Join(targetErr, bastionErr)
}

// targetHostKeyPolicy checks the target's key against its node's keys, or
// else against the known hosts file.
func targetHostKeyPolicy(ctx context.Context, cfg *Config) (hostKeyPolicy, error) {
	if cfg.NodeHostKey != nil {
		return cfg.NodeHostKey.policy(ctx, hopNode)
	}
	callback, err := getHostKeyCallback(cfg.StrictHostKey, cfg.KnownHostFile)
	if err != nil {
		return hostKeyPolicy{}, err
	}
	return hostKeyPolicy{callback: callback}, nil
}

// bastionHostKeyPolicy checks the bastion's key against its own node's keys.
// A bastion that is not a node checks its key as the target does.
func bastionHostKeyPolicy(ctx context.Context, cfg *Config, target hostKeyPolicy) (hostKeyPolicy, error) {
	switch {
	case cfg.Bastion.NodeHostKey != nil:
		return cfg.Bastion.NodeHostKey.policy(ctx, hopBastion)
	case cfg.NodeHostKey != nil:
		return hostKeyPolicy{}, fmt.Errorf("the bastion of node %q names no node to check its host key against", cfg.NodeHostKey.Node)
	default:
		return target, nil
	}
}

// newBastionClientConfig creates the bastion client configuration.
func newBastionClientConfig(ctx context.Context, bastion *BastionConfig, timeout time.Duration, hostKey hostKeyPolicy) (*bastionClientConfig, error) {
	auth, err := newHopAuth(ctx, bastion.SSHAuth, "bastion.")
	if err != nil {
		return nil, err
	}

	return &bastionClientConfig{
		hostPort: net.JoinHostPort(bastion.Host, defaultIfEmpty(bastion.Port, "22")),
		cfg: &ssh.ClientConfig{
			User:            bastion.User,
			HostKeyCallback: hostKey.callback,
			Timeout:         timeout,
		},
		auth:    auth,
		hostKey: hostKey,
	}, nil
}

// getHostKeyCallback returns the appropriate host key callback based on configuration
func getHostKeyCallback(strictHostKey bool, knownHostFile string) (ssh.HostKeyCallback, error) {
	if !strictHostKey {
		// User explicitly opted out of host key checking
		return ssh.InsecureIgnoreHostKey(), nil // nolint: gosec
	}

	// Default to ~/.ssh/known_hosts if not specified
	if knownHostFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("failed to get user home directory: %w", err)
		}
		knownHostFile = filepath.Join(home, ".ssh", "known_hosts")
	}

	// Expand path if it starts with ~
	knownHostFile, err := fileutil.ResolvePath(knownHostFile)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve known_hosts path: %w", err)
	}

	return knownhosts.New(knownHostFile)
}
