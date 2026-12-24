// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// maxGoogleSubjectBytes is Google's limit of google.subject. A longer sub
// passes the setup and fails every token exchange.
const maxGoogleSubjectBytes = 127

// googleIDPrefix starts the IDs of Google's own pools and providers.
const googleIDPrefix = "gcp-"

var (
	// poolProviderPattern captures the project's number, the pool, and the
	// provider.
	poolProviderPattern = regexp.MustCompile(
		`^projects/([0-9]+)/locations/global/workloadIdentityPools/([a-z0-9-]{4,32})/providers/([a-z0-9-]{4,32})$`)
	serviceAccountPattern = regexp.MustCompile(
		`^(?:[a-z0-9][a-z0-9-]*@(?:[a-z0-9-]+\.)+gserviceaccount\.com)?$`)
	projectPattern = regexp.MustCompile(`^(?:(?:[a-z0-9.-]+:)?[a-z][a-z0-9-]*[a-z0-9])?$`)
)

type gcpData struct {
	trust
	ir.GCPIdentity
	ProjectNumber string
	Pool          string
	PoolID        string
	ProviderID    string
	// Principal is the IAM member that a token with the subject becomes.
	Principal string
	// Condition refuses a token whose sub names another server. The
	// providers of a pool share one space of subjects, so without it a
	// server could sign for a principal of another server in the pool.
	Condition string
	JWKS      jwkSet
	// ServerName names the Terraform blocks that a server needs once in the
	// pool, and TerraformName those of one subject.
	ServerName    string
	TerraformName string
}

// gcp returns the setup of a pool provider for the trust's issuer, and of the
// binding of the subject's principal to the target's service account, or to a
// role that the setup asks the admin for. jwks is the JSON Web Key Set that the
// server publishes, which Google verifies tokens with.
func gcp(t trust, target ir.GCPIdentity, jwks []byte) (*Setup, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	if n := len(t.Subject); n > maxGoogleSubjectBytes {
		return nil, fmt.Errorf("sub %q has %d bytes, and Google Cloud accepts at most %d",
			t.Subject, n, maxGoogleSubjectBytes)
	}
	provider := poolProviderPattern.FindStringSubmatch(target.PoolProvider)
	if provider == nil {
		return nil, fmt.Errorf("pool_provider %q must be projects/<number>/locations/global/"+
			"workloadIdentityPools/<pool>/providers/<provider>", target.PoolProvider)
	}
	for _, id := range provider[2:] {
		if strings.HasPrefix(id, googleIDPrefix) {
			return nil, fmt.Errorf("pool_provider %q: Google reserves IDs that start with %s", target.PoolProvider, googleIDPrefix)
		}
	}
	if err := checkSettings(
		setting{"service_account", target.ServiceAccount, serviceAccountPattern, "empty or the email of a service account"},
		setting{"project", target.Project, projectPattern, "empty or a project ID"},
	); err != nil {
		return nil, err
	}
	keys, _, err := parseJWKS(jwks)
	if err != nil {
		return nil, err
	}

	number, poolID, providerID := provider[1], provider[2], provider[3]
	pool := fmt.Sprintf("projects/%s/locations/global/workloadIdentityPools/%s", number, poolID)
	return renderSetup("gcp", &gcpData{
		trust:         t,
		GCPIdentity:   target,
		ProjectNumber: number,
		Pool:          pool,
		PoolID:        poolID,
		ProviderID:    providerID,
		Principal:     "principal://iam.googleapis.com/" + pool + "/subject/" + t.Subject,
		Condition: fmt.Sprintf(`assertion.sub == "%[1]s" || assertion.sub.startsWith("%[1]s:")`,
			t.serverSubject()),
		JWKS:       keys,
		ServerName: terraformName("server", target.PoolProvider),
		TerraformName: terraformName(t.scope(),
			target.PoolProvider, target.ServiceAccount, target.Project, t.Subject),
	})
}
