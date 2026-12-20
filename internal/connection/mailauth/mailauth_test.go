// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mailauth_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailbox"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
)

// fakeSource hands out at-1 until a token is reported, and at-2 after,
// recording each report.
type fakeSource struct {
	conn *connection.Connection

	mu       sync.Mutex
	rejected []string
}

func (s *fakeSource) Connection(context.Context, string) (*connection.Connection, error) {
	return s.conn, nil
}

func (s *fakeSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rejected) > 0 {
		return "at-2", time.Hour, nil
	}
	return "at-1", time.Hour, nil
}

func (s *fakeSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return "at-2", time.Hour, nil
}

func (s *fakeSource) reports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

func resolve(t *testing.T, boundHosts ...string) (*mailauth.Token, *fakeSource) {
	t.Helper()
	source := &fakeSource{conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: boundHosts}}
	token, err := mailauth.Resolve(context.Background(), source, "work")
	require.NoError(t, err)
	return token, source
}

// A sign-in whose token the server rejects reports that token once and
// signs in again with the token the source returns; a second rejection, or
// any other failure, is returned, showing no token even when the server
// echoes it.
func TestDo(t *testing.T) {
	t.Parallel()
	errDown := errors.New("connection refused")
	tests := []struct {
		name        string
		failures    map[string]error
		wantTokens  []string
		wantReports []string
		wantErr     error
	}{
		{name: "Accepted", wantTokens: []string{"at-1"}},
		{
			name:        "Refreshed",
			failures:    map[string]error{"at-1": mailer.ErrTokenRejected},
			wantTokens:  []string{"at-1", "at-2"},
			wantReports: []string{"at-1"},
		},
		{
			name:        "RejectedAgain",
			failures:    map[string]error{"at-1": mailer.ErrTokenRejected, "at-2": mailer.ErrTokenRejected},
			wantTokens:  []string{"at-1", "at-2"},
			wantReports: []string{"at-1"},
			wantErr:     mailer.ErrTokenRejected,
		},
		{name: "OtherFailure", failures: map[string]error{"at-1": errDown}, wantTokens: []string{"at-1"}, wantErr: errDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			auth, source := resolve(t)
			var masked []string
			auth.SetMask(func(values ...string) { masked = append(masked, values...) })

			var sent []string
			err := auth.Do(ctx, func() error {
				token, err := auth.Fetch(ctx)
				require.NoError(t, err)
				sent = append(sent, token.AccessToken)
				if failure := tt.failures[token.AccessToken]; failure != nil {
					return fmt.Errorf("authentication failed for %s: %w", token.AccessToken, failure)
				}
				return nil
			})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, "authentication failed for ***: "+tt.wantErr.Error(), err.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantTokens, sent)
			assert.Equal(t, tt.wantReports, source.reports())
			assert.Equal(t, tt.wantTokens, masked)
		})
	}
}

// An SMTP server on a bound host with a verified certificate signs in with
// the token, over TLS on port 465 and STARTTLS elsewhere unless the config
// names a mode. Any other server receives no token.
func TestSignSMTP(t *testing.T) {
	t.Parallel()
	auth, _ := resolve(t, "smtp.example.com")
	tests := []struct {
		name         string
		cfg          mailer.Config
		wantSecurity string
		wantErr      string
	}{
		{name: "ImplicitTLS", cfg: mailer.Config{Host: "smtp.example.com", Port: "465"}, wantSecurity: mailer.SecurityTLS},
		{name: "Submission", cfg: mailer.Config{Host: "smtp.example.com", Port: "587"}, wantSecurity: mailer.SecurityStartTLS},
		{name: "NamedMode", cfg: mailer.Config{Host: "smtp.example.com", Port: "465", Security: mailer.SecurityStartTLS}, wantSecurity: mailer.SecurityStartTLS},
		{name: "Unbound", cfg: mailer.Config{Host: "smtp.other.com", Port: "587"}, wantErr: `connection "work": the token is sent only to the connection's bound hosts, and SMTP server smtp.other.com:587 is not one`},
		{name: "Unverified", cfg: mailer.Config{Host: "smtp.example.com", Port: "587", SkipTLSVerify: true}, wantErr: "whose certificate is verified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := auth.SignSMTP(tt.cfg)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantSecurity, cfg.Security)
			token, err := cfg.Token(context.Background())
			require.NoError(t, err)
			assert.Equal(t, "at-1", token.AccessToken)
		})
	}
}

// A pinned certificate is not a verified one, so the IMAP server receives
// no token.
func TestCheckIMAP(t *testing.T) {
	t.Parallel()
	auth, _ := resolve(t, "imap.example.com")
	require.NoError(t, auth.CheckIMAP(mailbox.Server{Host: "imap.example.com", Port: "993"}))
	require.ErrorContains(t, auth.CheckIMAP(mailbox.Server{Host: "imap.example.com", Port: "993", TLSCertSHA256: "ab"}), "whose certificate is verified")
	require.ErrorContains(t, auth.CheckIMAP(mailbox.Server{Host: "imap.example.com", Port: "143"}), "IMAP server imap.example.com:143 is not one")
}

