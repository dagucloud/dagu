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

// IssuerStatic is the source of an issuer at whose URL the admin publishes a
// copy of the documents.
const IssuerStatic = "static"

const (
	// ServerIssuerPath is the path of the server's own issuer below its
	// public URL.
	ServerIssuerPath = "/oidc"
	// cloudIssuerPath is the path of a server's issuer below Dagu Cloud's
	// URL, before the server ID.
	cloudIssuerPath = "/oidc/servers/"
)

var (
	// ErrNoIssuer reports that no issuer is pinned and the settings give
	// none.
	ErrNoIssuer = errors.New("the server has no identity issuer")
	// ErrIssuerMismatch reports a pinned issuer that the setting
	// identity.issuer does not give: it gives another one, or none.
	ErrIssuerMismatch = errors.New("the configured identity issuer differs from the pinned one")
)

// Server is what a server's issuer and subjects depend on.
type Server struct {
	// ID is the server ID, a UUID.
	ID string
	// IssuerSetting is the setting identity.issuer: IssuerCloud,
	// IssuerServer, an HTTPS URL, or empty for the default.
	IssuerSetting string
	// CloudURL is the setting license.cloud_url. Empty means Dagu Cloud's
	// default URL.
	CloudURL string
	// PublicURL is the setting public_url.
	PublicURL string
	// Licensed reports whether the server has a license with which it can
	// send its keys to Dagu Cloud, which an offline license is not. The choice
	// of an issuer calls it only while none is pinned. An error of it fails
	// the choice, and so does a nil Licensed, since a wrong issuer would stay
	// pinned.
	Licensed func(ctx context.Context) (bool, error)
}

// ChooseIssuer returns the issuer of the server's tokens, given the pinned
// one, or "" when none is pinned.
//
// The pinned issuer stays, and an identity.issuer that gives another one, or
// none, is ErrIssuerMismatch. While none is pinned, the configured issuer
// applies, else Dagu Cloud for a server that is connected to it, else the
// server's public URL. When that one cannot be used, such as IssuerCloud on a
// server that is not connected, the error is ErrNoIssuer.
func (s Server) ChooseIssuer(ctx context.Context, pinned string) (string, error) {
	if s.IssuerSetting != "" {
		return s.configuredIssuer(ctx, pinned)
	}
	if pinned != "" {
		return pinned, nil
	}
	licensed, err := s.licensed(ctx)
	if err != nil {
		return "", err
	}
	if licensed {
		issuer, err := s.IssuerURL(IssuerCloud)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrNoIssuer, err)
		}
		return issuer, nil
	}
	issuer, err := s.IssuerURL(IssuerServer)
	if err != nil {
		return "", fmt.Errorf("%w: it is not connected to Dagu Cloud, and %w; publish its keys at an HTTPS URL and pin that with "+
			"\"dagu identity export --issuer <url>\"", ErrNoIssuer, err)
	}
	return issuer, nil
}

func (s Server) configuredIssuer(ctx context.Context, pinned string) (string, error) {
	issuer, err := s.IssuerURL(s.IssuerSetting)
	if err != nil {
		if pinned == "" {
			return "", fmt.Errorf("%w: identity.issuer: %w", ErrNoIssuer, err)
		}
		return "", fmt.Errorf("%w: identity.issuer gives none, since %w, and the server is pinned to %s; correct the setting",
			ErrIssuerMismatch, err, pinned)
	}
	if pinned != "" {
		if issuer != pinned {
			return "", fmt.Errorf("%w: identity.issuer gives %s, and the server is pinned to %s; correct identity.issuer, "+
				"or change the pin with \"dagu identity issuer set\"", ErrIssuerMismatch, issuer, pinned)
		}
		return issuer, nil
	}
	if s.IssuerSetting == IssuerCloud {
		if err := s.requireLicense(ctx); err != nil {
			return "", fmt.Errorf("identity.issuer: %w", err)
		}
	}
	return issuer, nil
}

