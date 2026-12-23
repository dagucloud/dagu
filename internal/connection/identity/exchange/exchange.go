// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package exchange trades an identity token at a cloud, to check that the
// cloud trusts it. A trade reports the identity that the cloud gave
// credentials for, or the cloud's error. The credentials are dropped.
package exchange

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
)

const (
	// tradeTimeout bounds all the calls of one trade. A cloud may fetch the
	// issuer's keys before it answers.
	tradeTimeout = 30 * time.Second
	maxResponse  = 1 << 20
)

// ErrRefused reports that a cloud refused the identity token. An error of a
// cloud that is unreachable or overloaded is not one, nor is an error of a
// call after the cloud accepted the token.
var ErrRefused = errors.New("the cloud refused the identity token")

// Client trades identity tokens. The zero value calls the clouds' public
// endpoints. Each call is tried once and follows no redirect. An error of a
// trade holds neither the token nor a credential.
type Client struct {
	Endpoints Endpoints

	// transport replaces the default transport in tests.
	transport http.RoundTripper
}

// Endpoints replaces the base URLs of the clouds' endpoints. An empty one
// keeps the cloud's own.
type Endpoints struct {
	// AWSSTS replaces the STS endpoint of the role's Region.
	AWSSTS string
	// GoogleSTS replaces https://sts.googleapis.com.
	GoogleSTS string
	// GoogleIAMCredentials replaces https://iamcredentials.googleapis.com.
	GoogleIAMCredentials string
	// Entra replaces the authority host of the target.
	Entra string
}

// hostOf returns the host of address, with its port when it names one.
func hostOf(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return parsed.Host
}

// httpClient follows no redirect, so a token reaches only the endpoint it
// is meant for.
func (c Client) httpClient() *http.Client {
	return &http.Client{
		Transport: c.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// newRequest returns a POST of body to endpoint for a JSON answer.
func newRequest(ctx context.Context, endpoint, contentType, body string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	return req, nil
}

// requestToken posts form to endpoint, an OAuth token endpoint, and returns
// the access token it grants. call and secrets are as for do.
func (c Client) requestToken(ctx context.Context, call, endpoint string, form url.Values, secrets *masking.Masker) (string, error) {
	req, err := newRequest(ctx, endpoint, "application/x-www-form-urlencoded", form.Encode())
	if err != nil {
		return "", err
	}
	var granted struct {
		AccessToken string `json:"access_token"`
	}
	if err := c.do(call, req, secrets, &granted); err != nil {
		return "", err
	}
	if granted.AccessToken == "" {
		return "", errNoAccessToken(call)
	}
	return granted.AccessToken, nil
}

// do sends req and decodes the JSON answer into answer. Its errors name the
// request with call, and mask secrets in what the cloud says.
func (c Client) do(call string, req *http.Request, secrets *masking.Masker, answer any) error {
	resp, err := c.httpClient().Do(req) //nolint:gosec // the host is the cloud's, or the authority host that the target sets
	if err != nil {
		return fmt.Errorf("%s: %w", call, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("%s: read the response: %w", call, err)
	}
	if resp.StatusCode != http.StatusOK {
		if code, message := jsonError(data); code != "" {
			return refusal(call, resp.StatusCode, code, message, secrets)
		}
		return statusError(call, resp.StatusCode)
	}
	// The decoder's error may quote the response, which holds a credential.
	if json.Unmarshal(data, answer) != nil {
		return fmt.Errorf("%s: the response is not the expected JSON", call)
	}
	return nil
}

// statusError is the error of an answer to call that holds no cloud's error.
func statusError(call string, status int) error {
	return fmt.Errorf("%s: HTTP status %d", call, status)
}

func errNoAccessToken(call string) error {
	return errors.New(call + ": the response holds no access token")
}

// jsonError returns the code and message of a JSON error response, or no
// code when data is not one. It reads an OAuth error (RFC 6749, section
// 5.2), as token endpoints return, and an error of a Google API (AIP-193).
func jsonError(data []byte) (code, message string) {
	var oauth struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(data, &oauth) == nil {
		return oauth.Error, oauth.Description
	}
	var api struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &api) == nil {
		return api.Error.Status, api.Error.Message
	}
	return "", ""
}

// refusal returns the error that a cloud answered call with, on one line. A
// cloud may quote the request, so secrets masks the message.
func refusal(call string, status int, code, message string, secrets *masking.Masker) error {
	text := strings.Join(strings.Fields(call+": "+code+": "+message), " ")
	text = strings.TrimSuffix(secrets.MaskString(text), ":")
	if sendsIdentityToken(call) && status/100 == 4 && status != http.StatusTooManyRequests {
		return refusedError(text)
	}
	return errors.New(text)
}

// sendsIdentityToken reports whether call sends the identity token. The other
// calls send a credential that the cloud gave for it.
func sendsIdentityToken(call string) bool {
	return call == callAssumeRole || call == callGoogleSTS || call == callEntra
}

// refusedError is the text of an ErrRefused.
type refusedError string

func (e refusedError) Error() string { return string(e) }

func (e refusedError) Is(target error) bool { return target == ErrRefused }
