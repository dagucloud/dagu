// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
)

// ExternalJob is the latest provider-reported state of one job within one
// execution of a step. Dagu assigns the execution and retry fields.
type ExternalJob struct {
	Provider     string `json:"provider"`
	ID           string `json:"id"`
	Status       string `json:"status"`
	URL          string `json:"url,omitempty"`
	RunAttemptID string `json:"runAttemptId,omitempty"`
	ExecutionID  string `json:"executionId"`
	RetryCount   int    `json:"retryCount"`
}

// SafeExternalJobURL accepts absolute HTTP(S) links. They are for navigation
// only. Credentials, query strings, and fragments are excluded from the record.
func SafeExternalJobURL(raw string) bool {
	return len(raw) <= 1024 && !strings.ContainsAny(raw, "?#") &&
		!strings.ContainsFunc(raw, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) &&
		netutil.IsHTTPLink(raw)
}

// Mask replaces secrets in job metadata and drops links that contain a secret.
func (j ExternalJob) Mask(mask func(string) string) ExternalJob {
	j.Provider = mask(j.Provider)
	j.ID = mask(j.ID)
	j.Status = mask(j.Status)
	if j.URL != "" {
		decoded, err := url.PathUnescape(j.URL)
		if err != nil || mask(j.URL) != j.URL || mask(decoded) != decoded {
			j.URL = ""
		}
	}
	return j
}

// MaskExternalJobs returns a masked copy of nonempty job records.
func MaskExternalJobs(jobs []ExternalJob, mask func(string) string) []ExternalJob {
	if len(jobs) == 0 {
		return nil
	}
	masked := make([]ExternalJob, len(jobs))
	for i, job := range jobs {
		masked[i] = job.Mask(mask)
	}
	return masked
}
