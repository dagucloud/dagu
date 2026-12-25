// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

func TestForUnusableTarget(t *testing.T) {
	t.Parallel()
	_, err := setUp(t, cloudIssuer, dagSubject, ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "example"})
	require.ErrorIs(t, err, setup.ErrNoSetup)

	_, err = setUp(t, cloudIssuer, dagSubject, awsRole(""))
	var setting *ir.IdentitySettingError
	require.ErrorAs(t, err, &setting)
	assert.Equal(t, "role_arn", setting.Setting)
}
