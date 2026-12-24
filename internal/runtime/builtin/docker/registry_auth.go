// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	specs "github.com/opencontainers/image-spec/specs-go/v1"
)

// RegistryAuthManager handles authentication for container registries
type RegistryAuthManager struct {
	auths map[string]*ir.AuthConfig
}

// NewRegistryAuthManager creates a new registry authentication manager
func NewRegistryAuthManager(auths map[string]*ir.AuthConfig) *RegistryAuthManager {
	return &RegistryAuthManager{
		auths: auths,
	}
}

// GetPullOptions returns ImagePullOptions with authentication for the given image.
func (r *RegistryAuthManager) GetPullOptions(imageName string, platform specs.Platform) (client.ImagePullOptions, error) {
	opts := client.ImagePullOptions{}
	if platform.OS != "" {
		opts.Platforms = []specs.Platform{platform}
	}

	authHeader, err := r.GetAuthHeader(imageName)
	if err != nil {
		return opts, fmt.Errorf("failed to get auth header: %w", err)
	}

	if authHeader != "" {
		opts.RegistryAuth = authHeader
	}

	return opts, nil
}

// GetAuthHeader returns the X-Registry-Auth header value for the given image
func (r *RegistryAuthManager) GetAuthHeader(imageName string) (string, error) {
	authConfig, err := r.ResolveAuth(imageName)
	if err != nil || authConfig == nil {
		return "", err
	}
	return authconfig.Encode(*authConfig)
}

// ResolveAuth returns the login for the registry of the given image: the
// DAG's entry for it, or else the DOCKER_AUTH_CONFIG entry of the process.
// It returns nil when neither has one.
func (r *RegistryAuthManager) ResolveAuth(imageName string) (*registry.AuthConfig, error) {
	authConfig, err := r.getAuthConfig(imageName)
	if err != nil || authConfig != nil {
		return authConfig, err
	}

	dockerAuthConfig := os.Getenv("DOCKER_AUTH_CONFIG")
	if dockerAuthConfig == "" {
		return nil, nil
	}
	authConfig, err = getAuthFromDockerConfig(dockerAuthConfig, imageName)
	if err != nil {
		return nil, fmt.Errorf("failed to parse DOCKER_AUTH_CONFIG: %w", err)
	}
	return authConfig, nil
}

// getAuthConfig returns the authentication config for the given image
func (r *RegistryAuthManager) getAuthConfig(imageName string) (*registry.AuthConfig, error) {
	if len(r.auths) == 0 {
		return nil, nil
	}

	// Check if we have a special _json entry (entire DOCKER_AUTH_CONFIG as JSON)
	if jsonAuth, ok := r.auths["_json"]; ok && jsonAuth.Auth != "" {
		return getAuthFromDockerConfig(jsonAuth.Auth, imageName)
	}

	// Extract registry from image name
	registryHost := extractRegistry(imageName)

	// Look for exact match
	if authCfg, ok := r.auths[registryHost]; ok {
		return convertToDockerAuth(authCfg, registryHost)
	}

	// Fall back to normalized keys so aliases such as
	// "https://index.docker.io/v1/" resolve to the same registry.
	return resolveAuthMatch(registryHost, r.auths, func(authCfg *ir.AuthConfig) (*registry.AuthConfig, error) {
		return convertToDockerAuth(authCfg, registryHost)
	})
}

// resolveAuthMatch returns the auth config for registryHost among the auths
// keys that match it in normalized form. Several keys can alias the same
// registry (for example "index.docker.io" and "https://index.docker.io/v1/"),
// so matches are visited in sorted key order: identical credentials collapse
// into a single result, while matches carrying different credentials are a
// configuration error rather than a nondeterministic pick from map
// iteration. convert maps an auths entry to its docker auth representation.
func resolveAuthMatch[V any](registryHost string, auths map[string]V, convert func(V) (*registry.AuthConfig, error)) (*registry.AuthConfig, error) {
	matching := make([]string, 0, len(auths))
	for key := range auths {
		if matchRegistryKey(key, registryHost) {
			matching = append(matching, key)
		}
	}
	slices.Sort(matching)

	var result *registry.AuthConfig
	var resultKey string
	for _, key := range matching {
		auth, err := convert(auths[key])
		if err != nil {
			return nil, err
		}
		if auth == nil {
			continue
		}
		if result == nil {
			result, resultKey = auth, key
			continue
		}
		if *auth != *result {
			return nil, fmt.Errorf("conflicting auth entries for registry %q: %q and %q provide different credentials", registryHost, resultKey, key)
		}
	}
	return result, nil
}

