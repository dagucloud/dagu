// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvResolver_Name(t *testing.T) {
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)
	assert.Equal(t, "env", resolver.Name())
}

func TestEnvResolver_Validate(t *testing.T) {
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Run("ValidReference", func(t *testing.T) {
		ref := secretref.Ref{
			Name:     "DB_PASSWORD",
			Provider: "env",
			Key:      "DATABASE_PASSWORD",
		}
		err := resolver.Validate(ref)
		require.NoError(t, err)
	})

	t.Run("EmptyKey", func(t *testing.T) {
		ref := secretref.Ref{
			Name:     "SECRET",
			Provider: "env",
			Key:      "",
		}
		err := resolver.Validate(ref)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "key")
		assert.Contains(t, err.Error(), "required")
	})
}

func TestEnvResolver_Resolve(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Run("ExistingVariable", func(t *testing.T) {
		t.Setenv("TEST_SECRET_VAR", "secret_value")

		ref := secretref.Ref{
			Name:     "DB_PASSWORD",
			Provider: "env",
			Key:      "TEST_SECRET_VAR",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "secret_value", value)
	})

	t.Run("NonExistentVariable", func(t *testing.T) {
		ref := secretref.Ref{
			Name:     "MISSING_SECRET",
			Provider: "env",
			Key:      "NONEXISTENT_VAR_12345",
		}

		_, err := resolver.Resolve(ctx, ref)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "NONEXISTENT_VAR_12345")
		assert.Contains(t, err.Error(), "not set")
	})

	t.Run("EmptyButExistingVariable", func(t *testing.T) {
		t.Setenv("EMPTY_VAR", "")

		ref := secretref.Ref{
			Name:     "EMPTY_SECRET",
			Provider: "env",
			Key:      "EMPTY_VAR",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "", value)
	})

	t.Run("VariableWithWhitespace", func(t *testing.T) {
		t.Setenv("WHITESPACE_VAR", "  value with spaces  ")

		ref := secretref.Ref{
			Name:     "WHITESPACE_SECRET",
			Provider: "env",
			Key:      "WHITESPACE_VAR",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "  value with spaces  ", value, "should NOT trim whitespace")
	})

	t.Run("MultilineVariable", func(t *testing.T) {
		multilineValue := "line1\nline2\nline3"
		t.Setenv("MULTILINE_VAR", multilineValue)

		ref := secretref.Ref{
			Name:     "MULTILINE_SECRET",
			Provider: "env",
			Key:      "MULTILINE_VAR",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, multilineValue, value)
	})

	t.Run("SpecialCharactersInValue", func(t *testing.T) {
		specialValue := "p@ssw0rd!#$%^&*()"
		t.Setenv("SPECIAL_VAR", specialValue)

		ref := secretref.Ref{
			Name:     "SPECIAL_SECRET",
			Provider: "env",
			Key:      "SPECIAL_VAR",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, specialValue, value)
	})
}

func TestEnvResolver_CheckAccessibility(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Run("AccessibleVariable", func(t *testing.T) {
		t.Setenv("ACCESSIBLE_VAR", "value")

		ref := secretref.Ref{
			Name:     "SECRET",
			Provider: "env",
			Key:      "ACCESSIBLE_VAR",
		}

		err := resolver.CheckAccessibility(ctx, ref)
		require.NoError(t, err)
	})

	t.Run("InaccessibleVariable", func(t *testing.T) {
		ref := secretref.Ref{
			Name:     "MISSING",
			Provider: "env",
			Key:      "INACCESSIBLE_VAR_98765",
		}

		err := resolver.CheckAccessibility(ctx, ref)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "INACCESSIBLE_VAR_98765")
		assert.Contains(t, err.Error(), "not set")
	})

	t.Run("EmptyVariableIsAccessible", func(t *testing.T) {
		t.Setenv("EMPTY_BUT_SET", "")

		ref := secretref.Ref{
			Name:     "EMPTY",
			Provider: "env",
			Key:      "EMPTY_BUT_SET",
		}

		err := resolver.CheckAccessibility(ctx, ref)
		require.NoError(t, err, "empty variables should be considered accessible")
	})
}

