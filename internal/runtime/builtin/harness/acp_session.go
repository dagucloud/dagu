// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

const (
	// acpSessionKey is the option of an ACP attempt that names the session to
	// continue. It is no adapter CLI flag.
	acpSessionKey = "session"
	// acpSessionOutput is the declared step output that holds the session ID.
	acpSessionOutput = "session_id"
)

// takeACPSession removes the session option from flags and returns it. An
// empty or absent option starts a new session.
func takeACPSession(flags map[string]any) (string, error) {
	raw, ok := flags[acpSessionKey]
	if !ok {
		return "", nil
	}
	delete(flags, acpSessionKey)
	if raw == nil {
		return "", nil
	}
	id, ok := raw.(string)
	if !ok {
		return "", errors.New("harness: session must be a string")
	}
	return strings.TrimSpace(id), nil
}

// openACPSession creates a session, or loads the one that client names. A
// failed load ends the step without a fallback, so a conversation is never
// replaced by a new one or moved to another agent.
func openACPSession(ctx context.Context, conn *acp.ClientSideConnection, client *acpHarnessClient, init acp.InitializeResponse, directory string) (acp.SessionId, []acp.SessionConfigOption, error) {
	servers, err := client.mcpServers(init)
	if err != nil {
		return "", nil, err
	}
	if client.load == "" {
		session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: directory, McpServers: servers})
		if err != nil {
			return "", nil, fmt.Errorf("new session (authenticate the adapter before running Dagu): %w", err)
		}
		if session.SessionId == "" {
			return "", nil, errors.New("agent returned an empty session ID")
		}
		return session.SessionId, session.ConfigOptions, nil
	}
	if !init.AgentCapabilities.LoadSession {
		return "", nil, noFallbackError{errors.New("agent does not support loading sessions (loadSession capability not advertised)")}
	}
	// Replayed history arrives as updates before the response, and is dropped.
	client.mu.Lock()
	client.conn, client.session, client.loading = conn, client.load, true
	client.mu.Unlock()
	loaded, err := conn.LoadSession(ctx, acp.LoadSessionRequest{Cwd: directory, McpServers: servers, SessionId: client.load})
	client.mu.Lock()
	client.loading = false
	client.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, err
		}
		secrets, failure := client.maskedSecrets(runSecrets(ctx)), fmt.Sprintf("load session %q: %v", client.load, err)
		if client.chat != nil {
			// The agent can word its error with the session ID, which a
			// conversation never shows.
			secrets = append(slices.Clone(secrets), string(client.load))
			failure = fmt.Sprintf("cannot load the session of the conversation, and Dagu never replaces it with a new one: %v", err)
		}
		return "", nil, noFallbackError{errors.New(masking.NewValueMasker(secrets).MaskString(failure))}
	}
	return client.load, loaded.ConfigOptions, nil
}

// publishACPSession appends the session ID to the step output file when the
// step declares the output session_id.
func publishACPSession(ctx context.Context, step ir.Step, client *acpHarnessClient) error {
	if !slices.ContainsFunc(step.ValueOutputs(), func(o ir.StepOutputDeclaration) bool { return o.Name == acpSessionOutput }) {
		return nil
	}
	client.mu.Lock()
	id := string(client.session)
	client.mu.Unlock()
	path := runtime.GetEnv(ctx).OutputFile
	if path == "" || id == "" {
		return nil
	}
	if strings.ContainsAny(id, "\r\n") {
		return errors.New("harness: session ID contains a line break and cannot be published")
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // path is the step output file of the run
	if err != nil {
		return fmt.Errorf("harness: publish session_id: %w", err)
	}
	_, err = file.WriteString(acpSessionOutput + "=" + id + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("harness: publish session_id: %w", err)
	}
	return nil
}
