// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// URL schemes of a service that a step waits for.
const (
	ServiceSchemeHTTP  = "http"
	ServiceSchemeHTTPS = "https"
	ServiceSchemeTCP   = "tcp"
)

// WaitFor names the service that a step waits for before each attempt
// (Spec 119).
type WaitFor struct {
	// URL is the address of the service as written. It can hold references.
	URL string `json:"url"`
	// Timeout is the longest time of one wait, or 0 for no limit.
	Timeout time.Duration `json:"timeout,omitempty"`
}

// ServiceWait tells which service a step waits for, and since when.
type ServiceWait struct {
	// Host is the host of the service, with the port when its URL names one.
	Host string `json:"host"`
	// Since is when the wait began, as an RFC 3339 time.
	Since string `json:"since"`
}

// ParseServiceURL returns the address of a service that a step waits for: an
// http://, https://, or tcp:// URL with a host. A tcp:// URL has a port and
// nothing else.
func ParseServiceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("is not a URL")
	}
	switch u.Scheme {
	case ServiceSchemeHTTP, ServiceSchemeHTTPS, ServiceSchemeTCP:
	default:
		return nil, errors.New("must start with http://, https://, or tcp://")
	}
	if u.Hostname() == "" {
		return nil, errors.New("has no host")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("has a port outside 1 to 65535")
		}
	}
	if u.Scheme == ServiceSchemeTCP {
		if u.Port() == "" {
			return nil, errors.New("needs a port after tcp://, such as tcp://db.example.com:5432")
		}
		if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("has more than a host and a port after tcp://")
		}
	}
	return u, nil
}
