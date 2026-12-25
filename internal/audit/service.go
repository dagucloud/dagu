// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package audit

import (
	"context"
	"encoding/json"
)

// Store defines the interface for persisting audit entries.
type Store interface {
	// Append adds a new audit entry to the store.
	Append(ctx context.Context, entry *Entry) error
	// Query retrieves audit entries matching the filter.
	Query(ctx context.Context, filter QueryFilter) (*QueryResult, error)
}

// Service provides audit logging functionality.
type Service struct {
	store Store
}

// New creates a new audit service.
func New(store Store) *Service {
	return &Service{store: store}
}

// Log records an audit entry.
func (s *Service) Log(ctx context.Context, entry *Entry) error {
	return s.store.Append(ctx, entry)
}

// Query retrieves audit entries matching the filter.
func (s *Service) Query(ctx context.Context, filter QueryFilter) (*QueryResult, error) {
	return s.store.Query(ctx, filter)
}

// TerminalSandbox is the named sandbox that a terminal runs its shell in.
type TerminalSandbox struct {
	Namespace string
	Name      string
	// Image is what the sandbox is made from if there is none, or empty.
	Image string
	// Host is the ID of the host of a worker that has the sandbox, and
	// Worker the worker that answers for it. Both are empty for the host of
	// the server.
	Host   string
	Worker string
}

// LogTerminalConnectionStart logs the start of a terminal connection: to a
// shell of the host, or, when sandbox is set, to one in that sandbox.
func (s *Service) LogTerminalConnectionStart(ctx context.Context, userID, username, connectionID, ipAddress string, sandbox *TerminalSandbox) error {
	fields := map[string]string{"connection_id": connectionID}
	if sandbox != nil {
		fields["namespace"] = sandbox.Namespace
		fields["sandbox"] = sandbox.Name
		for key, value := range map[string]string{"image": sandbox.Image, "host": sandbox.Host, "worker": sandbox.Worker} {
			if value != "" {
				fields[key] = value
			}
		}
	}
	details, _ := json.Marshal(fields)
	entry := NewEntry(CategoryTerminal, "connection_start", userID, username).
		WithDetails(string(details)).
		WithIPAddress(ipAddress)
	return s.Log(ctx, entry)
}

// LogTerminalCommand logs a command executed in a terminal connection.
func (s *Service) LogTerminalCommand(ctx context.Context, userID, username, connectionID, command, ipAddress string) error {
	details, _ := json.Marshal(map[string]string{
		"connection_id": connectionID,
		"command":       command,
	})
	entry := NewEntry(CategoryTerminal, "command", userID, username).
		WithDetails(string(details)).
		WithIPAddress(ipAddress)
	return s.Log(ctx, entry)
}

// LogTerminalConnectionEnd logs the end of a terminal connection.
func (s *Service) LogTerminalConnectionEnd(ctx context.Context, userID, username, connectionID, reason, ipAddress string) error {
	details, _ := json.Marshal(map[string]string{
		"connection_id": connectionID,
		"reason":        reason,
	})
	entry := NewEntry(CategoryTerminal, "connection_end", userID, username).
		WithDetails(string(details)).
		WithIPAddress(ipAddress)
	return s.Log(ctx, entry)
}
