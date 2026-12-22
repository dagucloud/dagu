// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/license"
)

// The values of the setting identity.issuer that are no URL.
const (
	// IssuerCloud lets Dagu Cloud publish the server's keys.
	IssuerCloud = "cloud"
	// IssuerServer lets the server publish its keys at its public URL.
	IssuerServer = "server"
)

const (
	// ServerIssuerPath is the path of the server's own issuer below its
	// public URL.
	ServerIssuerPath = "/oidc"
	// cloudIssuerPath is the path of a server's issuer below Dagu Cloud's
	// URL, before the server ID.
	cloudIssuerPath = "/oidc/servers/"
)

var (
	// ErrNoIssuer reports that no issuer is pinned and none can be chosen.
	ErrNoIssuer = errors.New("the server has no identity issuer")
	// ErrIssuerMismatch reports a configured issuer that differs from the
	// pinned one.
	ErrIssuerMismatch = errors.New("the configured identity issuer differs from the pinned one")
)

// Server is what a server's issuer and subjects depend on.
type Server struct {
	// ID is the server ID, a UUID.
	ID string
	// Issuer is the setting identity.issuer: IssuerCloud, IssuerServer, an
	// HTTPS URL, or empty for the default.
	Issuer string
	// CloudURL is the setting license.cloud_url. Empty means Dagu Cloud's
	// default URL.
	CloudURL string
	// PublicURL is the setting public_url.
	PublicURL string
	// Licensed reports whether the server has a license. It is called only
	// while no issuer is pinned. An error of it fails the choice, since a
	// wrong issuer would stay pinned. Nil means no license.
	Licensed func(ctx context.Context) (bool, error)
}

// ChooseIssuer returns the issuer of the server's tokens, given the pinned
// one, or "" when none is pinned.
//
// The pinned issuer stays, and a configured issuer that differs from it is
// ErrIssuerMismatch. While none is pinned, the configured issuer applies, else
// Dagu Cloud for a server with a license, else the server's public URL, else
// ErrNoIssuer.
func (s Server) ChooseIssuer(ctx context.Context, pinned string) (string, error) {
	if s.Issuer != "" {
		return s.configuredIssuer(ctx, pinned)
	}
	if pinned != "" {
		return pinned, nil
	}
	licensed, err := s.licensed(ctx)
	switch {
	case err != nil:
		return "", err
	case licensed:
		return s.IssuerURL(IssuerCloud)
	case s.PublicURL != "":
		return s.IssuerURL(IssuerServer)
	default:
		return "", fmt.Errorf("%w: it has no license and no public_url; publish its keys at a URL and pin it with "+
			"\"dagu identity export --issuer <url>\"", ErrNoIssuer)
	}
}

func (s Server) configuredIssuer(ctx context.Context, pinned string) (string, error) {
	issuer, err := s.IssuerURL(s.Issuer)
	if err != nil {
		return "", fmt.Errorf("identity.issuer: %w", err)
	}
	if pinned != "" {
		if issuer != pinned {
			return "", fmt.Errorf("%w: identity.issuer gives %s, and the server is pinned to %s; correct identity.issuer, "+
				"or change the pin with \"dagu identity issuer set\"", ErrIssuerMismatch, issuer, pinned)
		}
		return issuer, nil
	}
	if s.Issuer == IssuerCloud {
		licensed, err := s.licensed(ctx)
		if err != nil {
			return "", err
		}
		if !licensed {
			return "", errors.New("identity.issuer is cloud, but the server has no license, so Dagu Cloud does not publish its keys")
		}
	}
	return issuer, nil
}

func (s Server) licensed(ctx context.Context) (bool, error) {
	if s.Licensed == nil {
		return false, nil
	}
	licensed, err := s.Licensed(ctx)
	if err != nil {
		return false, fmt.Errorf("check the license to choose the identity issuer: %w", err)
	}
	return licensed, nil
}

// IssuerURL returns the issuer that value, IssuerCloud, IssuerServer, or an
// HTTPS URL, stands for, without a trailing slash. It does not check that the
// server has a license.
func (s Server) IssuerURL(value string) (string, error) {
	switch value {
	case IssuerCloud:
		if err := s.validateID(); err != nil {
			return "", err
		}
		return license.NewCloudClient(s.CloudURL).BaseURL() + cloudIssuerPath + s.ID, nil
	case IssuerServer:
		if s.PublicURL == "" {
			return "", errors.New("the issuer \"server\" needs public_url")
		}
		return strings.TrimRight(s.PublicURL, "/") + ServerIssuerPath, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || strings.ContainsAny(value, "?#") {
		return "", fmt.Errorf("the issuer %q must be \"cloud\", \"server\", or an HTTPS URL without user, query, and fragment", value)
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// uuidLength is the length of a UUID without a prefix or braces, which
// uuid.Validate also takes.
const uuidLength = 36

func (s Server) validateID() error {
	if len(s.ID) != uuidLength || uuid.Validate(s.ID) != nil {
		return fmt.Errorf("the server ID %q is not a UUID", s.ID)
	}
	return nil
}
