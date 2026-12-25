// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/hashicorp/vault/api"
)

func init() {
	registerResolver("vault", func(_ []string) Resolver {
		return &vaultResolver{}
	})
}

// vaultRevokeTimeout bounds the end of a session, so that a server that hangs
// does not hold the run. The token then ends with its own lifetime.
const vaultRevokeTimeout = 10 * time.Second

// vaultConnectionOptions are the options that say how to reach and log in to
// Vault, which an identity says itself.
var vaultConnectionOptions = []string{"vault_address", "vault_token", "vault_ca_cert", "vault_client_cert", "vault_client_key"}

// vaultResolver fetches secrets from HashiCorp Vault.
// It supports both KV v1 and v2 engines and can use a convention-based
// approach where the last segment of the key is treated as the field name.
type vaultResolver struct {
	client vaultClient // For testing
	// clientFactory is used to create real clients in tests without contacting Vault.
	clientFactory func(vaultClientSettings) (vaultClient, error)
	mu            sync.Mutex

	// Caching real clients
	cachedClient   vaultClient
	cachedSettings vaultClientSettings
}

type vaultClientSettings struct {
	address    string
	token      string
	caCert     string
	clientCert string
	clientKey  string
}

// Name returns the provider identifier.
func (r *vaultResolver) Name() string {
	return "vault"
}

// Validate checks if the secret reference is valid for Vault.
func (r *vaultResolver) Validate(ref secretref.Ref) error {
	if strings.TrimSpace(ref.Key) == "" {
		return fmt.Errorf("key (vault secret path) is required")
	}
	return nil
}

// CheckCapability reports that the current Vault check implementation must
// read the secret to verify field-level access.
func (r *vaultResolver) CheckCapability(secretref.Ref) CheckCapability {
	return CheckCapabilityRequiresValueRead
}

// Resolve fetches the secret value from HashiCorp Vault.
func (r *vaultResolver) Resolve(ctx context.Context, ref secretref.Ref) (string, error) {
	client, err := r.getClient(ctx, ref)
	if err != nil {
		return "", err
	}

	vaultPath, _ := r.parseKey(ref)

	data, err := client.Read(ctx, vaultPath)
	if err != nil {
		return "", fmt.Errorf("vault read error: %w", err)
	}
	return r.selectValue(ref, data)
}

func (r *vaultResolver) resolveAs(ctx context.Context, token *identity.Token, ref secretref.Ref) (string, error) {
	for _, option := range vaultConnectionOptions {
		if ref.Options[option] != "" {
			return "", fmt.Errorf("option %q is for a secret without an identity; the identity has the server, or set options.identity to %q", option, secretref.IdentityNone)
		}
	}
	target := token.Target.Vault
	session, err := vaultauth.Login(ctx, vaultauth.Target{
		Address:   target.Address,
		Mount:     target.Mount,
		Role:      target.Role,
		Namespace: target.Namespace,
		CACert:    target.CACert,
	}, token.Value)
	if err != nil {
		return "", refusal(token, err)
	}
	defer func() {
		// A canceled run still ends its session.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vaultRevokeTimeout)
		defer cancel()
		if err := session.Revoke(ctx); err != nil {
			logger.Warn(ctx, "Failed to revoke the Vault token that read a secret", tag.Name(ref.Name), tag.Error(err))
		}
	}()

	vaultPath, _ := r.parseKey(ref)
	data, err := session.Read(ctx, vaultPath)
	if err != nil {
		return "", err
	}
	return r.selectValue(ref, data)
}

// selectValue returns the field that ref names of data, Vault's answer to the
// read of ref's path.
func (r *vaultResolver) selectValue(ref secretref.Ref, data map[string]any) (string, error) {
	vaultPath, field := r.parseKey(ref)
	if data == nil {
		msg := fmt.Sprintf("secret not found at path %q", vaultPath)
		if !strings.Contains(vaultPath, "/data/") {
			msg += " (Note: for KV v2 engines, path must include '/data/')"
		}
		return "", fmt.Errorf("%s", msg)
	}

	// Handle KV v2 engine response unwrapping
	if val, ok := data["data"]; ok {
		switch nestedData := val.(type) {
		case map[string]any:
			data = nestedData
		case nil:
			if _, hasMetadata := data["metadata"].(map[string]any); hasMetadata {
				return "", fmt.Errorf("secret not found at path %q (deleted or destroyed version)", vaultPath)
			}
		}
	}

	val, ok := data[field]
	if !ok {
		available := getKeys(data)
		return "", fmt.Errorf("field %q not found in vault secret %q (available fields: %s)", field, vaultPath, strings.Join(available, ", "))
	}

	slog.Debug("successfully resolved vault secret", "name", ref.Name, "path", vaultPath, "field", field)
	return fmt.Sprintf("%v", val), nil
}

