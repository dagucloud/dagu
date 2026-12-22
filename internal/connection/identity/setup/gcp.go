// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"regexp"
	"strings"
)

// GCPTarget is the workload identity pool provider that a DAG goes through,
// and what it reaches there.
type GCPTarget struct {
	// PoolProvider is the provider's full name, which holds the project's
	// number.
	PoolProvider string
	// ServiceAccount is the email of the service account that the DAG
	// impersonates. Without it, the DAG's principal holds a role itself,
	// and the setup asks the admin for the role.
	ServiceAccount string
	// Project is the ID of the project on which the principal gets that
	// role. Without it, the setup asks the admin for the project too.
	Project string
	// PoolExists states that the pool exists, such as when another server
	// has a provider in it.
	PoolExists bool
}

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
	Trust
	GCPTarget
	TerraformName string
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
}

// GCP returns the setup of a pool provider for the trust's issuer, and of
// the binding of the subject's principal. jwks is the JSON Web Key Set that
// the server publishes, which Google verifies tokens with.
func GCP(trust Trust, target GCPTarget, jwks []byte) (*Setup, error) {
	data, err := newGCPData(trust, target, jwks)
	if err != nil {
		return nil, err
	}
	return renderSetup("gcp", data)
}

func newGCPData(trust Trust, target GCPTarget, jwks []byte) (*gcpData, error) {
	if err := trust.validate(); err != nil {
		return nil, err
	}
	if n := len(trust.Subject); n > maxGoogleSubjectBytes {
		return nil, fmt.Errorf("sub %q has %d bytes, and Google Cloud accepts at most %d",
			trust.Subject, n, maxGoogleSubjectBytes)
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
	return &gcpData{
		Trust:     trust,
		GCPTarget: target,
		TerraformName: terraformName(trust.scope(),
			target.PoolProvider, target.ServiceAccount, target.Project, trust.Subject),
		ProjectNumber: number,
		Pool:          pool,
		PoolID:        poolID,
		ProviderID:    providerID,
		Principal:     "principal://iam.googleapis.com/" + pool + "/subject/" + trust.Subject,
		Condition: fmt.Sprintf(`assertion.sub == "%[1]s" || assertion.sub.startsWith("%[1]s:")`,
			trust.serverSubject()),
		JWKS: keys,
	}, nil
}
