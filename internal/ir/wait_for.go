// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"errors"
	"net/url"
	"slices"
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

// waitForInternet is the condition of wait_for that names the internet.
const waitForInternet = "internet"

// Starts of the path of a file that a step waits for. Those with \ are
// written for Windows, as are those with a drive.
var (
	pathStarts        = []string{"/", "./", "../", "~/"}
	windowsPathStarts = []string{`\`, `.\`, `..\`, `~\`}
)

// WaitFor names what a step waits for before each attempt (Spec 119).
type WaitFor struct {
	// Conditions are the things that must be there, as written. They can hold
	// references.
	Conditions []string `json:"conditions"`
	// Timeout is the longest time of one wait, or 0 for no limit.
	Timeout time.Duration `json:"timeout,omitempty"`
	// OnTimeout tells what the step does when a wait reaches Timeout. Empty
	// means fail.
	OnTimeout WaitTimeoutMode `json:"onTimeout,omitempty"`
	// TimeoutSet reports that wait_timeout_sec was written, so that a Timeout
	// of 0 is intended. It is not saved.
	TimeoutSet bool `json:"-"`
}

// WaitTimeoutMode is what a step does when a wait reaches its longest time.
type WaitTimeoutMode string

const (
	// WaitTimeoutFail fails the step.
	WaitTimeoutFail WaitTimeoutMode = "fail"
	// WaitTimeoutSkip skips a step that has not run yet, and keeps the result
	// of the last attempt of one that has.
	WaitTimeoutSkip WaitTimeoutMode = "skip"
)

// WaitKind is the kind of a condition that a step waits for.
type WaitKind string

const (
	WaitInternet WaitKind = "internet"
	WaitService  WaitKind = "service"
	WaitFile     WaitKind = "file"
)

// StepWait tells which condition a step waits for, why, and since when.
type StepWait struct {
	Kind WaitKind `json:"kind"`
	// Target is the host of a service, with the port when its URL names one,
	// or the path of a file. It is empty for the internet.
	Target string `json:"target,omitempty"`
	// Reason tells why the last check of the condition failed.
	Reason string `json:"reason"`
	// Since is when the wait began, as an RFC 3339 time.
	Since string `json:"since"`
}

// Name returns the text that stands for the condition in a sentence.
func (w StepWait) Name() string {
	if w.Kind == WaitInternet {
		return "the internet"
	}
	return w.Target
}

// WaitCondition is one condition of wait_for, parsed.
type WaitCondition struct {
	Kind WaitKind
	// Service is the address of a service.
	Service *url.URL
	// Path is the path of a file, as written.
	Path string
}

// ParseWaitCondition parses one condition of wait_for: internet, the URL of
// a service, or the path of a file. A path written for Windows is a path on
// every system. An error leaves the text out, since it can hold a secret.
func ParseWaitCondition(text string) (WaitCondition, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == waitForInternet:
		return WaitCondition{Kind: WaitInternet}, nil
	case hasAnyPrefix(text, pathStarts) || IsWindowsPath(text):
		return WaitCondition{Kind: WaitFile, Path: text}, nil
	case strings.Contains(text, "://"):
		address, err := ParseServiceURL(text)
		if err != nil {
			return WaitCondition{}, err
		}
		return WaitCondition{Kind: WaitService, Service: address}, nil
	}
	return WaitCondition{}, errors.New("must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../")
}

// IsWindowsPath reports whether path is written for Windows: with a drive,
// such as C:\ or C:/, or with \ as its first separator, as a UNC path.
func IsWindowsPath(path string) bool {
	if len(path) >= 3 && isASCIILetter(path[0]) && path[1] == ':' && (path[2] == '\\' || path[2] == '/') {
		return true
	}
	return hasAnyPrefix(path, windowsPathStarts)
}

func isASCIILetter(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func hasAnyPrefix(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool {
		return strings.HasPrefix(s, prefix)
	})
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