// Mail takes a connection whose one token serves mail. An mcp
// connection's token is for its MCP server, and a model connection has
// none.
func TestAccepts(t *testing.T) {
	t.Parallel()
	assert.True(t, mailauth.Accepts(connection.ProviderGoogle))
	assert.True(t, mailauth.Accepts(connection.ProviderOAuth2))
	for _, provider := range []connection.Provider{connection.ProviderMCP, connection.ProviderModel} {
		assert.False(t, mailauth.Accepts(provider), provider)
	}
}

type scriptedSource struct {
	conn *connection.Connection

	tokenFn    func() (string, error)
	rejectedFn func(rejected string) (string, error)
}

func (s *scriptedSource) Connection(context.Context, string) (*connection.Connection, error) {
	return s.conn, nil
}

func (s *scriptedSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	tok, err := s.tokenFn()
	return tok, time.Hour, err
}

func (s *scriptedSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	tok, err := s.rejectedFn(token)
	return tok, time.Hour, err
}

func TestDo_RedactsOverlappingTokensLongestFirst(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	t.Run("LongerTokenSharingEarlierPrefix", func(t *testing.T) {
		t.Parallel()

		tokens := []string{"at-1", "at-1-secret-tail"}
		var idx int
		src := &scriptedSource{
			conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2},
			tokenFn: func() (string, error) {
				tok := tokens[idx]
				idx++
				return tok, nil
			},
			rejectedFn: func(string) (string, error) {
				return "at-1-secret-tail", nil
			},
		}
		auth, err := mailauth.Resolve(ctx, src, "work")
		require.NoError(t, err)

		err = auth.Do(ctx, func() error {
			token, err := auth.Fetch(ctx)
			require.NoError(t, err)
			return fmt.Errorf("authentication failed for %s: %w", token.AccessToken, mailer.ErrTokenRejected)
		})
		require.ErrorIs(t, err, mailer.ErrTokenRejected)
		assert.NotContains(t, err.Error(), "secret-tail")
		assert.NotContains(t, err.Error(), "at-1")
		assert.Equal(t, "authentication failed for ***: "+mailer.ErrTokenRejected.Error(), err.Error())
	})

	t.Run("SinglePassDoesNotRematchRedactionMarker", func(t *testing.T) {
		t.Parallel()

		tokens := []string{"abc", "*"}
		var idx int
		src := &scriptedSource{
			conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2},
			tokenFn: func() (string, error) {
				tok := tokens[idx]
				idx++
				return tok, nil
			},
			rejectedFn: func(string) (string, error) {
				return "*", nil
			},
		}
		auth, err := mailauth.Resolve(ctx, src, "work")
		require.NoError(t, err)

		err = auth.Do(ctx, func() error {
			token, err := auth.Fetch(ctx)
			require.NoError(t, err)
			if token.AccessToken == "abc" {
				return mailer.ErrTokenRejected
			}
			return fmt.Errorf("failed abc and %s: %w", token.AccessToken, mailer.ErrTokenRejected)
		})
		require.ErrorIs(t, err, mailer.ErrTokenRejected)
		assert.Equal(t, "failed *** and ***: "+mailer.ErrTokenRejected.Error(), err.Error())
	})
}

func TestDo_RedactsRefreshError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	errRefresh := errors.New("oauth refresh failed")
	src := &scriptedSource{
		conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2},
		tokenFn: func() (string, error) {
			return "secret-token-1", nil
		},
		rejectedFn: func(rejected string) (string, error) {
			return "", fmt.Errorf("provider rejected %s: %w", rejected, errRefresh)
		},
	}
	auth, err := mailauth.Resolve(ctx, src, "work")
	require.NoError(t, err)

	err = auth.Do(ctx, func() error {
		_, err := auth.Fetch(ctx)
		require.NoError(t, err)
		return mailer.ErrTokenRejected
	})
	require.ErrorIs(t, err, errRefresh)
	assert.NotContains(t, err.Error(), "secret-token-1")
	assert.Contains(t, err.Error(), "provider rejected ***")
}

func TestFetch_RedactsSourceError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	errFetch := errors.New("broker unavailable")
	var calls int
	src := &scriptedSource{
		conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2},
		tokenFn: func() (string, error) {
			calls++
			if calls == 1 {
				return "secret-token-1", nil
			}
			return "", fmt.Errorf("stale secret-token-1: %w", errFetch)
		},
	}
	auth, err := mailauth.Resolve(ctx, src, "work")
	require.NoError(t, err)

	_, err = auth.Fetch(ctx)
	require.NoError(t, err)

	_, err = auth.Fetch(ctx)
	require.ErrorIs(t, err, errFetch)
	assert.NotContains(t, err.Error(), "secret-token-1")
	assert.Contains(t, err.Error(), "stale ***")
}
