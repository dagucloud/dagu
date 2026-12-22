// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// validateS3Identities returns an error for each s3 step of dag that gets an
// inline aws identity and has AWS credentials of its own.
func validateS3Identities(dag *ir.DAG) ir.ErrorList {
	return s3IdentityErrors(dag, func(identity ir.Identity) bool {
		return identity.Target != nil && identity.Target.Provider == ir.IdentityProviderAWS
	})
}

// S3IdentityConnectionErrors returns an error for each s3 step of dag, not of
// its local DAGs, that gets the identity of an aws connection and has AWS
// credentials of its own. The load of a DAG reports only the steps with an
// inline identity, since it cannot tell the provider of a connection. provider
// returns that of the connection named name, or an error that another check
// reports.
func S3IdentityConnectionErrors(dag *ir.DAG, provider func(name string) (connection.Provider, error)) []error {
	return s3IdentityErrors(dag, func(identity ir.Identity) bool {
		if identity.Connection == "" {
			return false
		}
		p, err := provider(identity.Connection)
		return err == nil && p == connection.ProviderAWS
	})
}

// s3IdentityErrors returns an error for each s3 step of dag that has AWS
// credentials of its own and gets an identity for which isAWS is true.
func s3IdentityErrors(dag *ir.DAG, isAWS func(ir.Identity) bool) []error {
	var errs []error
	for _, ts := range trustSteps(dag) {
		if ts.step.ExecutorConfig.Type != "s3" {
			continue
		}
		settings := s3CredentialSettings(dag.S3, ts.step)
		if len(settings) == 0 || !slices.ContainsFunc(dag.IdentitiesOf(*ts.step), isAWS) {
			continue
		}
		errs = append(errs, ir.NewValidationError(ts.path+"."+identityKey, nil,
			fmt.Errorf("step %q gets an aws identity, so it cannot also have %s; remove them, set them to an empty string in with, or set identity: false on the step",
				ts.step.Name, listNames(settings))))
	}
	return errs
}

// s3CredentialSettings returns the settings that give step, an s3 step, AWS
// credentials: its own, and those of block, the s3 block of the DAG, that it
// does not override. The block may be nil.
func s3CredentialSettings(block *ir.S3Config, step *ir.Step) []string {
	var defaults ir.S3Config
	if block != nil {
		defaults = *block
	}
	var settings []string
	for _, setting := range []struct{ key, inherited string }{
		{"access_key_id", defaults.AccessKeyID},
		{"secret_access_key", defaults.SecretAccessKey},
		{"session_token", defaults.SessionToken},
		{"profile", defaults.Profile},
	} {
		own := step.ExecutorConfig.Config[setting.key]
		switch {
		case own == nil && setting.inherited != "":
			settings = append(settings, "s3."+setting.key)
		case own != nil && own != "":
			settings = append(settings, "with."+setting.key)
		}
	}
	return settings
}
