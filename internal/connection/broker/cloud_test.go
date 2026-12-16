// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package broker_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// A cloud-held connection gets its token from Dagu Cloud, for one
// repository and the connection's scopes. The token is stored, so another
// process takes it without asking again, while another repository asks.
func TestCloudToken(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	cloud := &fakeCloud{answer: func(_ int, req cloudconn.TokenRequest) (cloudconn.Token, error) {
		return cloudconn.Token{AccessToken: "ghs-" + req.Resource, ExpiresIn: 3600, Account: "acme", AccountID: "42",
			Scopes: []string{"contents:write"}}, nil
	}}

	token, expiresIn, err := f.process(t, cloud.use).Token(f.ctx(t), conn, "Acme/Dags", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "ghs-Acme/Dags", token)
	assert.InDelta(t, time.Hour, expiresIn, float64(time.Minute))
	req := cloud.request(t, 0)
	assert.Equal(t, connection.ProviderGitHub, req.Provider)
	assert.Equal(t, "42", req.AccountID)
	// GitHub gets the repository's name as written; the token serves it
	// in any case.
	assert.Equal(t, "Acme/Dags", req.Resource)
	assert.Contains(t, req.Scopes, "contents:write")
	assert.Equal(t, minTTL, req.MinTTL)

	token, _, err = f.process(t, cloud.use).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "ghs-Acme/Dags", token)
	assert.Equal(t, 1, cloud.calls())
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, "acme", state.Account)

	_, _, err = f.process(t, cloud.use).Token(f.ctx(t), conn, "acme/tools", minTTL)
	require.NoError(t, err)
	assert.Equal(t, 2, cloud.calls())
}

// While the account needs a reconnect, a call that waited for another one
// takes the failure that call recorded instead of asking Dagu Cloud again.
func TestCloudTokenReconnectSharesFailure(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, "no such GitHub account"
		return nil
	})
	require.NoError(t, err)
	cloud := &fakeCloud{hang: true}

	first := make(chan error, 1)
	go func() {
		_, _, err := f.process(t, cloud.use, shortTokenCalls).Token(f.ctx(t), conn, "acme/dags", minTTL)
		first <- err
	}()
	require.Eventually(t, func() bool { return cloud.calls() == 1 }, tokenTimeout, 10*time.Millisecond)
	_, _, err = f.process(t, cloud.use, shortTokenCalls).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.ErrorIs(t, err, broker.ErrRefreshFailed)
	require.ErrorIs(t, <-first, broker.ErrRefreshFailed)
	assert.Equal(t, 1, cloud.calls())
}

// A token serves only the access it was asked for: once the connection's
// access changes, the next request asks Dagu Cloud again, also when the
// caller still holds the connection as it was before the change.
func TestCloudTokenAccessChange(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	ctx := context.Background()
	read, err := f.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		c.Services = []connection.Service{{Name: "repos", Access: connection.AccessRead}}
		return nil
	})
	require.NoError(t, err)
	cloud := &fakeCloud{answer: func(n int, _ cloudconn.TokenRequest) (cloudconn.Token, error) {
		return cloudconn.Token{AccessToken: fmt.Sprintf("ghs-%d", n), ExpiresIn: 3600}, nil
	}}
	broker := f.process(t, cloud.use)

	token, _, err := broker.Token(f.ctx(t), read, "acme/dags", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "ghs-1", token)
	assert.NotContains(t, cloud.request(t, 0).Scopes, "contents:write")

	write, err := f.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		c.Services = []connection.Service{{Name: "repos", Access: connection.AccessWrite}}
		return nil
	})
	require.NoError(t, err)
	token, _, err = broker.Token(f.ctx(t), write, "acme/dags", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "ghs-2", token)
	assert.Contains(t, cloud.request(t, 1).Scopes, "contents:write")

	_, _, err = broker.Token(f.ctx(t), read, "acme/tools", minTTL)
	require.NoError(t, err)
	assert.Contains(t, cloud.request(t, 2).Scopes, "contents:write")
}

// A process without Dagu Cloud, as a run or the coordinator is, hands out
// no token of a connection that Dagu Cloud holds, not even one stored.
func TestCloudTokenWithoutCloud(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	cloud := &fakeCloud{answer: func(int, cloudconn.TokenRequest) (cloudconn.Token, error) {
		return cloudconn.Token{AccessToken: "ghs-1", ExpiresIn: 3600}, nil
	}}
	_, _, err := f.process(t, cloud.use).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.NoError(t, err)

	_, _, err = f.process(t).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.ErrorIs(t, err, cloudconn.ErrNotConnected)
}