// convertToDockerAuth converts our AuthConfig to Docker's registry.AuthConfig
func convertToDockerAuth(auth *ir.AuthConfig, serverAddress string) (*registry.AuthConfig, error) {
	if auth == nil {
		return nil, nil
	}

	// Check if this is a JSON string
	if auth.Auth != "" && strings.HasPrefix(strings.TrimSpace(auth.Auth), "{") {
		var dockerAuth registry.AuthConfig
		if err := json.Unmarshal([]byte(auth.Auth), &dockerAuth); err != nil {
			// Not JSON, treat as base64 encoded username:password
			dockerAuth.Auth = auth.Auth
			dockerAuth.ServerAddress = serverAddress
			return &dockerAuth, nil
		}
		dockerAuth.ServerAddress = serverAddress
		return &dockerAuth, nil
	}

	dockerAuth := &registry.AuthConfig{
		ServerAddress: serverAddress,
	}

	// If we have username/password, use them
	if auth.Username != "" && auth.Password != "" {
		dockerAuth.Username = auth.Username
		dockerAuth.Password = auth.Password
	} else if auth.Auth != "" {
		// Use pre-encoded auth string
		dockerAuth.Auth = auth.Auth
	}

	return dockerAuth, nil
}

// getAuthFromDockerConfig parses DOCKER_AUTH_CONFIG format and returns auth for the image
func getAuthFromDockerConfig(configJSON string, imageName string) (*registry.AuthConfig, error) {
	var config struct {
		Auths map[string]registry.AuthConfig `json:"auths"`
	}

	if err := json.Unmarshal([]byte(configJSON), &config); err != nil {
		return nil, fmt.Errorf("invalid DOCKER_AUTH_CONFIG format: %w", err)
	}

	registryHost := extractRegistry(imageName)

	// Look for exact match
	if auth, ok := config.Auths[registryHost]; ok {
		auth.ServerAddress = registryHost
		return &auth, nil
	}

	// Try with https:// prefix
	if auth, ok := config.Auths["https://"+registryHost]; ok {
		auth.ServerAddress = registryHost
		return &auth, nil
	}

	// Fall back to normalized keys. This covers legacy Docker Hub keys such
	// as "https://index.docker.io/v1/" and port-stripped matches without
	// mangling bracketed IPv6 hosts like "[::1]:5000".
	return resolveAuthMatch(registryHost, config.Auths, func(auth registry.AuthConfig) (*registry.AuthConfig, error) {
		auth.ServerAddress = registryHost
		return &auth, nil
	})
}

// matchRegistryKey reports whether a docker config auths key refers to
// registryHost. Keys are compared in normalized form and also against the
// registry host with its port removed.
func matchRegistryKey(key, registryHost string) bool {
	normalizedKey := normalizeRegistryHost(key)
	if normalizedKey == normalizeRegistryHost(registryHost) {
		return true
	}
	if hostOnly := registryHostWithoutPort(registryHost); hostOnly != registryHost {
		return normalizedKey == hostOnly
	}
	return false
}

// normalizeRegistryHost normalizes a registry host or auths key for
// comparison: it drops any URL scheme and path, unwraps a bare bracketed
// IPv6 literal, and maps the Docker Hub index host to "docker.io".
func normalizeRegistryHost(host string) string {
	host = strings.TrimSpace(host)
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "index.docker.io" {
		return "docker.io"
	}
	return host
}

// registryHostWithoutPort returns registryHost without its port. It handles
// bracketed IPv6 literals and returns the host unchanged when no port is
// present.
func registryHostWithoutPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
}

// extractRegistry extracts the registry hostname from an image name
func extractRegistry(imageName string) string {
	// Remove digest if present
	if idx := strings.Index(imageName, "@"); idx != -1 {
		imageName = imageName[:idx]
	}

	// Split by slash to get potential registry
	parts := strings.Split(imageName, "/")

	if len(parts) == 1 {
		// No slash means Docker Hub official image (e.g., "ubuntu")
		return "docker.io"
	}

	// Check if first part looks like a registry
	firstPart := parts[0]

	// Registry if: contains dot (domain), contains colon (port), or is localhost
	if strings.Contains(firstPart, ".") || strings.Contains(firstPart, ":") || firstPart == "localhost" {
		return firstPart
	}

	// Otherwise it's Docker Hub (e.g., "user/image")
	return "docker.io"
}

// EncodeBasicAuth encodes username and password as base64(username:password)
func EncodeBasicAuth(username, password string) string {
	auth := username + ":" + password
	return base64.StdEncoding.EncodeToString([]byte(auth))
}
