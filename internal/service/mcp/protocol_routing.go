// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const modernMCPProtocolVersion = "2026-07-28"

// routeStreamableMCPHandlers keeps the established stateful transport for
// legacy/session-based clients and routes self-contained modern requests to
// the stateless handler. Modern MCP requests do not create or carry sessions.
func routeStreamableMCPHandlers(stateful, stateless http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		legacy, err := isLegacyStreamableMCPRequest(req)
		if err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if legacy {
			stateful.ServeHTTP(w, req)
			return
		}
		stateless.ServeHTTP(w, req)
	})
}

// isLegacyStreamableMCPRequest identifies requests that must retain the
// stateful transport. It restores the bounded request body after inspecting
// the JSON-RPC method so the selected MCP handler performs normal validation.
func isLegacyStreamableMCPRequest(req *http.Request) (bool, error) {
	if req.Method != http.MethodPost || req.Header.Get("Mcp-Session-Id") != "" {
		return true, nil
	}
	if req.Header.Get("Mcp-Protocol-Version") < modernMCPProtocolVersion {
		return true, nil
	}
	if req.Body == nil {
		return false, nil
	}

	body, readErr := io.ReadAll(io.LimitReader(req.Body, mcpsdk.DefaultMaxRequestBodyBytes+1))
	closeErr := req.Body.Close()
	if readErr != nil {
		return false, readErr
	}
	if len(body) > mcpsdk.DefaultMaxRequestBodyBytes {
		return false, &http.MaxBytesError{Limit: mcpsdk.DefaultMaxRequestBodyBytes}
	}
	if closeErr != nil {
		return false, closeErr
	}
	req.Body = io.NopCloser(bytes.NewReader(body))

	type methodEnvelope struct {
		Method string `json:"method"`
	}
	isLegacyMethod := func(request methodEnvelope) bool {
		return request.Method == "initialize" || request.Method == "notifications/initialized"
	}

	var request methodEnvelope
	if err := json.Unmarshal(body, &request); err == nil {
		return isLegacyMethod(request), nil
	}
	var batch []methodEnvelope
	if err := json.Unmarshal(body, &batch); err == nil {
		return slices.ContainsFunc(batch, isLegacyMethod), nil
	}
	return false, nil
}
