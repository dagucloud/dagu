// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

const (
	minTTL       = 5 * time.Minute
	tokenTimeout = 30 * time.Second
)

func TestTokenRefreshesExpired(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-2")
	})

	token, expiresIn, err := f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-2", token)
	assert.Greater(t, expiresIn, 55*time.Minute)
	assert.Equal(t, []string{"rt-1"}, f.endpoint.refreshTokens())

	state := f.state(t)
	assert.Equal(t, "rt-2", state.RefreshToken)
	assert.Equal(t, "at-2", state.AccessTokens[""].Token)
	assert.False(t, state.RefreshedAt.IsZero())

	// Another process reads the refreshed token without a refresh.
	token, _, err = f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-2", token)
	assert.Equal(t, 1, f.endpoint.calls())
}

// The minTTL is cut to half of a 10-minute lifetime, so a token with 6
// minutes left serves a 50-minute request and one with 4 minutes does not.
func TestTokenCapsMinTTL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		left      time.Duration
		wantToken string
		wantCalls int
	}{
		{name: "Met", left: 6 * time.Minute, wantToken: "at-1"},
		{name: "Missed", left: 4 * time.Minute, wantToken: "at-2", wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				grantToken(w, "at-2", "rt-1")
			})
			now := time.Now()
			f.update(t, func(st *connection.TokenState) {
				st.AccessTokens[""] = connection.AccessToken{
					Token:     "at-1",
					ExpiresAt: now.Add(tt.left),
					IssuedAt:  now.Add(tt.left - 10*time.Minute),
				}
			})

			token, _, err := f.process(t).Token(f.ctx(t), f.conn, "", 50*time.Minute)
			require.NoError(t, err)
			assert.Equal(t, tt.wantToken, token)
			assert.Equal(t, tt.wantCalls, f.endpoint.calls())
		})
	}
}

// Processes that find a refresh in flight wait for it and take its
// outcome, so the provider receives one request.
func TestConcurrentRefresh(t *testing.T) {
	t.Parallel()
	const processes = 5
	tests := []struct {
		name              string
		callersPerProcess int
		respond           func(http.ResponseWriter)
		check             func(t *testing.T, token string, err error)
	}{
		{
			name:              "Success",
			callersPerProcess: 4,
			respond:           func(w http.ResponseWriter) { grantToken(w, "at-2", "rt-1") },
			check: func(t *testing.T, token string, err error) {
				require.NoError(t, err)
				assert.Equal(t, "at-2", token)
			},
		},
		{
			// A caller that starts after a failure refreshes again, so each
			// process has one caller, which is waiting when the refresh fails.
			name:              "Transient",
			callersPerProcess: 1,
			respond:           func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
			check: func(t *testing.T, _ string, err error) {
				assert.ErrorIs(t, err, broker.ErrRefreshFailed)
				assert.ErrorContains(t, err, "status 503")
			},
		},
		{
			// A provider that limits its rate fails the waiting callers
			// the same way, and leaves the status.
			name:              "RateLimited",
			callersPerProcess: 1,
			respond:           func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
			check: func(t *testing.T, _ string, err error) {
				assert.ErrorIs(t, err, broker.ErrRefreshFailed)
				assert.ErrorContains(t, err, "status 429")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			waits := newWaitCounter(processes - 1)
			f := newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
				waits.waitAll(r.ctx)
				tt.respond(w)
			})

			type result struct {
				token string
				err   error
			}
			results := make(chan result, processes*tt.callersPerProcess)
			var wg sync.WaitGroup
			for range processes {
				b := f.process(t, waits.observe)
				for range tt.callersPerProcess {
					wg.Go(func() {
						token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
						results <- result{token: token, err: err}
					})
				}
			}
			wg.Wait()
			close(results)

			for r := range results {
				tt.check(t, r.token, r.err)
			}
			assert.Equal(t, 1, f.endpoint.calls())
			assert.Equal(t, connection.TokenStatusConnected, f.state(t).Status)
		})
	}
}

// A token endpoint that hangs holds up only its connection's callers.
// Another connection refreshes meanwhile, and the hanging call ends with
// one token call's timeout, failing with its error and leaving the status.
func TestHangingEndpoint(t *testing.T) {
	t.Parallel()

	t.Run("OthersUnaffected", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		f := newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
			select {
			case <-release:
				grantToken(w, "at-3", "rt-3")
			case <-r.ctx.Done():
			}
		})
		conn := f.otherConnection(t, newTokenEndpoint(t, func(w http.ResponseWriter, _ tokenRequest) {
			grantToken(w, "at-2", "rt-2")
		}))

		b := f.process(t)
		hung := make(chan error, 1)
		go func() {
			_, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
			hung <- err
		}()
		require.Eventually(t, func() bool { return f.endpoint.calls() == 1 }, tokenTimeout, 10*time.Millisecond)

		token, _, err := b.Token(f.ctx(t), conn, "", minTTL)
		require.NoError(t, err)
		assert.Equal(t, "at-2", token)
		// The hanging endpoint answers only once released, so its caller
		// is still waiting.
		assert.Empty(t, hung)
		close(release)
		require.NoError(t, <-hung)
	})

	t.Run("TimesOut", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, func(_ http.ResponseWriter, r tokenRequest) { <-r.ctx.Done() })

		_, _, err := f.process(t, shortTokenCalls).Token(f.ctx(t), f.conn, "", minTTL)
		assert.ErrorIs(t, err, broker.ErrRefreshFailed)
		assert.Equal(t, connection.TokenStatusConnected, f.state(t).Status)
	})
}

