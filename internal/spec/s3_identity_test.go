// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	awsIdentityYAML = "identity: {aws: '" + testRoleARN + "'}\n"
	s3KeysYAML      = "s3: {bucket: b, access_key_id: '${KEY_ID}', secret_access_key: '${KEY}'}\n"
	listStepYAML    = "steps:\n  - id: list\n    action: s3.list\n"
)

// An s3 step takes its AWS credentials from an identity or from the settings
// of S3, never from both, whichever layers write the two.
func TestS3IdentityConflicts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		base string
		dag  string
		// want is part of the error, or empty when the DAG is valid.
		want string
	}{
		{"keys of the step", "", awsIdentityYAML + listStepYAML + "    with: {bucket: b, access_key_id: a, secret_access_key: s, session_token: t}\n",
			`step "list" gets an aws identity, so it cannot also have with.access_key_id, with.secret_access_key and with.session_token`},
		{"profile of the step", "", awsIdentityYAML + listStepYAML + "    with: {bucket: b, profile: backup}\n", "with.profile"},
		{"identity of the step", "", s3KeysYAML + listStepYAML + "    identity: {aws: '" + testRoleARN + "'}\n", "s3.access_key_id and s3.secret_access_key"},
		{"both of the DAG", "", awsIdentityYAML + s3KeysYAML + listStepYAML, "s3.access_key_id"},
		{"identity of the base config", awsIdentityYAML, s3KeysYAML + listStepYAML, "s3.access_key_id"},
		{"s3 block of the base config", s3KeysYAML, awsIdentityYAML + "s3: {region: eu-west-1}\n" + listStepYAML, "s3.access_key_id"},
		{"both of the base config", awsIdentityYAML + "s3: {profile: backup}\n", listStepYAML + "    with: {bucket: b}\n", "s3.profile"},
		{"handler of the base config", "handler_on:\n  exit: {action: s3.list, with: {bucket: b, profile: backup}}\n",
			awsIdentityYAML + "steps:\n  - run: ls\n", "field 'handler_on.exit.identity'"},

		{"no credentials", "", awsIdentityYAML + "s3: {bucket: b, region: eu-west-1}\n" + listStepYAML, ""},
		{"step that opts out", s3KeysYAML, awsIdentityYAML + listStepYAML + "    identity: false\n", ""},
		{"step that clears the keys", s3KeysYAML, awsIdentityYAML + listStepYAML + "    with: {access_key_id: '', secret_access_key: ''}\n", ""},
		{"another provider", "", "identity: {gcp: " + testPoolProvider + "}\n" + s3KeysYAML + listStepYAML, ""},
		{"no s3 step", "", awsIdentityYAML + s3KeysYAML + "steps:\n  - run: ls\n", ""},
		{"body of foreach that opts out", "",
			awsIdentityYAML + s3KeysYAML + "steps:\n  - identity: false\n    foreach:\n      items: [a]\n      steps:\n        - id: list\n          action: s3.list\n", ""},
		{"identity replaced in the DAG", awsIdentityYAML + s3KeysYAML + "handler_on:\n  exit: {action: s3.list}\n",
			"identity: {gcp: " + testPoolProvider + "}\n" + listStepYAML, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(identityContext(t), []byte(tc.dag), spec.WithBaseConfig(writeBaseConfig(t, tc.base)))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "identity: false")
		})
	}

	_, err := spec.LoadYAML(identityContext(t), []byte(listStepYAML),
		spec.WithBaseConfigFallback(writeBaseConfig(t, awsIdentityYAML), writeBaseConfig(t, s3KeysYAML)))
	require.ErrorContains(t, err, "s3.access_key_id", "two base configs")
}

// The load cannot tell the provider of a connection, so the admission of a
// run reports the conflict.
func TestS3IdentityConnectionErrors(t *testing.T) {
	t.Parallel()

	dag := loadIdentityDAG(t, s3KeysYAML+`
steps:
  - {id: aws, identity: work-aws, action: s3.list}
  - {id: gcp, identity: work-gcp, action: s3.list}
  - {id: missing, identity: absent, action: s3.list}
  - {id: clean, identity: work-aws, action: s3.list, with: {access_key_id: '', secret_access_key: ''}}
`)
	errs := spec.S3IdentityConnectionErrors(dag, func(name string) (connection.Provider, error) {
		switch name {
		case "work-aws":
			return connection.ProviderAWS, nil
		case "work-gcp":
			return connection.ProviderGCP, nil
		default:
			return "", errors.New("not found")
		}
	})
	require.Len(t, errs, 1)
	assert.ErrorContains(t, errs[0], `step "aws" gets an aws identity, so it cannot also have s3.access_key_id and s3.secret_access_key`)
}
