// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/a2ainbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCancelErrorMapping(t *testing.T) {
	boom := errors.New("disk failure")
	tests := []struct {
		name string
		in   error
		want error
	}{
		{"not found", &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound}, a2ainbound.ErrTaskNotFound},
		{"forbidden", &Error{HTTPStatus: http.StatusForbidden, Code: api.ErrorCodeForbidden}, a2ainbound.ErrTaskNotFound},
		{"conflict", &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict}, a2ainbound.ErrNotCancelable},
		{"not running", &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeNotRunning}, a2ainbound.ErrNotCancelable},
		{"not queued", &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: "DAGRun status is not queued: running"}, a2ainbound.ErrNotCancelable},
		{"other bad request", &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: "x"}, nil},
		{"unavailable", &Error{HTTPStatus: http.StatusServiceUnavailable}, nil},
		{"plain error", boom, boom},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := cancelError(tc.in)
			if tc.want == nil {
				assert.Equal(t, tc.in, got)
				assert.NotErrorIs(t, got, a2ainbound.ErrTaskNotFound)
				assert.NotErrorIs(t, got, a2ainbound.ErrNotCancelable)
				return
			}
			assert.ErrorIs(t, got, tc.want)
		})
	}
}

func TestA2AAdmissionsSerializeAndRelease(t *testing.T) {
	m := &a2aAdmissions{held: map[string]*a2aHold{}}
	ctx := t.Context()
	release, err := m.acquire(ctx, "dag/run")
	require.NoError(t, err)

	entered := make(chan struct{})
	go func() {
		defer close(entered)
		if again, err := m.acquire(ctx, "dag/run"); err == nil {
			again()
		}
	}()
	other := make(chan struct{})
	go func() {
		defer close(other)
		if free, err := m.acquire(ctx, "dag/other"); err == nil {
			free()
		}
	}()
	select {
	case <-other:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("an admission of another message waited for an unrelated one")
	}
	select {
	case <-entered:
		release()
		t.Fatal("a second admission of the same message entered while the first holds it")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the second admission never entered after the first released")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Empty(t, m.held, "released keys leave no entry behind")
}

func TestA2AAdmissionsStopWaitingWithTheContext(t *testing.T) {
	m := &a2aAdmissions{held: map[string]*a2aHold{}}
	release, err := m.acquire(t.Context(), "dag/run")
	require.NoError(t, err)
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := m.acquire(ctx, "dag/run")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled waiter kept waiting")
	}
}