func TestUnknownResource(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})

	_, _, err := f.process(t).Token(f.ctx(t), f.conn, "https://other.example.com", minTTL)
	assert.ErrorContains(t, err, "does not serve resource")
	assert.Zero(t, f.endpoint.calls())
	assert.Len(t, f.state(t).AccessTokens, 1)
}

// A stored connection of a provider this build does not have, such as
// microsoft, which an earlier build accepted, gets no token, even one it
// holds.
func TestUnknownProviderHasNoToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	conn := *f.conn
	conn.Provider = "microsoft"

	token, _, err := f.process(t).Token(f.ctx(t), &conn, "", minTTL)
	require.ErrorContains(t, err, `provider "microsoft" is not supported`)
	assert.Empty(t, token)
	assert.Zero(t, f.endpoint.calls())
}

// A model connection has no token: neither a token nor a rejection of one
// reads its key, whatever its credential holds.
func TestModelConnectionHasNoToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	ctx := context.Background()
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: "sk-ant-key", Endpoints: map[connection.Protocol]connection.ModelEndpoint{
			connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}}
		return nil
	})
	require.NoError(t, err)

	b := f.process(t, func(cfg *broker.Config) { cfg.CacheTokens = true })
	token, _, err := b.Token(f.ctx(t), conn, "", minTTL)
	require.ErrorIs(t, err, connection.ErrModelConnection)
	assert.Empty(t, token)
	token, _, err = b.Rejected(f.ctx(t), conn, "", "sk-ant-key", minTTL)
	require.ErrorIs(t, err, connection.ErrModelConnection)
	assert.Empty(t, token)
	assert.NotContains(t, err.Error(), "sk-ant-key")
}

// An identity connection has no token, and neither a token nor a rejection
// of one gets one.
func TestIdentityConnectionHasNoToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "vendor-api", Provider: connection.ProviderOIDC, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"},
	})
	require.NoError(t, err)

	b := f.process(t)
	token, _, err := b.Token(f.ctx(t), conn, "", minTTL)
	require.ErrorIs(t, err, connection.ErrIdentityConnection)
	assert.Empty(t, token)
	token, _, err = b.Rejected(f.ctx(t), conn, "", "at-1", minTTL)
	require.ErrorIs(t, err, connection.ErrIdentityConnection)
	assert.Empty(t, token)
	assert.Zero(t, f.endpoint.calls())
}

// ModelKey hands the gateway the stored key with the base URLs and auth
// forms saved with it, and the generation that a rejection names.
func TestModelKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.modelConnection(t, connection.GrantAPIKey, "sk-ant-key")

	got, err := f.process(t).ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, broker.ModelKey{Credential: connection.ModelCredential{Key: "sk-ant-key", Endpoints: anthropicEndpoints}, Generation: 1}, got)
}

