// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// roleARNPattern captures the partition, the account, the path, and the name.
// A path holds any printable ASCII character, as IAM allows.
var roleARNPattern = regexp.MustCompile(
	`^arn:(aws[a-z-]*):iam::([0-9]{12}):role(/(?:[!-~]+/)?)([A-Za-z0-9_+=,.@-]{1,64})$`)

type awsData struct {
	trust
	ir.AWSIdentity
	Account  string
	RolePath string
	RoleName string
	// IssuerID is the issuer without its scheme, as IAM names it in ARNs and
	// condition keys. ProviderARN names its IAM OIDC provider.
	IssuerID    string
	ProviderARN string
	// ServerName names the Terraform blocks that a server needs once in an
	// account. RoleBlock follows the role, so an edit of the trust keeps it.
	ServerName string
	RoleBlock  string
}

// aws returns the setup of an IAM OIDC provider for the trust's issuer, and
// of a role that a token with its subject and audience may assume.
func aws(t trust, target ir.AWSIdentity) (*Setup, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	if err := checkAWSTrust(t); err != nil {
		return nil, err
	}
	role := roleARNPattern.FindStringSubmatch(target.RoleARN)
	if role == nil {
		return nil, fmt.Errorf("role_arn %q must be arn:aws:iam::<account>:role/<name>", target.RoleARN)
	}

	partition, account, path, name := role[1], role[2], role[3], role[4]
	issuerID := strings.TrimPrefix(t.Issuer, "https://")
	return renderSetup("aws", &awsData{
		trust:       t,
		AWSIdentity: target,
		Account:     account,
		RolePath:    path,
		RoleName:    name,
		IssuerID:    issuerID,
		ProviderARN: fmt.Sprintf("arn:%s:iam::%s:oidc-provider/%s", partition, account, issuerID),
		ServerName:  terraformName("server", account, t.Issuer),
		RoleBlock:   terraformName(name, account, name),
	})
}

// checkAWSTrust refuses what IAM does not take as it is.
func checkAWSTrust(t trust) error {
	issuer, err := url.Parse(t.Issuer)
	if err != nil {
		return fmt.Errorf("issuer: %w", err)
	}
	if strings.ContainsAny(issuer.Host, ":[") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a port or an IPv6 address", t.Issuer)
	}
	// The issuer is part of the principal's ARN, in which IAM reads a wildcard.
	if strings.Contains(t.Issuer, "*") {
		return fmt.Errorf("issuer %q: AWS accepts no issuer with a wildcard", t.Issuer)
	}
	return nil
}
