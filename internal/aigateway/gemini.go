// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"encoding/json"
	"net/http"
)

// The Gemini API (gemini-generate-content) answers in the error format of
// Google APIs: {"error":{"code","message","status","details"}}.

// maxGeminiErrorBytes is the most bytes of an error answer of the Gemini
// API that the gateway reads to classify it. Such an answer has a few
// hundred bytes.
const maxGeminiErrorBytes = 16 << 10

// geminiKeyInvalid reports whether body, an error answer of the Gemini API,
// says that the API key is not valid. Gemini answers such a key with the
// status 400, not 401, and names the cause only in an ErrorInfo of the
// body's details.
func geminiKeyInvalid(body []byte) bool {
	var answer struct {
		Error struct {
			Details []struct {
				Type   string `json:"@type"`
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	for _, detail := range answer.Error.Details {
		if detail.Type == "type.googleapis.com/google.rpc.ErrorInfo" && detail.Reason == "API_KEY_INVALID" {
			return true
		}
	}
	return false
}

// googleCodes are the codes of google.rpc.Code that Google APIs send with
// the HTTP statuses of a refusal.
var googleCodes = map[int]string{
	http.StatusBadRequest:         "INVALID_ARGUMENT",
	http.StatusUnauthorized:       "UNAUTHENTICATED",
	http.StatusForbidden:          "PERMISSION_DENIED",
	http.StatusNotFound:           "NOT_FOUND",
	http.StatusServiceUnavailable: "UNAVAILABLE",
	http.StatusGatewayTimeout:     "DEADLINE_EXCEEDED",
}

// googleCode returns the code of google.rpc.Code of an HTTP status, or
// UNKNOWN for a status that no code goes with.
func googleCode(status int) string {
	if code, ok := googleCodes[status]; ok {
		return code
	}
	return "UNKNOWN"
}

// prefixWriter keeps the first limit bytes written to it.
type prefixWriter struct {
	buf   []byte
	limit int
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p[:min(len(p), w.limit-len(w.buf))]...)
	return len(p), nil
}
