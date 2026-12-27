// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// A login that names a secret itself adds the ref to the credentials of the
// run, and no secret that a step could get.
func TestRegistryAuthSecret(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
registry_auths:
  ghcr.io:
    username: puller
    password: {secret: ci/ghcr}
  registry.example.com:
    auth: {secret: ci/example}
steps:
  - run: "true"
`))
	require.NoError(t, err)
	assert.Equal(t, map[string]*ir.AuthConfig{
		"ghcr.io":              {Username: "puller", PasswordSecret: "ci/ghcr"},
		"registry.example.com": {AuthSecret: "ci/example"},
	}, dag.RegistryAuths)
	assert.Equal(t, []secretref.Ref{
		{Name: "registry_auths.ghcr.io.password", Ref: "ci/ghcr"},
		{Name: "registry_auths.registry.example.com.auth", Ref: "ci/example"},
	}, dag.CredentialRefs)
	assert.Empty(t, dag.Secrets)
}

func TestRegistryAuthSecretErrors(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ password, want string }{
		"BadRef":       {`{secret: Bad_Ref}`, "registry_auths.ghcr.io.password.secret"},
		"UnknownField": {`{secrte: ci/ghcr}`, `registry_auths.ghcr.io.password': unknown field "secrte"; use secret`},
		"File":         {`{file: /token}`, `registry_auths.ghcr.io.password': unknown field "file"; use secret`},
		"Number":       {`1234`, "registry_auths.ghcr.io.password': must be a string or {secret: <ref>}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte("registry_auths:\n  ghcr.io:\n    username: puller\n    password: "+tt.password+"\nsteps:\n  - run: \"true\"\n"))
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// A credential of the DAG replaces the one of the base configuration for the
// same registry, whatever the form of either. What the DAG does not set stays.
func TestRegistryAuthInheritance(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.yaml")
	require.NoError(t, os.WriteFile(basePath, []byte(`
registry_auths:
  secret.example.com: {username: base, password: {secret: ci/base}}
  literal.example.com: {username: base, password: literal}
  other.example.com: {username: base, password: {secret: ci/other}}
`), 0600))
	dagPath := filepath.Join(dir, "dag.yaml")
	require.NoError(t, os.WriteFile(dagPath, []byte(`
registry_auths:
  secret.example.com: {password: own}
  literal.example.com: {username: own, password: {secret: ci/own}}
steps:
  - run: "true"
`), 0600))

	dag, err := spec.Load(context.Background(), dagPath, spec.WithBaseConfig(basePath))
	require.NoError(t, err)
	assert.Equal(t, map[string]*ir.AuthConfig{
		"secret.example.com":  {Username: "base", Password: "own"},
		"literal.example.com": {Username: "own", PasswordSecret: "ci/own"},
		"other.example.com":   {Username: "base", PasswordSecret: "ci/other"},
	}, dag.RegistryAuths)
	assert.Equal(t, []secretref.Ref{
		{Name: "registry_auths.literal.example.com.password", Ref: "ci/own"},
		{Name: "registry_auths.other.example.com.password", Ref: "ci/other"},
	}, dag.CredentialRefs)
}