// A Dagu Cloud that does not answer in time fails the request, and the
// failure is recorded for the repository like any other.
func TestCloudTokenTimesOut(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	cloud := &fakeCloud{hang: true}

	_, _, err := f.process(t, cloud.use, shortTokenCalls).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.ErrorIs(t, err, broker.ErrRefreshFailed)
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.NotEmpty(t, state.RefreshErrors["acme/dags"].Reason)
}

// Dagu Cloud's refusal of the account marks the connection as needing a
// reconnect. The connection still asks, and the token Dagu Cloud hands out
// once someone reconnects the account in Dagu Console restores it.
func TestCloudTokenReconnect(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	cloud := &fakeCloud{answer: func(n int, _ cloudconn.TokenRequest) (cloudconn.Token, error) {
		if n == 1 {
			return cloudconn.Token{}, &cloudconn.RefusalError{Status: http.StatusNotFound, Code: cloudconn.CodeNotConnected,
				Message: "no such GitHub account"}
		}
		return cloudconn.Token{AccessToken: "ghs-2", ExpiresIn: 3600}, nil
	}}
	changes := newStatusChanges(f)

	_, _, err := f.process(t, cloud.use, changes.record).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, state.Status)
	assert.Contains(t, state.StatusReason, "no such GitHub account")

	token, _, err := f.process(t, cloud.use, changes.record).Token(f.ctx(t), conn, "acme/dags", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "ghs-2", token)
	state, err = f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusConnected, state.Status)

	got := changes.all()
	require.Len(t, got, 2)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, got[0].ConnectionTo)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, got[1].ConnectionFrom)
	assert.Equal(t, connection.TokenStatusConnected, got[1].ConnectionTo)
}

// A refusal of one repository fails the request but leaves the connection
// connected, and a resource that names no repository never reaches Dagu
// Cloud.
func TestCloudTokenRefusals(t *testing.T) {
	t.Parallel()
	f, conn := newCloudFixture(t)
	cloud := &fakeCloud{answer: func(int, cloudconn.TokenRequest) (cloudconn.Token, error) {
		return cloudconn.Token{}, &cloudconn.RefusalError{Status: http.StatusForbidden, Code: cloudconn.CodeResourceNotGranted,
			Message: "the app does not reach acme/private"}
	}}

	_, _, err := f.process(t, cloud.use).Token(f.ctx(t), conn, "acme/private", minTTL)
	require.ErrorIs(t, err, broker.ErrRefreshFailed)
	assert.Contains(t, err.Error(), "acme/private")
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusConnected, state.Status)

	_, _, err = f.process(t, cloud.use).Token(f.ctx(t), conn, "https://github.com/acme/dags", minTTL)
	require.ErrorIs(t, err, connection.ErrInvalid)
	assert.Equal(t, 1, cloud.calls())
}

// newCloudFixture adds a GitHub connection that Dagu Cloud holds, with
// write access to the account's repositories, to a fixture whose OAuth
// endpoint no test reaches.
func newCloudFixture(t *testing.T) (*fixture, *connection.Connection) {
	t.Helper()
	f := newFixture(t, func(http.ResponseWriter, tokenRequest) {
		t.Error("a cloud-held connection asked an OAuth token endpoint")
	})
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace:    "ops",
		Name:         "github-acme",
		Provider:     connection.ProviderGitHub,
		Holder:       connection.HolderCloud,
		CloudAccount: "42",
		Services:     []connection.Service{{Name: "repos", Access: connection.AccessWrite}},
	})
	require.NoError(t, err)
	return f, conn
}

// fakeCloud answers token requests as Dagu Cloud would, with answer, which
// gets each request and its number, counting from 1.
type fakeCloud struct {
	answer func(n int, req cloudconn.TokenRequest) (cloudconn.Token, error)
	// hang makes each request wait until its context ends.
	hang bool

	mu       sync.Mutex
	requests []cloudconn.TokenRequest
}

func (c *fakeCloud) Token(ctx context.Context, req cloudconn.TokenRequest) (cloudconn.Token, error) {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	n := len(c.requests)
	c.mu.Unlock()
	if c.hang {
		<-ctx.Done()
		return cloudconn.Token{}, ctx.Err()
	}
	return c.answer(n, req)
}

// use makes a broker ask c.
func (c *fakeCloud) use(cfg *broker.Config) {
	cfg.Cloud = c
}

func (c *fakeCloud) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func (c *fakeCloud) request(t *testing.T, i int) cloudconn.TokenRequest {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Greater(t, len(c.requests), i)
	return c.requests[i]
}