// IssuerToPin returns the issuer that value stands for, as IssuerURL does, for
// an admin who pins it. It refuses one that no token could name: that of Dagu
// Cloud on a server that is not connected to it, and one that identity.issuer
// contradicts.
func (s Server) IssuerToPin(ctx context.Context, value string) (string, error) {
	issuer, err := s.IssuerURL(value)
	if err != nil {
		return "", err
	}
	if s.IssuerSource(issuer) == IssuerCloud {
		if err := s.requireLicense(ctx); err != nil {
			return "", err
		}
	}
	if s.IssuerSetting != "" {
		configured, err := s.IssuerURL(s.IssuerSetting)
		if err != nil {
			return "", fmt.Errorf("identity.issuer: %w", err)
		}
		if configured != issuer {
			return "", fmt.Errorf("identity.issuer gives %s, so no token could name %s; change or remove identity.issuer first",
				configured, issuer)
		}
	}
	return issuer, nil
}

// IssuerSource returns who publishes the server's keys at issuer: IssuerCloud,
// IssuerServer, or IssuerStatic for the admin.
func (s Server) IssuerSource(issuer string) string {
	for _, source := range []string{IssuerCloud, IssuerServer} {
		if own, err := s.IssuerURL(source); err == nil && own == issuer {
			return source
		}
	}
	return IssuerStatic
}

// requireLicense fails with ErrNoIssuer when the server has no license with
// which it can send its keys to Dagu Cloud.
func (s Server) requireLicense(ctx context.Context) error {
	licensed, err := s.licensed(ctx)
	if err != nil {
		return err
	}
	if !licensed {
		return fmt.Errorf("%w: the server is not connected to Dagu Cloud, so its keys cannot be published there", ErrNoIssuer)
	}
	return nil
}

func (s Server) licensed(ctx context.Context) (bool, error) {
	if s.Licensed == nil {
		return false, errors.New("cannot choose the identity issuer: nothing tells whether the server has a license")
	}
	licensed, err := s.Licensed(ctx)
	if err != nil {
		return false, fmt.Errorf("check the license to choose the identity issuer: %w", err)
	}
	return licensed, nil
}

// IssuerURL returns the issuer that value, IssuerCloud, IssuerServer, or an
// HTTPS URL, stands for, without a trailing slash. An issuer is an HTTPS URL
// without user, query, and fragment. The error for another URL does not hold
// it, since it may hold a password. IssuerURL does not check that the server
// is connected to Dagu Cloud.
func (s Server) IssuerURL(value string) (string, error) {
	switch value {
	case IssuerCloud:
		// Dagu Cloud publishes no keys for another spelling of the ID.
		if id, err := uuid.Parse(s.ID); err != nil || id.String() != s.ID {
			remedy := "write it that way in license/server_id of the data directory and activate the license again"
			if s.validateID() == nil {
				remedy += ", or set identity.issuer to another issuer"
			}
			return "", fmt.Errorf("the server ID %q must be a UUID in lowercase with hyphens for Dagu Cloud to be the issuer; %s", s.ID, remedy)
		}
		return cleanIssuer("license.cloud_url", license.NewCloudClient(s.CloudURL).BaseURL()+cloudIssuerPath+s.ID)
	case IssuerServer:
		if s.PublicURL == "" {
			return "", errors.New("public_url is not set")
		}
		return cleanIssuer("public_url", strings.TrimRight(s.PublicURL, "/")+ServerIssuerPath)
	default:
		return cleanIssuer(`an issuer other than "cloud" and "server"`, value)
	}
}

// cleanIssuer returns the issuer rawURL without a trailing slash. name says in
// an error what rawURL comes from. Clouds accept only an HTTPS issuer, and
// every token and document shows it, so it must hold no password.
func cleanIssuer(name, rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(rawURL, "?#") {
		return "", fmt.Errorf("%s must be an HTTPS URL without user, query, and fragment", name)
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
