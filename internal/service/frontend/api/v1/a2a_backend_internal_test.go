// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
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
		// REST dequeue refuses a run that is still starting.
		{"starting run", mapAbortQueuedDAGRunAPIError("d", "r", &queue.DAGRunNotQueuedError{Status: ir.NotStarted, HasStatus: true}), a2ainbound.ErrNotCancelable},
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

	contend := func(key string) chan error {
		done := make(chan error, 1)
		go func() {
			free, err := m.acquire(ctx, key)
			if err == nil {
				free()
			}
			done <- err
		}()
		return done
	}
	same, other := contend("dag/run"), contend("dag/other")
	select {
	case err := <-other:
		require.NoError(t, err, "an unrelated message is admitted while another is held")
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("an admission of another message waited for an unrelated one")
	}
	select {
	case err := <-same:
		release()
		t.Fatalf("a second admission of the same message finished (%v) while the first holds it", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-same:
		require.NoError(t, err)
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

func TestWithoutDeferredLeavesOnlyComparableParams(t *testing.T) {
	params := []string{"PROMPT=hi", "RUN=${context.run.id}", "DAY=2026-12-08"}
	assert.Equal(t, []string{"PROMPT=hi"}, withoutDeferred(params, []string{"RUN", "DAY"}))
	assert.Equal(t, params, withoutDeferred(params, nil))
	assert.Equal(t, []string{"PROMPT=hi", "RUN=${context.run.id}", "DAY=2026-12-08"}, params, "the input is not modified")
}

func TestDefinitionNameDropsPathAndExtension(t *testing.T) {
	for ref, want := range map[string]string{
		"hello": "hello", "./hello.yaml": "hello", "hello.yml": "hello", "sub/hello.yaml": "sub/hello", "./sub/../hello": "hello",
	} {
		assert.Equal(t, want, definitionName(ref), ref)
	}
}

func TestInvalidParamsHidesTheReason(t *testing.T) {
	got := invalidParams(t.Context(), &Error{HTTPStatus: http.StatusBadRequest, Message: "command failed: cat /srv/private/missing"})
	assert.ErrorIs(t, got, a2ainbound.ErrInvalidParams)
	assert.NotContains(t, got.Error(), "/srv/private")
}