func TestEnvResolver_PresolvedPrefix(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Run("ResolveFromPresolved", func(t *testing.T) {
		// The original var is NOT set, only the presolved transport var
		t.Setenv("_DAGU_PRESOLVED_SECRET_SMTP_PASS", "from-parent")

		ref := secretref.Ref{
			Name:     "SMTP_PASSWORD",
			Provider: "env",
			Key:      "SMTP_PASS",
		}

		value, err := resolver.Resolve(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, "from-parent", value)
	})

	t.Run("CheckAccessibilityFromPresolved", func(t *testing.T) {
		t.Setenv("_DAGU_PRESOLVED_SECRET_CHECK_VAR", "val")

		ref := secretref.Ref{
			Name:     "SECRET",
			Provider: "env",
			Key:      "CHECK_VAR",
		}

		err := resolver.CheckAccessibility(ctx, ref)
		require.NoError(t, err)
	})

	t.Run("ScopeWinsOverPresolved", func(t *testing.T) {
		// If the scope has the value, it should take precedence
		t.Setenv("_DAGU_PRESOLVED_SECRET_MY_KEY", "presolved-value")

		scope := cmnvalue.NewEnvScope(nil, false).WithEntry("MY_KEY", "scope-value", cmnvalue.EnvSourceDAGEnv)
		scopeCtx := cmnvalue.WithEnvScope(ctx, scope)

		ref := secretref.Ref{
			Name:     "SECRET",
			Provider: "env",
			Key:      "MY_KEY",
		}

		value, err := resolver.Resolve(scopeCtx, ref)
		require.NoError(t, err)
		assert.Equal(t, "scope-value", value)
	})
}

// A DAG names the key, and no field of a DAG may read a credential that Dagu
// has in its own environment, nor a variable that Dagu passes to itself. A
// value that the DAG gives such a name is its own, and stays readable.
func TestEnvResolver_CredentialsOfDagu(t *testing.T) {
	ctx := context.Background()
	resolver := NewRegistry("/tmp").Get("env")
	require.NotNil(t, resolver)

	for _, tt := range []struct {
		name, key, variable, reason string
	}{
		{"SecretStoreKey", "DAGU_ENCRYPTION_KEY", "DAGU_ENCRYPTION_KEY", "credential of Dagu"},
		{"Setting", "DAGU_PEER_TOKEN", "DAGU_PEER_TOKEN", "credential of Dagu"},
		{"PresolvedByParent", "DAGU_PEER_TOKEN", PresolvedEnvPrefix + "DAGU_PEER_TOKEN", "credential of Dagu"},
		{"InternalVariable", "_DAGU_INTERNAL_OPENCODE_PASSWORD", "_DAGU_INTERNAL_OPENCODE_PASSWORD", "not set"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.variable, "server-credential")
			ref := secretref.Ref{Name: "STOLEN", Provider: "env", Key: tt.key}

			value, err := resolver.Resolve(ctx, ref)
			assert.Empty(t, value)
			for _, err := range []error{err, resolver.CheckAccessibility(ctx, ref)} {
				require.ErrorContains(t, err, tt.key)
				assert.ErrorContains(t, err, tt.reason)
				assert.NotContains(t, err.Error(), "server-credential")
			}
		})
	}

	t.Run("OwnValueOfTheDAG", func(t *testing.T) {
		t.Setenv("DAGU_PEER_TOKEN", "server-credential")
		scope := cmnvalue.NewEnvScope(nil, true).WithEntry("DAGU_PEER_TOKEN", "own-value", cmnvalue.EnvSourceDAGEnv)

		value, err := resolver.Resolve(cmnvalue.WithEnvScope(ctx, scope), secretref.Ref{Name: "OWN", Provider: "env", Key: "DAGU_PEER_TOKEN"})
		require.NoError(t, err)
		assert.Equal(t, "own-value", value)
	})
}

func TestEnvResolver_OptionsIgnored(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Setenv("TEST_VAR", "value")

	// Options should be ignored by env resolver
	ref := secretref.Ref{
		Name:     "SECRET",
		Provider: "env",
		Key:      "TEST_VAR",
		Options: map[string]string{
			"trim":    "true",
			"custom":  "option",
			"unknown": "value",
		},
	}

	value, err := resolver.Resolve(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, "value", value, "options should not affect env resolver")
}

func TestEnvResolver_ConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry("/tmp")
	resolver := registry.Get("env")
	require.NotNil(t, resolver)

	t.Setenv("CONCURRENT_VAR", "concurrent_value")

	ref := secretref.Ref{
		Name:     "CONCURRENT",
		Provider: "env",
		Key:      "CONCURRENT_VAR",
	}

	// Run multiple goroutines concurrently
	const numGoroutines = 100
	done := make(chan bool, numGoroutines)
	errors := make(chan error, numGoroutines)

	for range numGoroutines {
		go func() {
			value, err := resolver.Resolve(ctx, ref)
			if err != nil {
				errors <- err
			} else if value != "concurrent_value" {
				errors <- assert.AnError
			}
			done <- true
		}()
	}

	// Wait for all goroutines
	for range numGoroutines {
		<-done
	}

	close(errors)
	for err := range errors {
		t.Errorf("Concurrent access error: %v", err)
	}
}