// CheckAccessibility verifies the secret is accessible without fetching its value.
func (r *vaultResolver) CheckAccessibility(ctx context.Context, ref secretref.Ref) error {
	client, err := r.getClient(ctx, ref)
	if err != nil {
		return err
	}

	if _, err := client.LookupSelf(ctx); err != nil {
		return fmt.Errorf("vault token lookup failed: %w", err)
	}

	_, err = r.Resolve(ctx, ref)
	return err
}

func (r *vaultResolver) getClient(ctx context.Context, ref secretref.Ref) (vaultClient, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// 1. Prioritize client injected for testing
	if r.client != nil {
		return r.client, nil
	}

	settings := r.resolveClientSettings(ctx, ref)

	// 3. Check cache
	if r.cachedClient != nil && r.cachedSettings == settings {
		return r.cachedClient, nil
	}

	// 4. Create new client
	client, err := r.newClient(settings)
	if err != nil {
		return nil, err
	}

	r.cachedClient = client
	r.cachedSettings = settings

	return client, nil
}

func (r *vaultResolver) resolveClientSettings(ctx context.Context, ref secretref.Ref) vaultClientSettings {
	var settings vaultClientSettings
	cfg := config.GetConfig(ctx)
	if cfg.Secrets.Vault.Address != "" {
		settings.address = cfg.Secrets.Vault.Address
	}
	if cfg.Secrets.Vault.Token != "" {
		settings.token = cfg.Secrets.Vault.Token
	}
	if cfg.Secrets.Vault.CACert != "" {
		settings.caCert = cfg.Secrets.Vault.CACert
	}
	if cfg.Secrets.Vault.ClientCert != "" {
		settings.clientCert = cfg.Secrets.Vault.ClientCert
	}
	if cfg.Secrets.Vault.ClientKey != "" {
		settings.clientKey = cfg.Secrets.Vault.ClientKey
	}
	if addr := ref.Options["vault_address"]; addr != "" {
		settings.address = addr
	}
	if token := ref.Options["vault_token"]; token != "" {
		settings.token = token
	}
	if v := ref.Options["vault_ca_cert"]; v != "" {
		settings.caCert = v
	}
	if v := ref.Options["vault_client_cert"]; v != "" {
		settings.clientCert = v
	}
	if v := ref.Options["vault_client_key"]; v != "" {
		settings.clientKey = v
	}

	return settings
}

func (r *vaultResolver) newClient(settings vaultClientSettings) (vaultClient, error) {
	if r.clientFactory != nil {
		return r.clientFactory(settings)
	}

	// Unset settings keep the Vault client's own defaults, which read the
	// standard VAULT_* environment variables. An explicit address also
	// replaces VAULT_AGENT_ADDR, which the client would otherwise prefer.
	cfg := api.DefaultConfig()
	if settings.address != "" {
		cfg.Address = settings.address
		cfg.AgentAddress = ""
	}

	tlsConfig := &api.TLSConfig{
		CACert:     settings.caCert,
		ClientCert: settings.clientCert,
		ClientKey:  settings.clientKey,
	}
	if err := cfg.ConfigureTLS(tlsConfig); err != nil {
		return nil, fmt.Errorf("failed to configure vault TLS: %w", err)
	}

	client, err := api.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create vault client: %w", err)
	}

	if settings.token != "" {
		client.SetToken(settings.token)
	}

	return &realVaultClient{client: client}, nil
}

func (r *vaultResolver) parseKey(ref secretref.Ref) (string, string) {
	if f, ok := ref.Options["field"]; ok && f != "" {
		return ref.Key, f
	}

	key := strings.TrimSuffix(ref.Key, "/")
	if lastSlash := strings.LastIndex(key, "/"); lastSlash != -1 {
		return key[:lastSlash], key[lastSlash+1:]
	}

	return key, "value"
}

// vaultClient interface and implementations

type vaultClient interface {
	Read(ctx context.Context, path string) (map[string]any, error)
	LookupSelf(ctx context.Context) (map[string]any, error)
}

type realVaultClient struct {
	client *api.Client
}

func (c *realVaultClient) Read(ctx context.Context, path string) (map[string]any, error) {
	secret, err := c.client.Logical().ReadWithContext(ctx, path)
	if err != nil {
		return nil, err
	}
	if secret == nil {
		return nil, nil
	}
	return secret.Data, nil
}

func (c *realVaultClient) LookupSelf(ctx context.Context) (map[string]any, error) {
	secret, err := c.client.Auth().Token().LookupSelfWithContext(ctx)
	if err != nil {
		return nil, err
	}
	if secret == nil {
		return nil, nil
	}
	return secret.Data, nil
}

func getKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
