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

// issuerPath is the path of a server's issuer below Dagu Cloud's URL, before
// the server ID.
const issuerPath = "/oidc/servers/"

var (
	// ErrNoIssuer reports that the server has no issuer at which verifiers find
	// its keys, or cannot tell whether it has one, so it signs no token.
	ErrNoIssuer = errors.New("this server cannot sign identity tokens")
	// ErrNotConnected is the ErrNoIssuer of a server that is not connected to
	// Dagu Cloud. It tells a person how to connect it.
	ErrNotConnected = fmt.Errorf("%w: it is not connected to Dagu Cloud, which publishes its keys to the clouds that check the tokens. "+
		"Connect it on the page 'Plan & features' of the web UI, or with 'dagu license activate'. "+
		"A free license is enough; an offline license does not connect a server", ErrNoIssuer)
)

// Server is what a server's tokens depend on besides its keys.
type Server struct {
	// ID returns the server ID, a UUID. It is called once something needs the
	// ID, since a server that uses no identity may have none yet. An error of
	// it fails Issuer, IssuerURL, and Subject.
	ID func() (string, error)
	// CloudURL is the setting license.cloud_url. Empty means Dagu Cloud's
	// default URL.
	CloudURL string
	// Licensed reports whether the server has a license with which it can
	// send its keys to Dagu Cloud, which an offline license is not. An error
	// of it fails Issuer, and so does a nil Licensed.
	Licensed func(ctx context.Context) (bool, error)
	// CloudLacksKey reports whether Dagu Cloud, as far as the server knows,
	// does not serve the key keyID at issuer. Nil stands for one that is
	// always false.
	CloudLacksKey func(ctx context.Context, issuer, keyID string) bool
}

// Issuer returns the issuer that the server's tokens name. It fails with
// ErrNotConnected while the server is not connected to Dagu Cloud, since no
// verifier would find its keys, and as IssuerURL does.
func (s Server) Issuer(ctx context.Context) (string, error) {
	issuer, err := s.IssuerURL()
	if err != nil {
		return "", err
	}
	if s.Licensed == nil {
		return "", errors.New("nothing tells whether the server is connected to Dagu Cloud")
	}
	licensed, err := s.Licensed(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: it cannot tell whether it is connected to Dagu Cloud: %w", ErrNoIssuer, err)
	}
	if !licensed {
		return "", ErrNotConnected
	}
	return issuer, nil
}

// IssuerURL returns the server's issuer at Dagu Cloud, also while the server is
// not connected there. It fails with ErrNoIssuer when the server ID or
// license.cloud_url gives none. The error does not hold the URL, which may hold
// a password.
func (s Server) IssuerURL() (string, error) {
	serverID, err := s.openID()
	if err != nil {
		return "", err
	}
	// Dagu Cloud publishes no keys for another spelling of the ID.
	if id, err := uuid.Parse(serverID); err != nil || id.String() != serverID {
		return "", fmt.Errorf("%w: the server ID %q must be a UUID in lowercase with hyphens; "+
			"write it that way in license/server_id of the data directory and activate the license again", ErrNoIssuer, serverID)
	}
	issuer := license.NewCloudClient(s.CloudURL).BaseURL() + issuerPath + serverID
	// Clouds accept only an HTTPS issuer, and every token shows it.
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(issuer, "?#") {
		return "", fmt.Errorf("%w: license.cloud_url must be an HTTPS URL without user, query, and fragment", ErrNoIssuer)
	}
	return parsed.String(), nil
}

// uuidLength is the length of a UUID without a prefix or braces, which
// uuid.Validate also takes.
const uuidLength = 36

// openID returns what ID does, or an ErrNoIssuer that holds its error.
func (s Server) openID() (string, error) {
	id, err := s.ID()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoIssuer, err)
	}
	return id, nil
}

// validID returns the server ID, and fails when it is not a UUID.
func (s Server) validID() (string, error) {
	id, err := s.openID()
	if err != nil {
		return "", err
	}
	if len(id) != uuidLength || uuid.Validate(id) != nil {
		return "", fmt.Errorf("the server ID %q is not a UUID", id)
	}
	return id, nil
}
