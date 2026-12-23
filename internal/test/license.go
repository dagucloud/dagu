// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package test

import (
	"cmp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// CloudURL is the Dagu Cloud of ConnectToCloud, where nothing answers. It has no
// port, since AWS accepts none in an issuer.
const CloudURL = "https://127.0.0.1"

// activateTestLicense signs licenses that this process trusts. A Dagu
// executable that a test starts does not.
var activateTestLicense = license.TrustTestLicenses()

// ConnectToCloud connects the server with the data directory of cfg to Dagu
// Cloud, as activating a license does. That Dagu Cloud is CloudURL, unless cfg
// names one for the identity issuer.
func ConnectToCloud(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.Identity.CloudURL = cmp.Or(cfg.Identity.CloudURL, CloudURL)
	serverID, err := license.GetOrCreateServerID(file.LicenseDir(cfg))
	require.NoError(t, err)
	require.NoError(t, file.NewServerStores(cfg).LicenseStore(t.Context()).Save(activateTestLicense(serverID)))
}
