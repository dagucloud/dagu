// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package setup renders the cloud side of a workload identity: the documents
// that an admin applies so that AWS, Google Cloud, Azure, or Vault accepts
// the tokens of a Dagu server.
//
// Every trust names the token's issuer, sub, and audience exactly. No
// document names a permission of the cloud: the admin adds those. The
// package makes no network call.
package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// TrustBoundary states how far a trust on a sub reaches: a server and its
// workers are one trust domain, so a sub does not separate DAG authors on the
// same server. The reasons are in Spec 116 and RFC 043.
const TrustBoundary = "The Dagu server and its workers are one trust domain: whoever can write DAGs on this server can get a token " +
	"for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers."

// Trust is what the cloud checks on a token.
type Trust struct {
	// Issuer is the token's iss, the server's issuer.
	Issuer string
	// Subject is the token's sub: server:<id>, optionally followed by
	// :namespace:<name>, and that by :<source>:<path>. It matches only
	// itself, never the subjects it is a prefix of.
	Subject string
	// Audience is the token's aud.
	Audience string
	// ProviderExists states that an earlier setup made the cloud trust
	// Issuer: that the IAM OIDC provider, the pool provider, or the Vault
	// mount exists. The documents then add Subject to it. The CLI form also
	// brings its keys and audience up to date, and fails when it trusts
	// another issuer. Azure has no such object and ignores it.
	ProviderExists bool
	// LocalSteps states that steps run on the server's host. It adds a note
	// that the host also holds the signing key, which TrustBoundary already
	// implies, so a document carries TrustBoundary in either case.
	LocalSteps bool
}

// Setup is the cloud side of one trust in each form the provider has. The
// forms are alternatives, and an admin applies one of them.
type Setup struct {
	// Terraform is a Terraform configuration. It configures no Terraform
	// provider.
	Terraform string
	// CLI is a POSIX shell script that calls the cloud's own CLI and stops
	// at the first failure.
	CLI string
	// CloudFormation is set for AWS only.
	CloudFormation *CloudFormation
}

var (
	// httpsURLPattern takes the characters of a URI's host and path. It leaves
	// out what an iss or an address never holds: user info, a query, a
	// fragment, and a trailing slash. Shells read some of these characters as
	// syntax, so only the quoting keeps a URL data.
	httpsURLPattern = regexp.MustCompile(
		`^https://(?:(?:[A-Za-z0-9._~!$&'()*+,;=-]|%[89A-Fa-f][0-9A-Fa-f])+|\[[0-9A-Fa-f:.]+\])(?::[0-9]*)?` +
			`(?:/+(?:[A-Za-z0-9._~!$&'()*+,;=:@\[\]-]|%[0-9A-Fa-f]{2})+)*$`)
	// subjectPattern captures the subject's server part.
	subjectPattern = regexp.MustCompile(
		`^(server:[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})` +
			`(?::namespace:[A-Za-z0-9_-]+(?::(?:dag|library|inline|test):[A-Za-z0-9_./-]+)?)?$`)
	// audiencePattern leaves out the characters that a CLI reads as the
	// syntax of a list or a map, such as a comma, and those that start a
	// variable in an IAM policy.
	audiencePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~:/@+-]*$`)
)

func (t Trust) validate() error {
	return checkSettings(
		setting{"issuer", t.Issuer, httpsURLPattern, "an https URL without user, query, fragment, and trailing slash"},
		setting{"sub", t.Subject, subjectPattern, "server:<id>, optionally with :namespace:<name> and :<source>:<path>"},
		setting{"audience", t.Audience, audiencePattern,
			"letters, digits, and any of ._~:/@+-, starting with a letter or digit"},
	)
}

// serverSubject returns the server:<id> that every subject of the server
// starts with.
func (t Trust) serverSubject() string {
	return subjectPattern.FindStringSubmatch(t.Subject)[1]
}

// scope returns what follows the server in the subject, or "server" for a
// subject that names the server alone.
func (t Trust) scope() string {
	scope := strings.TrimPrefix(strings.TrimPrefix(t.Subject, t.serverSubject()), ":")
	if scope == "" {
		return "server"
	}
	return scope
}

// setting is a value that must match pattern, which want describes.
type setting struct {
	name    string
	value   string
	pattern *regexp.Regexp
	want    string
}

// checkSettings returns an error that names the first setting whose value does
// not match its pattern.
func checkSettings(settings ...setting) error {
	for _, s := range settings {
		if !s.pattern.MatchString(s.value) {
			return fmt.Errorf("%s %q must be %s", s.name, s.value, s.want)
		}
	}
	return nil
}

var notIdentifierChars = regexp.MustCompile(`[^A-Za-z0-9_]+`)

// terraformName returns the name of a document's Terraform blocks. label tells
// an admin what they are for. ids name what the setup creates, so documents
// that create different things can share a directory, and Terraform refuses two
// that would write the same one.
func terraformName(label string, ids ...string) string {
	return "dagu_" + notIdentifierChars.ReplaceAllString(label, "_") + "_" + shortHash(strings.Join(ids, "\n"))
}

// shortHash returns a suffix that tells apart names which would otherwise be
// equal once a character that the cloud does not take is replaced.
func shortHash(s string) string {
	const size = 4
	hash := sha256.Sum256([]byte(s))
	return hex.EncodeToString(hash[:size])
}
