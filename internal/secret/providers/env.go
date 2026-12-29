// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"fmt"
	"os"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
)

// PresolvedEnvPrefix is the env var prefix used to transport pre-resolved
// env-provider secret values from the parent process to the subprocess.
// When present, _DAGU_PRESOLVED_SECRET_<KEY>=<value> lets the subprocess
// resolve env secrets without requiring the original source variable.
const PresolvedEnvPrefix = "_DAGU_PRESOLVED_SECRET_"

func init() {
	registerResolver("env", func(_ []string) Resolver {
		return &envResolver{}
	})
}

// envResolver reads secrets from environment variables.
// This provider is suitable for:
//   - Local development
//   - CI/CD environments where secrets are injected at runtime
//   - Testing
type envResolver struct{}

// Name returns the provider identifier.
func (r *envResolver) Name() string {
	return "env"
}

// Validate checks if the secret reference is valid for environment variables.
func (r *envResolver) Validate(ref secretref.Ref) error {
	if ref.Key == "" {
		return fmt.Errorf("key (environment variable name) is required")
	}
	return nil
}

// CheckCapability reports that environment lookup can check existence without
// returning the value to callers.
func (r *envResolver) CheckCapability(secretref.Ref) CheckCapability {
	return CheckCapabilityNoFetch
}

// Resolve fetches the secret value from the environment.
// It first checks the context-provided EnvScope (for DAG-level env vars),
// then falls back to the global OS environment, except for the credentials of
// Dagu and its internal variables.
func (r *envResolver) Resolve(ctx context.Context, ref secretref.Ref) (string, error) {
	// First check context-provided env vars (DAG env: field, .env files)
	if scope := cmnvalue.GetEnvScope(ctx); scope != nil {
		if value, exists := scope.Get(ref.Key); exists {
			return value, nil
		}
	}

	// The DAG chose the key, and no field of a DAG reads a credential of Dagu.
	if config.IsCredentialEnv(ref.Key) {
		return "", fmt.Errorf("environment variable %q is a credential of Dagu, which no DAG can read", ref.Key)
	}

	// Check for value pre-resolved by parent process.
	if value, exists := os.LookupEnv(PresolvedEnvPrefix + ref.Key); exists {
		return value, nil
	}

	// Fall back to global OS environment
	value, exists := cmnvalue.LookupProcessEnv(ref.Key)
	if !exists {
		return "", fmt.Errorf("environment variable %q is not set", ref.Key)
	}
	return value, nil
}

// CheckAccessibility verifies that Resolve finds the environment variable,
// without returning its value.
func (r *envResolver) CheckAccessibility(ctx context.Context, ref secretref.Ref) error {
	_, err := r.Resolve(ctx, ref)
	return err
}