// ModelKey fails without a key to send: while the connection is pending or
// needs a reconnect, without a key, with a base URL off its bound hosts,
// and for a connection of another provider.
func TestModelKeyFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// update changes the stored token state of the model connection.
		update  func(*connection.TokenState)
		wantIs  []error
		wantNot error
		wantErr string
	}{
		{
			name:    "Pending",
			update:  func(st *connection.TokenState) { st.Status = connection.TokenStatusPending },
			wantIs:  []error{broker.ErrReconnectRequired},
			wantNot: broker.ErrNeedsAttention,
		},
		{
			name: "NeedsReconnect",
			update: func(st *connection.TokenState) {
				st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, "key_rejected"
			},
			wantIs:  []error{broker.ErrReconnectRequired, broker.ErrNeedsAttention},
			wantErr: "key_rejected",
		},
		{
			// A status of a newer binary, read after a downgrade.
			name:    "UnknownStatus",
			update:  func(st *connection.TokenState) { st.Status = "suspended" },
			wantErr: `connection "model": unknown status "suspended"`,
		},
		{
			name:    "KeyMissing",
			update:  func(st *connection.TokenState) { st.ModelCredential.Key = "" },
			wantIs:  []error{broker.ErrKeyMissing},
			wantErr: `connection "model": the connection has no key`,
		},
		{
			name: "BaseURLOffBoundHosts",
			update: func(st *connection.TokenState) {
				st.ModelCredential.Endpoints = map[connection.Protocol]connection.ModelEndpoint{
					connection.ProtocolAnthropicMessages: {BaseURL: "https://proxy.example.com/v1", Auth: connection.AuthXAPIKey},
				}
			},
			wantErr: `connection "model": the base URL of anthropic-messages is not on one of its bound hosts (api.anthropic.com)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			conn := f.modelConnection(t, connection.GrantAPIKey, "sk-ant-key")
			_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
				tt.update(st)
				return nil
			})
			require.NoError(t, err)

			_, err = f.process(t).ModelKey(f.ctx(t), conn)
			require.Error(t, err)
			for _, target := range tt.wantIs {
				assert.ErrorIs(t, err, target)
			}
			if tt.wantNot != nil {
				assert.NotErrorIs(t, err, tt.wantNot)
			}
			assert.ErrorContains(t, err, tt.wantErr)
			assert.NotContains(t, err.Error(), "sk-ant-key")
			assert.NotContains(t, err.Error(), "/v1")
		})
	}
	t.Run("NotModel", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		_, err := f.process(t).ModelKey(f.ctx(t), f.conn)
		assert.ErrorIs(t, err, connection.ErrNotModelConnection)
	})
}

// However many requests see the key rejected, the status changes once, to
// the one fixed reason, and one change is reported with it; the connection
// then hands out no key.
func TestModelKeyRejected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.modelConnection(t, connection.GrantAPIKey, "sk-ant-key")
	changes := newStatusChanges(f)

	for range 2 {
		require.NoError(t, f.process(t, changes.record).ModelKeyRejected(f.ctx(t), conn, 1))
	}
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, state.Status)
	assert.Equal(t, "the provider rejected the key", state.StatusReason)
	assert.Equal(t, []broker.StatusChange{{
		Connection: conn.Key(), ConnectionID: conn.ID,
		ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect,
		Reason: "the provider rejected the key", KeyRejected: true,
	}}, changes.all())

	_, err = f.process(t).ModelKey(f.ctx(t), conn)
	assert.ErrorIs(t, err, broker.ErrNeedsAttention)
}

// A rejection of a key that a rotation replaced since, named by its older
// generation, leaves the new key's status alone.
func TestModelKeyRejectedAfterRotation(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.modelConnection(t, connection.GrantAPIKey, "sk-ant-old")
	b := f.process(t)
	changes := newStatusChanges(f)

	old, err := b.ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
		st.ModelCredential.Key = "sk-ant-new"
		st.Generation++
		return nil
	})
	require.NoError(t, err)

	require.NoError(t, f.process(t, changes.record).ModelKeyRejected(f.ctx(t), conn, old.Generation))
	got, err := b.ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, "sk-ant-new", got.Credential.Key)
	assert.Empty(t, changes.all())
}

// A connection on a shared key gets the key's own key and generation, and
// a rotation of the key reaches it without a change of the connection.
func TestSharedModelKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	app, conn := f.sharedKeyConnection(t, "sk-ant-old")
	b := f.process(t)

	got, err := b.ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, broker.ModelKey{Credential: connection.ModelCredential{Key: "sk-ant-old", Endpoints: anthropicEndpoints}, Generation: app.Generation}, got)

	rotated, err := f.store.UpdateApp(context.Background(), app.ID, func(a *connection.App) error {
		a.ModelCredential.Key = "sk-ant-new"
		return nil
	})
	require.NoError(t, err)
	got, err = b.ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, broker.ModelKey{Credential: connection.ModelCredential{Key: "sk-ant-new", Endpoints: anthropicEndpoints}, Generation: rotated.Generation}, got)
}

// A 401 to a shared key sets the key invalid, once, in place of the
// connection's status: every connection on the key then gets no key. A
// rejection of a key that a rotation replaced changes nothing.
func TestSharedModelKeyRejected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	app, conn := f.sharedKeyConnection(t, "sk-ant-key")
	changes := newStatusChanges(f)

	require.NoError(t, f.process(t, changes.record).ModelKeyRejected(f.ctx(t), conn, app.Generation-1))
	assert.Empty(t, changes.all(), "a rejection of an earlier key changes nothing")
	for range 2 {
		require.NoError(t, f.process(t, changes.record).ModelKeyRejected(f.ctx(t), conn, app.Generation))
	}
	stored, err := f.store.GetApp(context.Background(), app.ID)
	require.NoError(t, err)
	assert.Equal(t, connection.AppStatusInvalid, stored.Status)
	assert.Equal(t, []broker.StatusChange{{
		Connection: conn.Key(), ConnectionID: conn.ID, App: app.ID,
		AppFrom: connection.AppStatusOK, AppTo: connection.AppStatusInvalid,
		Reason: "the provider rejected the key", KeyRejected: true,
	}}, changes.all())
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.NotEqual(t, connection.TokenStatusNeedsReconnect, state.Status)

	_, err = f.process(t).ModelKey(f.ctx(t), conn)
	assert.ErrorIs(t, err, broker.ErrNeedsAttention)
	assert.NotContains(t, err.Error(), "sk-ant-key")
}

// A connection of the none grant holds no key, so a 401 never changes its
// status, and ModelKey hands out its base URLs alone.
func TestModelKeyRejectedNoKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.modelConnection(t, connection.GrantNone, "")
	changes := newStatusChanges(f)

	require.NoError(t, f.process(t, changes.record).ModelKeyRejected(f.ctx(t), conn, 1))
	got, err := f.process(t).ModelKey(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Empty(t, got.Credential.Key)
	assert.Equal(t, anthropicEndpoints, got.Credential.Endpoints)
	assert.Empty(t, changes.all())
}

func TestInvalidGrantNeedsReconnect(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "refresh token "+r.refreshToken+" was revoked")
	})
	changes := newStatusChanges(f)

	_, _, err := f.process(t, changes.record).Token(f.ctx(t), f.conn, "", minTTL)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.ErrorIs(t, err, broker.ErrNeedsAttention)
	assert.NotContains(t, err.Error(), "rt-1")
	state := f.state(t)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, state.Status)
	assert.Contains(t, state.StatusReason, "invalid_grant")
	assert.NotContains(t, state.StatusReason, "rt-1")

	// The next call fails at once and changes nothing.
	_, _, err = f.process(t, changes.record).Token(f.ctx(t), f.conn, "", minTTL)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.Equal(t, 1, f.endpoint.calls())

	got := changes.all()
	require.Len(t, got, 1)
	assert.Equal(t, f.conn.Key(), got[0].Connection)
	assert.Equal(t, connection.TokenStatusConnected, got[0].ConnectionFrom)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, got[0].ConnectionTo)
	assert.Contains(t, got[0].Reason, "invalid_grant")
	assert.False(t, changes.lockHeld(), "the hook runs after the lock is released")
}

// A provider's error text that echoes the refresh token or the client
// secret, raw or form-encoded, is stored and returned without them.
func TestReasonsRedactSecrets(t *testing.T) {
	t.Parallel()
	const (
		refreshToken = "rt+1/="
		clientSecret = "s+cret/="
	)
	tests := []struct {
		name   string
		status int
		code   string
		stored func(t *testing.T, f *fixture) string
	}{
		{
			name:   "Transient",
			status: http.StatusServiceUnavailable,
			code:   "temporarily_unavailable",
			stored: func(t *testing.T, f *fixture) string { return f.state(t).RefreshErrors[""].Reason },
		},
		{
			name:   "NeedsReconnect",
			status: http.StatusBadRequest,
			code:   "invalid_grant",
			stored: func(t *testing.T, f *fixture) string { return f.state(t).StatusReason },
		},
		{
			name:   "InvalidApp",
			status: http.StatusUnauthorized,
			code:   "invalid_client",
			stored: func(t *testing.T, f *fixture) string { return f.app(t).StatusReason },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
				echo := r.refreshToken + " " + url.QueryEscape(r.refreshToken) + " " +
					r.clientSecret + " " + url.QueryEscape(r.clientSecret)
				tokenError(w, tt.status, tt.code, "refused "+echo)
			})
			f.update(t, func(st *connection.TokenState) { st.RefreshToken = refreshToken })
			_, err := f.store.UpdateApp(context.Background(), f.conn.App, func(app *connection.App) error {
				app.ClientSecret = clientSecret
				return nil
			})
			require.NoError(t, err)

			_, _, err = f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
			require.Error(t, err)
			stored := tt.stored(t, f)
			assert.Contains(t, stored, tt.code)
			for _, secret := range []string{refreshToken, clientSecret} {
				for _, form := range []string{secret, url.QueryEscape(secret)} {
					assert.NotContains(t, stored, form)
					assert.NotContains(t, err.Error(), form)
				}
			}
		})
	}
}

// A status hook may ask the same broker for a token that needs a refresh:
// the hook runs after the call has given up its turn at the gate, so the
// nested call does not wait for the call that runs the hook.
func TestStatusHookCallsBroker(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
		if r.refreshToken == "rt-1" {
			tokenError(w, http.StatusBadRequest, "invalid_grant", "")
			return
		}
		grantToken(w, "at-2", "rt-2")
	})
	var b *broker.Broker
	nested := make(chan string, 1)
	b = f.process(t, func(cfg *broker.Config) {
		cfg.OnStatusChange = func(ctx context.Context, _ broker.StatusChange) {
			// A reconnect leaves an expired token, so the nested call
			// refreshes through the gate.
			f.update(t, func(st *connection.TokenState) {
				st.Status = connection.TokenStatusConnected
				st.Generation++
				st.RefreshToken = "rt-2"
			})
			ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
			defer cancel()
			token, _, err := b.Token(ctx, f.conn, "", minTTL)
			assert.NoError(t, err)
			nested <- token
		}
	})

	_, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.Equal(t, "at-2", <-nested)
}

// The provider refuses the refresh token while another host rotates it.
func TestInvalidGrantRetriesRotated(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// onRetry runs when the provider receives the rotated token.
		onRetry   func(t *testing.T, f *fixture, w http.ResponseWriter)
		wantToken string
	}{
		{
			name:      "Success",
			onRetry:   func(_ *testing.T, _ *fixture, w http.ResponseWriter) { grantToken(w, "at-2", "rt-2") },
			wantToken: "at-2",
		},
		{
			// A reconnect lands while the retry fails too. The reconnect
			// wins, and its token is returned.
			name: "Reconnected",
			onRetry: func(t *testing.T, f *fixture, w http.ResponseWriter) {
				f.update(t, func(st *connection.TokenState) {
					st.Generation++
					st.RefreshToken = "rt-new"
					st.AccessTokens[""] = connection.AccessToken{Token: "reconnected", ExpiresAt: time.Now().Add(time.Hour)}
				})
				tokenError(w, http.StatusBadRequest, "invalid_grant", "")
			},
			wantToken: "reconnected",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
				if r.refreshToken == "rt-1" {
					f.update(t, func(st *connection.TokenState) { st.RefreshToken = "rt-2" })
					tokenError(w, http.StatusBadRequest, "invalid_grant", "")
					return
				}
				tt.onRetry(t, f, w)
			})

			token, _, err := f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
			require.NoError(t, err)
			assert.Equal(t, tt.wantToken, token)
			assert.Equal(t, []string{"rt-1", "rt-2"}, f.endpoint.refreshTokens())
			assert.Equal(t, connection.TokenStatusConnected, f.state(t).Status)
		})
	}
}

func TestInvalidClient(t *testing.T) {
	t.Parallel()

	t.Run("MarksApp", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
			tokenError(w, http.StatusUnauthorized, "invalid_client", "")
		})
		changes := newStatusChanges(f)

		_, _, err := f.process(t, changes.record).Token(f.ctx(t), f.conn, "", minTTL)
		require.ErrorIs(t, err, broker.ErrReconnectRequired)
		assert.ErrorIs(t, err, broker.ErrNeedsAttention)
		assert.Equal(t, connection.AppStatusInvalid, f.app(t).Status)

		_, _, err = f.process(t, changes.record).Token(f.ctx(t), f.conn, "", minTTL)
		require.ErrorIs(t, err, broker.ErrReconnectRequired)
		assert.Equal(t, 1, f.endpoint.calls())

		got := changes.all()
		require.Len(t, got, 1)
		assert.Equal(t, f.conn.App, got[0].App)
		assert.Equal(t, connection.AppStatusOK, got[0].AppFrom)
		assert.Equal(t, connection.AppStatusInvalid, got[0].AppTo)
		assert.Empty(t, got[0].ConnectionTo)
	})

	t.Run("RetriesChangedClient", func(t *testing.T) {
		t.Parallel()
		var f *fixture
		f = newFixture(t, func(w http.ResponseWriter, r tokenRequest) {
			switch r.clientSecret {
			case "secret":
				_, err := f.store.UpdateApp(r.ctx, f.conn.App, func(app *connection.App) error {
					app.ClientSecret = "new-secret"
					return nil
				})
				assert.NoError(t, err)
				tokenError(w, http.StatusUnauthorized, "invalid_client", "")
			case "new-secret":
				grantToken(w, "at-2", "rt-1")
			default:
				tokenError(w, http.StatusUnauthorized, "invalid_client", "")
			}
		})

		token, _, err := f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
		require.NoError(t, err)
		assert.Equal(t, "at-2", token)
		assert.Equal(t, []string{"secret", "new-secret"}, f.endpoint.clientSecrets())
		assert.Equal(t, connection.AppStatusOK, f.app(t).Status)
	})
}

// Writes that land during a refresh decide what the refresh keeps.
func TestConcurrentWrite(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(t *testing.T, f *fixture)
		check func(t *testing.T, f *fixture, token string, err error)
	}{
		{
			name: "Reconnect",
			write: func(t *testing.T, f *fixture) {
				f.update(t, func(st *connection.TokenState) {
					st.Generation++
					st.RefreshToken = "rt-new"
					st.AccessTokens[""] = connection.AccessToken{Token: "reconnected", ExpiresAt: time.Now().Add(time.Hour)}
				})
			},
			check: func(t *testing.T, f *fixture, token string, err error) {
				require.NoError(t, err)
				assert.Equal(t, "reconnected", token)
				state := f.state(t)
				assert.Equal(t, "reconnected", state.AccessTokens[""].Token)
				assert.Equal(t, "rt-new", state.RefreshToken)
			},
		},
		{
			name: "Session",
			write: func(t *testing.T, f *fixture) {
				f.update(t, func(st *connection.TokenState) {
					st.Session = &connection.Session{ID: "s-1", Phase: connection.SessionPhaseWaiting}
				})
			},
			check: func(t *testing.T, f *fixture, token string, err error) {
				require.NoError(t, err)
				assert.Equal(t, "at-2", token)
				state := f.state(t)
				require.NotNil(t, state.Session)
				assert.Equal(t, "s-1", state.Session.ID)
				assert.Equal(t, "rt-2", state.RefreshToken)
			},
		},
		{
			name: "Remove",
			write: func(t *testing.T, f *fixture) {
				assert.NoError(t, f.store.Delete(context.Background(), f.conn.Key()))
			},
			check: func(t *testing.T, _ *fixture, _ string, err error) {
				assert.ErrorIs(t, err, connection.ErrNotFound)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				tt.write(t, f)
				grantToken(w, "at-2", "rt-2")
			})

			token, _, err := f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
			tt.check(t, f, token, err)
		})
	}
}

// A refresh that the provider accepted is saved, so its rotated refresh
// token is kept, unless another holder rotated the token since.
func TestRefreshKeepsAcceptedResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		lockLost bool
		// access is the access token the provider grants with rt-2.
		access string
		// during runs while the provider handles the refresh.
		during      func(t *testing.T, f *fixture, cancel context.CancelFunc)
		wantRefresh string
		// wantToken, when set, is the token the call returns.
		wantToken string
		wantErr   bool
	}{
		{
			name:        "CallerCanceled",
			access:      "at-2",
			during:      func(_ *testing.T, _ *fixture, cancel context.CancelFunc) { cancel() },
			wantRefresh: "rt-2",
		},
		{
			name:        "LockLost",
			lockLost:    true,
			access:      "at-2",
			during:      func(*testing.T, *fixture, context.CancelFunc) {},
			wantRefresh: "rt-2",
			wantToken:   "at-2",
		},
		{
			name:        "EmptyAccessToken",
			during:      func(*testing.T, *fixture, context.CancelFunc) {},
			wantRefresh: "rt-2",
			wantErr:     true,
		},
		{
			name:     "LockLostAfterRotation",
			lockLost: true,
			access:   "at-2",
			during: func(t *testing.T, f *fixture, _ context.CancelFunc) {
				f.update(t, func(st *connection.TokenState) { st.RefreshToken = "rt-other" })
			},
			wantRefresh: "rt-other",
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				tt.during(t, f, cancel)
				grantToken(w, tt.access, "rt-2")
			})
			var opts []func(*broker.Config)
			if tt.lockLost {
				opts = append(opts, loseLocks)
			}

			token, _, err := f.process(t, opts...).Token(ctx, f.conn, "", minTTL)
			switch {
			case tt.wantErr:
				assert.Error(t, err)
			case tt.wantToken != "":
				require.NoError(t, err)
				assert.Equal(t, tt.wantToken, token)
			}
			assert.Equal(t, tt.wantRefresh, f.state(t).RefreshToken)
		})
	}
}

func TestFailsAtOnce(t *testing.T) {
	t.Parallel()
	// needsAttention marks the states that send connection.needs_attention.
	tests := []struct {
		name           string
		setup          func(t *testing.T, f *fixture)
		needsAttention bool
	}{
		{
			name: "Pending",
			setup: func(t *testing.T, f *fixture) {
				f.update(t, func(st *connection.TokenState) { st.Status = connection.TokenStatusPending })
			},
		},
		{
			name: "NeedsReconnect",
			setup: func(t *testing.T, f *fixture) {
				f.update(t, func(st *connection.TokenState) { st.Status = connection.TokenStatusNeedsReconnect })
			},
			needsAttention: true,
		},
		{
			name: "InvalidApp",
			setup: func(t *testing.T, f *fixture) {
				_, err := f.store.UpdateApp(context.Background(), f.conn.App, func(app *connection.App) error {
					app.Status = connection.AppStatusInvalid
					return nil
				})
				require.NoError(t, err)
			},
			needsAttention: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				grantToken(w, "at-2", "rt-1")
			})
			tt.setup(t, f)

			_, _, err := f.process(t).Token(f.ctx(t), f.conn, "", minTTL)
			assert.ErrorIs(t, err, broker.ErrReconnectRequired)
			assert.Equal(t, tt.needsAttention, errors.Is(err, broker.ErrNeedsAttention))
			assert.Zero(t, f.endpoint.calls())
		})
	}
}

// A rejection of the stored token refreshes it, unless the token was
// obtained under a minute ago.
func TestRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		rejected string
		// age is how long ago the stored token was obtained, zero when
		// unknown.
		age       time.Duration
		wantToken string
		wantCalls int
	}{
		{name: "Stored", rejected: "at-1", wantToken: "at-2", wantCalls: 1},
		{name: "Older", rejected: "at-0", wantToken: "at-1"},
		{name: "Recent", rejected: "at-1", age: 10 * time.Second, wantToken: "at-1"},
		{name: "PastFloor", rejected: "at-1", age: 2 * time.Minute, wantToken: "at-2", wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				grantToken(w, "at-2", "rt-1")
			})
			f.update(t, func(st *connection.TokenState) {
				now := time.Now()
				at := connection.AccessToken{Token: "at-1", ExpiresAt: now.Add(time.Hour)}
				if tt.age > 0 {
					at.IssuedAt = now.Add(-tt.age)
				}
				st.AccessTokens[""] = at
			})
			b := f.process(t, cacheTokens)
			token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
			require.NoError(t, err)
			require.Equal(t, "at-1", token)

			token, _, err = b.Rejected(f.ctx(t), f.conn, "", tt.rejected, minTTL)
			require.NoError(t, err)
			assert.Equal(t, tt.wantToken, token)
			assert.Equal(t, tt.wantCalls, f.endpoint.calls())
		})
	}
}

// A server that refuses every token causes one refresh, and another only
// once the refreshed token is a minute old.
func TestRejectedRefreshFloor(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	b := f.process(t, cacheTokens)
	token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
	require.NoError(t, err)
	require.Equal(t, "at-2", token)
	require.Equal(t, 1, f.endpoint.calls())

	for range 3 {
		token, _, err = b.Rejected(f.ctx(t), f.conn, "", "at-2", minTTL)
		require.NoError(t, err)
		assert.Equal(t, "at-2", token)
	}
	assert.Equal(t, 1, f.endpoint.calls())

	f.update(t, func(st *connection.TokenState) {
		at := st.AccessTokens[""]
		at.IssuedAt = time.Now().Add(-2 * time.Minute)
		st.AccessTokens[""] = at
	})
	// The refresh returns the rejected token again, which is new now, so
	// the call hands it out rather than failing the refresh.
	token, _, err = b.Rejected(f.ctx(t), f.conn, "", "at-2", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-2", token)
	assert.Equal(t, 2, f.endpoint.calls())
}

// A rejected token obtained under a minute ago that runs low refreshes, as
// it does on any request.
func TestRejectedRecentExpiring(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	f.update(t, func(st *connection.TokenState) {
		now := time.Now()
		st.AccessTokens[""] = connection.AccessToken{Token: "at-1", ExpiresAt: now.Add(10 * time.Second), IssuedAt: now.Add(-30 * time.Second)}
	})
	token, _, err := f.process(t).Rejected(f.ctx(t), f.conn, "", "at-1", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-2", token)
	assert.Equal(t, 1, f.endpoint.calls())
}

// A run process stops serving a cached token once a resource rejected it.
func TestRejectedLeavesCache(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
		grantToken(w, "at-2", "rt-1")
	})
	f.update(t, func(st *connection.TokenState) {
		st.AccessTokens[""] = connection.AccessToken{Token: "at-1", ExpiresAt: time.Now().Add(time.Hour)}
	})
	b := f.process(t, cacheTokens)
	token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
	require.NoError(t, err)
	require.Equal(t, "at-1", token)

	// Another process stored a newer token.
	f.update(t, func(st *connection.TokenState) {
		st.AccessTokens[""] = connection.AccessToken{Token: "at-3", ExpiresAt: time.Now().Add(time.Hour)}
	})
	token, _, err = b.Rejected(f.ctx(t), f.conn, "", "at-1", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-3", token)
	token, _, err = b.Token(f.ctx(t), f.conn, "", minTTL)
	require.NoError(t, err)
	assert.Equal(t, "at-3", token)
	assert.Zero(t, f.endpoint.calls())
}

// A run process caches the token it holds. Any other process reads the
// token state on each call, so it sees a reconnect at once.
func TestTokenAfterReconnect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		cache     bool
		wantToken string
	}{
		{name: "Uncached", wantToken: "reconnected"},
		{name: "Cached", cache: true, wantToken: "at-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				grantToken(w, "at-2", "rt-1")
			})
			var opts []func(*broker.Config)
			if tt.cache {
				opts = append(opts, cacheTokens)
			}
			b := f.process(t, opts...)
			token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
			require.NoError(t, err)
			require.Equal(t, "at-2", token)

			f.update(t, func(st *connection.TokenState) {
				st.Generation++
				st.AccessTokens[""] = connection.AccessToken{Token: "reconnected", ExpiresAt: time.Now().Add(time.Hour)}
			})
			token, _, err = b.Token(f.ctx(t), f.conn, "", minTTL)
			require.NoError(t, err)
			assert.Equal(t, tt.wantToken, token)
		})
	}
}

// Three calls read the token state once each without the cache, and with
// it only on the first, before and while it holds the lock.
func TestTokenStateReads(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		cache     bool
		wantReads int32
	}{
		{name: "Uncached", wantReads: 5},
		{name: "Cached", cache: true, wantReads: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(w http.ResponseWriter, _ tokenRequest) {
				grantToken(w, "at-2", "rt-1")
			})
			var reads atomic.Int32
			b := f.process(t, func(cfg *broker.Config) {
				cfg.CacheTokens = tt.cache
				cfg.Store = countingStore{Store: cfg.Store, reads: &reads}
			})

			for range 3 {
				token, _, err := b.Token(f.ctx(t), f.conn, "", minTTL)
				require.NoError(t, err)
				assert.Equal(t, "at-2", token)
			}
			assert.Equal(t, tt.wantReads, reads.Load())
			assert.Equal(t, 1, f.endpoint.calls())
		})
	}
}

type fixture struct {
	cfg      *config.Config
	endpoint *tokenEndpoint
	// store is a process of its own that tests write through.
	store connection.Store
	conn  *connection.Connection
}

// newFixture returns a connected connection of namespace ops whose access
// token expired, with refresh token rt-1, on an app whose token endpoint
// answers with respond.
func newFixture(t *testing.T, respond func(http.ResponseWriter, tokenRequest)) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{
		cfg:      &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}},
		endpoint: newTokenEndpoint(t, respond),
	}
	_, err := namespaceregistry.New(f.cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	stores := file.NewServerStores(f.cfg)
	s, err := stores.ConnectionStore()
	require.NoError(t, err)
	f.store = s

	app, err := f.store.CreateApp(ctx, &connection.App{
		Name:         "Example",
		Provider:     connection.ProviderOAuth2,
		Kind:         connection.AppKindBYO,
		ClientID:     "client",
		ClientSecret: "secret",
		ClientType:   connection.ClientTypeWeb,
		Endpoints:    &connection.Endpoints{Token: f.endpoint.url},
		// The endpoint reads the secret from the form.
		TokenAuth: connection.TokenAuthPost,
	})
	require.NoError(t, err)
	f.conn, err = f.store.Create(ctx, &connection.Connection{
		Workspace: "ops",
		Name:      "work",
		Provider:  connection.ProviderOAuth2,
		App:       app.ID,
		Grant:     connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	f.update(t, func(st *connection.TokenState) {
		now := time.Now()
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.RefreshToken = "rt-1"
		st.AccessTokens = map[string]connection.AccessToken{
			"": {Token: "at-1", ExpiresAt: now.Add(-time.Minute), IssuedAt: now.Add(-time.Hour)},
		}
	})
	return f
}

// anthropicEndpoints is where the fixture's model connection sends its key.
var anthropicEndpoints = map[connection.Protocol]connection.ModelEndpoint{
	connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
}

// modelConnection adds a connected model connection of grant on the
// anthropic preset, with key and generation 1. A none connection is on
// the vllm preset, which a local model serves.
func (f *fixture) modelConnection(t *testing.T, grant connection.Grant, key string) *connection.Connection {
	t.Helper()
	ctx := context.Background()
	preset := "anthropic"
	if grant == connection.GrantNone {
		preset = "vllm"
	}
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "model", Provider: connection.ProviderModel, Grant: grant,
		Model: &connection.ModelSettings{Preset: preset, Protocols: connection.ModelProtocols(anthropicEndpoints)},
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.Generation = connection.TokenStatusConnected, 1
		st.ModelCredential = &connection.ModelCredential{Key: key, Endpoints: anthropicEndpoints}
		return nil
	})
	require.NoError(t, err)
	return conn
}

// sharedKeyConnection adds a shared key with key on the anthropic preset,
// and a connection on it in ops.
func (f *fixture) sharedKeyConnection(t *testing.T, key string) (*connection.App, *connection.Connection) {
	t.Helper()
	ctx := context.Background()
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "anthropic-team", Provider: connection.ProviderModel,
		Model:           &connection.ModelSettings{Preset: "anthropic", Protocols: connection.ModelProtocols(anthropicEndpoints)},
		ModelCredential: &connection.ModelCredential{Key: key, Endpoints: anthropicEndpoints},
	})
	require.NoError(t, err)
	conn := &connection.Connection{Workspace: "ops", Name: app.Name, Provider: connection.ProviderModel, App: app.ID, Grant: connection.GrantAPIKey}
	conn.UseSharedKey(app)
	conn, err = f.store.Create(ctx, conn)
	require.NoError(t, err)
	return app, conn
}

// process returns a broker as another process on the host has it, with
// its own store, locks, and cache.
func (f *fixture) process(t *testing.T, opts ...func(*broker.Config)) *broker.Broker {
	t.Helper()
	stores := file.NewServerStores(f.cfg)
	s, err := stores.ConnectionStore()
	require.NoError(t, err)
	cfg := broker.Config{Store: s, Locks: stores.ConnectionLocks()}
	for _, opt := range opts {
		opt(&cfg)
	}
	b, err := broker.New(cfg)
	require.NoError(t, err)
	return b
}

func (f *fixture) ctx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), tokenTimeout)
	t.Cleanup(cancel)
	return ctx
}

// update writes the token state. Token endpoints call it too, so it does
// not stop the test.
func (f *fixture) update(t *testing.T, fn func(*connection.TokenState)) {
	t.Helper()
	_, err := f.store.UpdateTokenState(context.Background(), f.conn, func(st *connection.TokenState) error {
		fn(st)
		return nil
	})
	assert.NoError(t, err)
}

func (f *fixture) state(t *testing.T) *connection.TokenState {
	t.Helper()
	state, err := f.store.TokenState(context.Background(), f.conn)
	require.NoError(t, err)
	return state
}

func (f *fixture) app(t *testing.T) *connection.App {
	t.Helper()
	app, err := f.store.GetApp(context.Background(), f.conn.App)
	require.NoError(t, err)
	return app
}

// otherConnection adds connection other to the fixture's store, on its own
// app that refreshes at endpoint, connected with an expired token.
func (f *fixture) otherConnection(t *testing.T, endpoint *tokenEndpoint) *connection.Connection {
	t.Helper()
	ctx := context.Background()
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "Other", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO, ClientID: "client",
		ClientSecret: "secret", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Token: endpoint.url}, TokenAuth: connection.TokenAuthPost,
	})
	require.NoError(t, err)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "other", Provider: connection.ProviderOAuth2, App: app.ID, Grant: connection.GrantAuthorizationCode,
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.RefreshToken = "rt-1"
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "at-1", ExpiresAt: time.Now().Add(-time.Minute)}}
		return nil
	})
	require.NoError(t, err)
	return conn
}

func cacheTokens(cfg *broker.Config) {
	cfg.CacheTokens = true
}

// tokenEndpoint is a provider's token endpoint that answers refreshes.
type tokenEndpoint struct {
	url      string
	mu       sync.Mutex
	requests []tokenRequest
}

type tokenRequest struct {
	ctx          context.Context
	refreshToken string
	clientSecret string
}

func newTokenEndpoint(t *testing.T, respond func(http.ResponseWriter, tokenRequest)) *tokenEndpoint {
	t.Helper()
	e := &tokenEndpoint{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("grant_type") != "refresh_token" {
			http.Error(w, "unexpected grant", http.StatusBadRequest)
			return
		}
		req := tokenRequest{ctx: r.Context(), refreshToken: r.FormValue("refresh_token"), clientSecret: r.FormValue("client_secret")}
		e.mu.Lock()
		e.requests = append(e.requests, req)
		e.mu.Unlock()
		respond(w, req)
	}))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

func (e *tokenEndpoint) refreshTokens() []string {
	return e.collect(func(r tokenRequest) string { return r.refreshToken })
}

func (e *tokenEndpoint) clientSecrets() []string {
	return e.collect(func(r tokenRequest) string { return r.clientSecret })
}

func (e *tokenEndpoint) collect(field func(tokenRequest) string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.requests))
	for _, r := range e.requests {
		out = append(out, field(r))
	}
	return out
}

func (e *tokenEndpoint) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.requests)
}

func grantToken(w http.ResponseWriter, access, refresh string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    3600,
	})
}

func tokenError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
}

// waitCounter lets a token endpoint answer only once the given number of
// callers wait for the lock its refresh holds.
type waitCounter struct {
	want       int32
	waiting    atomic.Int32
	allWaiting chan struct{}
}

func newWaitCounter(want int) *waitCounter {
	return &waitCounter{want: int32(want), allWaiting: make(chan struct{})}
}

func (c *waitCounter) observe(cfg *broker.Config) {
	cfg.Locks = observedLocks{Locks: cfg.Locks, counter: c}
}

func (c *waitCounter) waitAll(ctx context.Context) {
	select {
	case <-c.allWaiting:
	case <-ctx.Done():
	}
}

type observedLocks struct {
	connection.Locks
	counter *waitCounter
}

func (l observedLocks) WaitUnlocked(ctx context.Context, key connection.Key) error {
	if l.counter.waiting.Add(1) == l.counter.want {
		close(l.counter.allWaiting)
	}
	return l.Locks.WaitUnlocked(ctx, key)
}

// shortTokenCalls gives a process locks whose stale threshold bounds each
// of its token calls at one second.
func shortTokenCalls(cfg *broker.Config) {
	cfg.Locks = shortLocks{Locks: cfg.Locks}
}

type shortLocks struct {
	connection.Locks
}

func (shortLocks) StaleThreshold() time.Duration { return 2 * time.Second }

var errLockLost = errors.New("lock lost")

// loseLocks gives a process locks that report themselves lost before each
// write, as after renewals failed.
func loseLocks(cfg *broker.Config) {
	cfg.Locks = lostLocks{Locks: cfg.Locks}
}

type lostLocks struct {
	connection.Locks
}

func (l lostLocks) TryLock(ctx context.Context, key connection.Key) (connection.Lock, error) {
	lock, err := l.Locks.TryLock(ctx, key)
	if err != nil {
		return nil, err
	}
	return lostLock{Lock: lock}, nil
}

type lostLock struct {
	connection.Lock
}

func (lostLock) Held() error { return errLockLost }

type countingStore struct {
	connection.Store
	reads *atomic.Int32
}

func (s countingStore) TokenState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	s.reads.Add(1)
	return s.Store.TokenState(ctx, conn)
}

// statusChanges records reported status changes, and whether the
// connection's lock was still held when each was reported.
type statusChanges struct {
	locks   connection.Locks
	mu      sync.Mutex
	changes []broker.StatusChange
	held    bool
}

func newStatusChanges(f *fixture) *statusChanges {
	return &statusChanges{locks: file.NewServerStores(f.cfg).ConnectionLocks()}
}

func (c *statusChanges) record(cfg *broker.Config) {
	cfg.OnStatusChange = func(ctx context.Context, change broker.StatusChange) {
		lock, err := c.locks.TryLock(ctx, change.Connection)
		if err == nil {
			lock.Unlock()
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.changes = append(c.changes, change)
		c.held = c.held || errors.Is(err, connection.ErrLocked)
	}
}

func (c *statusChanges) all() []broker.StatusChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]broker.StatusChange(nil), c.changes...)
}

func (c *statusChanges) lockHeld() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
