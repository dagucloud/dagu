// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package license

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

// mockCloudServerConfig holds per-path handlers for the mock cloud API server.
type mockCloudServerConfig struct {
	activateHandler  http.HandlerFunc
	heartbeatHandler http.HandlerFunc
	connectHandler   http.HandlerFunc
	releaseHandler   http.HandlerFunc
	renameHandler    http.HandlerFunc
}

// newMockCloudServer starts an httptest.Server that dispatches to the given
// per-path handlers.  The server is automatically shut down when the test ends.
func newMockCloudServer(t *testing.T, cfg mockCloudServerConfig) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	if cfg.activateHandler != nil {
		mux.HandleFunc("/api/v1/licenses/activate", cfg.activateHandler)
	}
	if cfg.heartbeatHandler != nil {
		mux.HandleFunc("/api/v1/licenses/heartbeat", cfg.heartbeatHandler)
	}
	if cfg.connectHandler != nil {
		mux.HandleFunc("/api/v1/licenses/connect", cfg.connectHandler)
	}
	if cfg.releaseHandler != nil {
		mux.HandleFunc("/api/v1/licenses/release", cfg.releaseHandler)
	}
	if cfg.renameHandler != nil {
		mux.HandleFunc("/api/v1/licenses/rename", cfg.renameHandler)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// activateHandlerFn returns an HTTP handler that responds 200 with a signed token.
func activateHandlerFn(token, heartbeatSecret string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(ActivateResponse{
			Token:           token,
			HeartbeatSecret: heartbeatSecret,
		})
	}
}

// heartbeatHandlerFn returns an HTTP handler that responds 200 with a refreshed token.
func heartbeatHandlerFn(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(HeartbeatResponse{Token: token})
	}
}

// errorHandlerFn returns an HTTP handler that responds with the given status code
// and a JSON body carrying the given message.
func errorHandlerFn(statusCode int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
	}
}

// stopWithTimeout calls m.Stop() in a goroutine and fails the test if it does
// not return within the given timeout.  Used to detect goroutine leaks.
func stopWithTimeout(t *testing.T, m *Manager, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		m.Stop()
		close(done)
	}()
	select {
	case <-done:
		// OK
	case <-time.After(timeout):
		// The stacks show what Stop is still waiting for.
		buf := make([]byte, 1<<20)
		t.Fatalf("Stop() did not return within timeout — possible goroutine leak\n%s", buf[:runtime.Stack(buf, true)])
	}
}

// makeAD is a shorthand for building a minimal ActivationData for heartbeat calls.
func makeAD(serverID string) *ActivationData {
	return &ActivationData{
		Token:           "initial-token",
		HeartbeatSecret: "hb-secret",
		LicenseKey:      "lic-key",
		ServerID:        serverID,
	}
}

// ---------------------------------------------------------------------------
// NewManager
// ---------------------------------------------------------------------------

func TestNewManager_NilLogger(t *testing.T) {
	t.Parallel()

	t.Run("nil logger does not panic and manager is usable", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)
		require.NotPanics(t, func() {
			m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, nil)
			require.NotNil(t, m)
			// The logger field must not be nil — NewManager defaults to slog.Default().
			assert.NotNil(t, m.logger)
		})
	})
}

func TestNewManager_FieldsSetCorrectly(t *testing.T) {
	t.Parallel()

	t.Run("Checker returns non-nil state in community mode", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)
		store := &mockActivationStore{}
		cfg := ManagerConfig{LicenseDir: t.TempDir(), CloudURL: "https://example.com"}

		m := NewManager(cfg, pub, store, slog.Default())

		require.NotNil(t, m)
		checker := m.Checker()
		require.NotNil(t, checker)
		assert.True(t, checker.IsCommunity(), "freshly constructed manager must be in community mode")
		assert.Equal(t, "", checker.Plan())
		assert.Nil(t, checker.Claims())
	})
}

func TestManager_FailureReflectsCurrentClaims(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		claims func() *LicenseClaims
		want   string
	}{
		{
			name:   "valid license",
			claims: validClaims,
			want:   "",
		},
		{
			name:   "expired license in grace period",
			claims: expiredInGraceClaims,
			want:   "",
		},
		{
			name:   "expired license past grace period",
			claims: expiredPastGraceClaims,
			want:   licenseExpiredFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pub, _ := testKeyPair(t)
			m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())
			m.state.Update(tc.claims(), "token")

			assert.Equal(t, tc.want, m.Failure())
		})
	}
}

// ---------------------------------------------------------------------------
// Start — no license
// ---------------------------------------------------------------------------

func TestManager_Start_CommunityMode(t *testing.T) {
	// Not parallel at the top level because subtests use t.Setenv.

	t.Run("no env vars no config key no store data yields community mode", func(t *testing.T) {
		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		pub, _ := testKeyPair(t)
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.True(t, checker.IsCommunity())
		assert.Equal(t, "", checker.Plan())
		assert.Empty(t, m.Failure())
	})
}

// ---------------------------------------------------------------------------
// Start — inline JWT via DAGU_LICENSE env
// ---------------------------------------------------------------------------

func TestManager_Start_EnvInlineJWT(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("valid token updates state with claims", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		t.Setenv("DAGU_LICENSE", token)
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())
		assert.True(t, checker.IsFeatureEnabled(FeatureAudit))
		assert.True(t, checker.IsFeatureEnabled(FeatureRBAC))
		assert.True(t, checker.IsFeatureEnabled(FeatureSSO))
		assert.Empty(t, m.Failure())
	})

	t.Run("garbage token gracefully degrades to community mode", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		t.Setenv("DAGU_LICENSE", "this.is.not.a.valid.jwt")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err, "invalid token must not cause Start to return an error")

		assert.True(t, m.Checker().IsCommunity(), "bad token should fall back to community mode")
		assert.Equal(t, licenseVerificationFailure, m.Failure())
	})

	t.Run("expired-in-grace token uses lenient verify and updates state", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := expiredInGraceClaims()
		token := signToken(t, priv, claims)

		t.Setenv("DAGU_LICENSE", token)
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())
		assert.True(t, checker.IsGracePeriod(), "expired-in-grace token should put state in grace period")
		assert.Empty(t, m.Failure())
	})

	t.Run("expired token outside grace reports a license failure", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, expiredPastGraceClaims())

		t.Setenv("DAGU_LICENSE", token)
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		assert.False(t, m.Checker().IsCommunity())
		assert.False(t, m.Checker().IsGracePeriod())
		assert.Equal(t, licenseExpiredFailure, m.Failure())
	})
}

// ---------------------------------------------------------------------------
// Start — license key via DAGU_LICENSE_KEY env
// ---------------------------------------------------------------------------

func TestManager_Start_EnvLicenseKey(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("activation success updates state and starts heartbeat", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "test-license-key-123")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())

		// Stop must return quickly — heartbeat goroutine must terminate.
		stopWithTimeout(t, m, 5*time.Second)
	})

	t.Run("activation HTTP error gracefully degrades to community mode", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server error"),
		})

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "bad-license-key")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err, "activation failure must not propagate as an error from Start")

		assert.True(t, m.Checker().IsCommunity())
		assert.Equal(t, licenseActivationFailure, m.Failure())
	})
}

// ---------------------------------------------------------------------------
// Start — offline fallback via cached activation
// ---------------------------------------------------------------------------

func TestManager_Start_OfflineFallback(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("offline with cached activation loads license", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server unreachable"),
		})

		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb-secret",
			LicenseKey:      "my-license-key",
			ServerID:        "server-001",
		}}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "my-license-key")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity(), "cached activation should yield non-community mode")
		assert.Equal(t, "pro", checker.Plan())

		stopWithTimeout(t, m, 5*time.Second)
	})

	t.Run("offline without cache falls back to community mode", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server unreachable"),
		})

		store := &mockActivationStore{data: nil}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "my-license-key")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		assert.True(t, m.Checker().IsCommunity(), "no cached data should fall back to community mode")
		assert.Equal(t, licenseActivationFailure, m.Failure())
	})

	t.Run("offline with key mismatch falls back to community mode", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server unreachable"),
		})

		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb-secret",
			LicenseKey:      "different-key",
			ServerID:        "server-001",
		}}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "my-license-key")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		assert.True(t, m.Checker().IsCommunity(), "mismatched key should fall back to community mode")
		assert.Equal(t, licenseActivationFailure, m.Failure())
	})

	t.Run("offline with store load error falls back to community mode", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server unreachable"),
		})

		store := &mockActivationStore{loadErr: errors.New("disk read failure")}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "my-license-key")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		assert.True(t, m.Checker().IsCommunity(), "store load error should fall back to community mode")
		assert.Equal(t, licenseActivationFailure, m.Failure())
	})
}

// ---------------------------------------------------------------------------
// Start — activation file (store has valid token)
// ---------------------------------------------------------------------------

func TestManager_Start_ActivationFile(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("store has valid token updates state and starts heartbeat", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		ad := &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb-secret",
			LicenseKey:      "lic-key",
			ServerID:        "server-001",
		}
		store := &mockActivationStore{data: ad}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		// Cloud URL is unreachable; the immediate heartbeat fails gracefully and state stays cached.
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   "http://" + nettest.RefusedAddr,
		}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())

		// Heartbeat goroutine is running — Stop must not hang.
		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// Start — file JWT (license.jwt)
// ---------------------------------------------------------------------------

func TestManager_Start_FileJWT(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("license.jwt file exists updates state without heartbeat", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		dir := t.TempDir()
		jwtPath := filepath.Join(dir, "license.jwt")
		require.NoError(t, os.WriteFile(jwtPath, []byte(token), 0600))

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: dir}, pub, nil, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err)

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())

		// SourceFileJWT does not start a heartbeat — Stop must be immediate.
		stopWithTimeout(t, m, 2*time.Second)
	})
}

// ---------------------------------------------------------------------------
// Start — discovery error
// ---------------------------------------------------------------------------

func TestManager_Start_DiscoveryError(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	t.Run("store load error gracefully degrades to community mode", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		store := &mockActivationStore{loadErr: errors.New("disk read failure")}
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, store, slog.Default())

		err := m.Start(context.Background())
		require.NoError(t, err, "discovery error must not be returned; manager degrades gracefully")

		assert.True(t, m.Checker().IsCommunity())
		assert.Equal(t, licenseDiscoveryFailure, m.Failure())
	})

	t.Run("explicit missing license file reports a discovery failure", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", filepath.Join(t.TempDir(), "missing.jwt"))

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		require.NoError(t, m.Start(context.Background()))
		assert.True(t, m.Checker().IsCommunity())
		assert.Equal(t, licenseDiscoveryFailure, m.Failure())
	})
}

// ---------------------------------------------------------------------------
// Stop
// ---------------------------------------------------------------------------

func TestManager_Stop(t *testing.T) {
	t.Run("Stop without heartbeat does not hang", func(t *testing.T) {
		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		pub, _ := testKeyPair(t)
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		stopWithTimeout(t, m, 2*time.Second)
	})

	t.Run("Stop with active heartbeat goroutine terminates cleanly", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "lic-key-for-stop-test")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		require.NoError(t, m.Start(context.Background()))

		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// ActivateWithKey
// ---------------------------------------------------------------------------

func TestManager_ServerName(t *testing.T) {
	t.Parallel()

	t.Run("configured name is sent on activation and heartbeat", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())
		activated := make(chan ActivateRequest, 1)
		heartbeats := make(chan HeartbeatRequest, 1)
		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: func(w http.ResponseWriter, r *http.Request) {
				var req ActivateRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				activated <- req
				activateHandlerFn(token, "hb-secret")(w, r)
			},
			heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
				var req HeartbeatRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				select {
				case heartbeats <- req:
				default:
				}
				heartbeatHandlerFn(token)(w, r)
			},
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
			ServerName: "  build-01  ",
		}, pub, nil, slog.Default())
		t.Cleanup(func() { stopWithTimeout(t, m, 5*time.Second) })

		_, err := m.ActivateWithKey(context.Background(), "key")
		require.NoError(t, err)

		assert.Equal(t, "build-01", (<-activated).MachineName)
		assert.Equal(t, "build-01", (<-heartbeats).ServerName)
	})

	t.Run("hostname is the default", func(t *testing.T) {
		t.Parallel()

		hostname, err := os.Hostname()
		require.NoError(t, err)
		pub, _ := testKeyPair(t)

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		assert.Equal(t, hostname, m.Status().ServerName)
	})
}

func TestManager_CloudCredentials(t *testing.T) {
	// Subtests use t.Setenv so the parent must not call t.Parallel.

	for plan, free := range map[string]bool{"pro": false, PlanFree: true} {
		t.Run("online activation on "+plan, func(t *testing.T) {
			testOnlineCloudCredentials(t, plan, free)
		})
	}

	offline := map[string]func(t *testing.T, licenseDir, token string){
		"inline JWT": func(t *testing.T, _, token string) {
			t.Setenv("DAGU_LICENSE", token)
		},
		"license file": func(t *testing.T, licenseDir, token string) {
			require.NoError(t, os.WriteFile(filepath.Join(licenseDir, "license.jwt"), []byte(token), 0600))
		},
	}
	for name, install := range offline {
		t.Run(name, func(t *testing.T) {
			pub, priv := testKeyPair(t)
			dir := t.TempDir()
			t.Setenv("DAGU_LICENSE", "")
			t.Setenv("DAGU_LICENSE_KEY", "")
			t.Setenv("DAGU_LICENSE_FILE", "")
			install(t, dir, signToken(t, priv, validClaims()))

			m := NewManager(ManagerConfig{LicenseDir: dir}, pub, nil, slog.Default())
			require.NoError(t, m.Start(context.Background()))
			require.False(t, m.Checker().IsCommunity())

			_, ok := m.CloudCredentials()
			assert.False(t, ok)
		})
	}

	t.Run("community", func(t *testing.T) {
		pub, _ := testKeyPair(t)
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		_, ok := m.CloudCredentials()
		assert.False(t, ok)
	})
}

// testOnlineCloudCredentials activates a license of the plan online and
// checks the credentials reports carry, free set on free monitoring.
func testOnlineCloudCredentials(t *testing.T, plan string, free bool) {
	t.Helper()
	pub, priv := testKeyPair(t)
	claims := validClaims()
	claims.ID = "lic-1"
	claims.Plan = plan
	token := signToken(t, priv, claims)
	srv := newMockCloudServer(t, mockCloudServerConfig{
		activateHandler:  activateHandlerFn(token, "hb-secret"),
		heartbeatHandler: heartbeatHandlerFn(token),
	})
	dir := t.TempDir()
	m := NewManager(ManagerConfig{LicenseDir: dir, CloudURL: srv.URL + "/"}, pub, nil, slog.Default())
	t.Cleanup(func() { stopWithTimeout(t, m, 5*time.Second) })

	_, err := m.ActivateWithKey(context.Background(), "key")
	require.NoError(t, err)
	serverID, err := GetOrCreateServerID(dir)
	require.NoError(t, err)

	creds, ok := m.CloudCredentials()
	require.True(t, ok)
	assert.Equal(t, CloudCredentials{
		CloudURL:        srv.URL,
		LicenseID:       "lic-1",
		ServerID:        serverID,
		HeartbeatSecret: "hb-secret",
		Free:            free,
		Plan:            plan,
	}, creds)
}

func TestManager_ActivateWithKey(t *testing.T) {
	t.Parallel()

	t.Run("success returns correct plan features and expiry", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		result, err := m.ActivateWithKey(context.Background(), "my-license-key")
		require.NoError(t, err)
		require.NotNil(t, result)

		assert.Equal(t, "pro", result.Plan)
		assert.Equal(t, []string{FeatureAudit, FeatureRBAC, FeatureSSO}, result.Features)
		assert.True(t, result.Expiry.After(time.Now()), "expiry should be in the future")

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())

		stopWithTimeout(t, m, 5*time.Second)
	})

	t.Run("activation HTTP 500 returns error", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: errorHandlerFn(http.StatusInternalServerError, "server blew up"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		result, err := m.ActivateWithKey(context.Background(), "bad-key")
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, err.Error(), "activation request failed")
	})

	t.Run("token signed with wrong key returns verification error", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)       // manager's public key
		_, wrongPriv := testKeyPair(t) // private key NOT corresponding to pub
		claims := validClaims()
		token := signToken(t, wrongPriv, claims) // signed with the wrong key

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		result, err := m.ActivateWithKey(context.Background(), "my-key")
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, err.Error(), "activated token verification failed")
		assert.Equal(t, 0, store.saveCalls)
	})

	t.Run("replacement waits for the previous heartbeat before installing new state", func(t *testing.T) {
		t.Parallel()

		const wait = 30 * time.Second // Long enough for a loaded Windows runner.
		pub, priv := testKeyPair(t)
		oldClaims := validClaims()
		oldClaims.ID = "old-license"
		oldToken := signToken(t, priv, oldClaims)
		newClaims := validClaims()
		newClaims.ID = "new-license"
		newToken := signToken(t, priv, newClaims)

		oldHeartbeatStarted := make(chan struct{})
		oldHeartbeatRelease := make(chan struct{})
		newHeartbeatStarted := make(chan struct{}, 1)
		var releaseOldHeartbeat sync.Once

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(newToken, "new-secret"),
			heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
				var request HeartbeatRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if request.HeartbeatSecret == "old-secret" {
					close(oldHeartbeatStarted)
					<-oldHeartbeatRelease
					_ = json.NewEncoder(w).Encode(HeartbeatResponse{Token: oldToken})
					return
				}

				select {
				case newHeartbeatStarted <- struct{}{}:
				default:
				}
				_ = json.NewEncoder(w).Encode(HeartbeatResponse{Token: newToken})
			},
		})
		// Runs before the server closes, which waits for the held heartbeat.
		t.Cleanup(func() {
			releaseOldHeartbeat.Do(func() { close(oldHeartbeatRelease) })
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(oldClaims, oldToken)
		m.setSource(SourceActivationFile)
		m.startHeartbeat(&ActivationData{
			Token:           oldToken,
			HeartbeatSecret: "old-secret",
			LicenseKey:      "old-key",
			ServerID:        "server-001",
		})

		select {
		case <-oldHeartbeatStarted:
		case <-time.After(wait):
			t.Fatal("previous heartbeat did not start")
		}

		type activationOutcome struct {
			result *ActivationResult
			err    error
		}
		outcome := make(chan activationOutcome, 1)
		go func() {
			result, err := m.ActivateWithKey(context.Background(), "new-key")
			outcome <- activationOutcome{result: result, err: err}
		}()

		var activated activationOutcome
		select {
		case activated = <-outcome:
		case <-time.After(wait):
			t.Fatal("replacement activation did not complete")
		}
		require.NoError(t, activated.err)
		require.NotNil(t, activated.result)
		releaseOldHeartbeat.Do(func() { close(oldHeartbeatRelease) })

		select {
		case <-newHeartbeatStarted:
		case <-time.After(wait):
			t.Fatal("replacement heartbeat did not start")
		}

		claims := m.Checker().Claims()
		require.NotNil(t, claims)
		assert.Equal(t, "new-license", claims.ID)
		assert.Empty(t, m.Failure())
		stored, err := store.Load()
		require.NoError(t, err)
		require.NotNil(t, stored)
		assert.Equal(t, "new-secret", stored.HeartbeatSecret)

		stopWithTimeout(t, m, wait)
	})

	t.Run("nil ExpiresAt in claims yields zero Expiry", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		// Build claims without ExpiresAt.
		claims := &LicenseClaims{
			ClaimsVersion: 1,
			Plan:          "pro",
			Features:      []string{FeatureAudit},
			ActivationID:  "act-no-expiry",
		}
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		result, err := m.ActivateWithKey(context.Background(), "key-no-expiry")
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.Expiry.IsZero(), "Expiry must be zero when ExpiresAt is nil in claims")

		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// doHeartbeat (exercised directly)
// ---------------------------------------------------------------------------

func TestManager_doHeartbeat(t *testing.T) {
	t.Parallel()

	t.Run("success updates state and store with refreshed token", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		initialClaims := validClaims()
		refreshedToken := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(refreshedToken),
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(initialClaims, "initial-token")

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		checker := m.Checker()
		assert.False(t, checker.IsCommunity())
		assert.Equal(t, "pro", checker.Plan())
		assert.Equal(t, 1, store.saveCalls)
		assert.Equal(t, refreshedToken, store.data.Token)
	})

	t.Run("nil claims is a no-op — no HTTP call is made", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)
		callCount := 0
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: func(w http.ResponseWriter, _ *http.Request) {
				callCount++
				w.WriteHeader(http.StatusOK)
			},
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())
		// state.claims is nil — community mode, no ActivationID to send

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.Equal(t, 0, callCount, "heartbeat HTTP call must not be made when claims are nil")
		assert.True(t, m.Checker().IsCommunity())
	})

	t.Run("410 Gone clears in-memory state but does not remove stored activation", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)
		claims := validClaims()

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: errorHandlerFn(http.StatusGone, "license revoked"),
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(claims, "active-token")

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.True(t, m.Checker().IsCommunity(), "in-memory state must be cleared after 410 Gone")
		assert.Equal(t, licenseRevokedFailure, m.Failure())
		assert.Equal(t, 0, store.removeCalls, "stored activation must NOT be removed by heartbeat failure")
	})

	t.Run("401 Unauthorized clears in-memory state but does not remove stored activation", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: errorHandlerFn(http.StatusUnauthorized, "unauthorized"),
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.True(t, m.Checker().IsCommunity(), "in-memory state must be cleared after 401")
		assert.Equal(t, licenseUnauthorizedFailure, m.Failure())
		assert.Equal(t, 0, store.removeCalls, "stored activation must NOT be removed by heartbeat failure")
	})

	// Replicas share the store. Another replica activating rotates the secret
	// held by the console, and saves the new one there.
	t.Run("401 retries with a secret rotated in the store", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)
		refreshed := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
				var req HeartbeatRequest
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				if req.HeartbeatSecret != "rotated" {
					errorHandlerFn(http.StatusUnauthorized, "unauthorized")(w, r)
					return
				}
				heartbeatHandlerFn(refreshed)(w, r)
			},
		})

		stale := makeAD("server-001")
		rotated := *stale
		rotated.HeartbeatSecret = "rotated"
		store := &mockActivationStore{data: &rotated}
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), stale)

		assert.False(t, m.Checker().IsCommunity(), "a rotated secret must not clear the license")
		assert.Empty(t, m.Failure())
		assert.Equal(t, "rotated", m.currentActivation().HeartbeatSecret)
	})

	// The store keeps changing under a heartbeat. One retry is the limit, and
	// credentials still in flux say nothing about the license.
	t.Run("401 retries once and keeps the license", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		var calls atomic.Int32
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				errorHandlerFn(http.StatusUnauthorized, "unauthorized")(w, r)
			},
		})

		ad := makeAD("server-001")
		store := &changingActivationStore{base: *ad}
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), ad)

		assert.EqualValues(t, 2, calls.Load())
		assert.False(t, m.Checker().IsCommunity(), "changing credentials must not clear the license")
	})

	t.Run("401 with an unchanged stored secret does not retry", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		var calls atomic.Int32
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				errorHandlerFn(http.StatusUnauthorized, "unauthorized")(w, r)
			},
		})

		ad := makeAD("server-001")
		stored := *ad
		store := &mockActivationStore{data: &stored}
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), ad)

		assert.EqualValues(t, 1, calls.Load())
		assert.True(t, m.Checker().IsCommunity())
		assert.Equal(t, licenseUnauthorizedFailure, m.Failure())
	})

	t.Run("network error leaves state unchanged with cached token", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   "http://" + nettest.RefusedAddr,
		}, pub, nil, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		// Cached token must still be in effect.
		assert.False(t, m.Checker().IsCommunity())
		assert.Equal(t, "pro", m.Checker().Plan())
	})

	t.Run("400 Bad Request keeps expired token state for local enforcement", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := expiredInGraceClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: errorHandlerFn(http.StatusBadRequest, "license has expired"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.False(t, m.Checker().IsCommunity())
		assert.Equal(t, "pro", m.Checker().Plan())
		assert.True(t, m.Checker().IsGracePeriod())
		assert.Empty(t, m.Failure())
	})

	t.Run("400 Bad Request reports expiry after grace ends", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := expiredPastGraceClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: errorHandlerFn(http.StatusBadRequest, "license has expired"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())
		m.state.Update(claims, token)

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.False(t, m.Checker().IsCommunity())
		assert.False(t, m.Checker().IsGracePeriod())
		assert.Equal(t, licenseExpiredFailure, m.Failure())
	})

	t.Run("invalid refreshed token leaves state unchanged", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		_, wrongPriv := testKeyPair(t)

		initialClaims := validClaims()
		initialToken := signToken(t, priv, initialClaims)

		// Server returns a token signed with the wrong key.
		badToken := signToken(t, wrongPriv, validClaims())
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(badToken),
		})

		store := &mockActivationStore{}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(initialClaims, initialToken)

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		assert.False(t, m.Checker().IsCommunity(), "state must not change after failed token verification")
		assert.Equal(t, "pro", m.Checker().Plan())
		assert.Equal(t, 0, store.saveCalls, "store must not be saved with an invalid token")
	})

	t.Run("store save error still updates state (best-effort save)", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		initialClaims := validClaims()
		refreshedToken := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(refreshedToken),
		})

		store := &mockActivationStore{saveErr: errors.New("disk full")}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())
		m.state.Update(initialClaims, "initial-token")

		m.doHeartbeat(context.Background(), makeAD("server-001"))

		// State should be updated even though persistence failed.
		assert.False(t, m.Checker().IsCommunity())
		assert.Equal(t, "pro", m.Checker().Plan())
		assert.Equal(t, 1, store.saveCalls, "save must have been attempted")
	})

	t.Run("nil store does not panic when attempting to persist", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		refreshedToken := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(refreshedToken),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default()) // nil store
		m.state.Update(claims, "initial-token")

		require.NotPanics(t, func() {
			m.doHeartbeat(context.Background(), makeAD("server-001"))
		})

		assert.False(t, m.Checker().IsCommunity())
	})
}

// ---------------------------------------------------------------------------
// startHeartbeat — idempotency
// ---------------------------------------------------------------------------

func TestManager_startHeartbeat_Idempotent(t *testing.T) {
	t.Parallel()

	t.Run("calling startHeartbeat twice starts only one goroutine", func(t *testing.T) {
		t.Parallel()

		pub, _ := testKeyPair(t)
		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())

		ad := &ActivationData{
			Token:           "tok",
			HeartbeatSecret: "secret",
			LicenseKey:      "key",
			ServerID:        "srv",
		}

		m.startHeartbeat(ad)
		m.startHeartbeat(ad) // second call must be a no-op via heartbeatOnce

		// If two goroutines were started the wg counter would be 2.
		// Stop cancels the context and waits — an incorrect count would deadlock.
		stopWithTimeout(t, m, 5*time.Second)
	})
}

func TestManager_heartbeatLoop_immediate(t *testing.T) {
	t.Parallel()

	t.Run("heartbeat fires immediately on startup before ticker", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)
		refreshedToken := signToken(t, priv, validClaims())

		var callCount atomic.Int32
		handler := heartbeatHandlerFn(refreshedToken)
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: func(w http.ResponseWriter, _ *http.Request) {
				callCount.Add(1)
				handler(w, nil)
			},
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())
		m.state.Update(claims, token)

		m.startHeartbeat(makeAD("server-001"))

		// Give the goroutine time to execute the immediate heartbeat.
		require.Eventually(t, func() bool {
			return callCount.Load() >= 1
		}, 2*time.Second, 50*time.Millisecond,
			"immediate heartbeat must fire on startup")

		assert.Equal(t, int32(1), callCount.Load(),
			"exactly one heartbeat call expected (immediate); ticker has not fired yet")

		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// activate — edge cases tested through ActivateWithKey
// ---------------------------------------------------------------------------

func TestManager_activate_StoreEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("store save error during activate still returns success (best-effort save)", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		store := &mockActivationStore{saveErr: errors.New("write failed")}
		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, store, slog.Default())

		result, err := m.ActivateWithKey(context.Background(), "my-key")
		require.NoError(t, err, "activation must succeed even if persistence fails")
		require.NotNil(t, result)
		assert.Equal(t, "pro", result.Plan)

		stopWithTimeout(t, m, 5*time.Second)
	})

	t.Run("nil store during activate does not panic", func(t *testing.T) {
		t.Parallel()

		pub, priv := testKeyPair(t)
		claims := validClaims()
		token := signToken(t, priv, claims)

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default()) // nil store

		var result *ActivationResult
		var err error
		require.NotPanics(t, func() {
			result, err = m.ActivateWithKey(context.Background(), "my-key")
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "pro", result.Plan)

		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// Source
// ---------------------------------------------------------------------------

func TestManager_Source(t *testing.T) {
	t.Run("returns SourceEnvInline after Start with DAGU_LICENSE", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		t.Setenv("DAGU_LICENSE", token)
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.Equal(t, SourceEnvInline, m.Source())
	})

	t.Run("returns SourceActivationFile after Start with store data", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb",
			LicenseKey:      "key",
			ServerID:        "srv",
		}}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   "http://" + nettest.RefusedAddr,
		}, pub, store, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.Equal(t, SourceActivationFile, m.Source())

		stopWithTimeout(t, m, 5*time.Second)
	})

	t.Run("returns SourceNone when no license configured", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.Equal(t, SourceNone, m.Source())
	})

	t.Run("returns SourceActivationFile after ActivateWithKey", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		srv := newMockCloudServer(t, mockCloudServerConfig{
			activateHandler: activateHandlerFn(token, "hb-secret"),
		})

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   srv.URL,
		}, pub, nil, slog.Default())

		_, err := m.ActivateWithKey(context.Background(), "my-key")
		require.NoError(t, err)

		assert.Equal(t, SourceActivationFile, m.Source())

		stopWithTimeout(t, m, 5*time.Second)
	})
}

// ---------------------------------------------------------------------------
// Deactivate
// ---------------------------------------------------------------------------

func TestManager_Deactivate(t *testing.T) {
	t.Run("success clears state removes file and stops heartbeat", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb",
			LicenseKey:      "key",
			ServerID:        "srv",
		}}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   "http://" + nettest.RefusedAddr,
		}, pub, store, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.False(t, m.Checker().IsCommunity())

		_, err := m.Deactivate(context.Background())
		require.NoError(t, err)

		assert.True(t, m.Checker().IsCommunity(), "state must be cleared after deactivate")
		assert.Equal(t, SourceNone, m.Source(), "source must be reset to SourceNone")
		assert.Equal(t, 1, store.removeCalls, "store.Remove must be called")
	})

	t.Run("error when source is env var", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		t.Setenv("DAGU_LICENSE", token)
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.False(t, m.Checker().IsCommunity())

		_, err := m.Deactivate(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "environment variable")
		assert.False(t, m.Checker().IsCommunity(), "state must not be cleared on env deactivate error")
	})

	t.Run("error when no active license", func(t *testing.T) {
		pub, _ := testKeyPair(t)

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir()}, pub, nil, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		_, err := m.Deactivate(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no active license")
	})

	t.Run("idempotent second call returns no active license error", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb",
			LicenseKey:      "key",
			ServerID:        "srv",
		}}

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{
			LicenseDir: t.TempDir(),
			CloudURL:   "http://" + nettest.RefusedAddr,
		}, pub, store, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		_, err := m.Deactivate(context.Background())
		require.NoError(t, err)

		// Second call should return "no active license" error
		_, err = m.Deactivate(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no active license")
	})

	t.Run("frees the server's slot in Dagu Console", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		claims := validClaims()
		claims.ID = "lic-1"
		token := signToken(t, priv, claims)
		released := make(chan ReleaseRequest, 1)
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(token),
			releaseHandler: func(w http.ResponseWriter, r *http.Request) {
				var req ReleaseRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				released <- req
				_, _ = w.Write([]byte(`{"status":"released"}`))
			},
		})
		store := &mockActivationStore{data: &ActivationData{
			Token:           token,
			HeartbeatSecret: "hb",
			LicenseKey:      "key",
			ServerID:        "srv",
		}}
		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		result, err := m.Deactivate(context.Background())
		require.NoError(t, err)

		assert.False(t, result.ReleaseFailed)
		assert.Equal(t, ReleaseRequest{LicenseID: "lic-1", ServerID: "srv", HeartbeatSecret: "hb"}, <-released)
		assert.True(t, m.Checker().IsCommunity())
	})

	t.Run("an unreachable console still deactivates locally", func(t *testing.T) {
		for name, handler := range map[string]http.HandlerFunc{
			"older console": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
			"server error":  errorHandlerFn(http.StatusInternalServerError, "boom"),
		} {
			t.Run(name, func(t *testing.T) {
				pub, priv := testKeyPair(t)
				token := signToken(t, priv, validClaims())
				srv := newMockCloudServer(t, mockCloudServerConfig{
					heartbeatHandler: heartbeatHandlerFn(token),
					releaseHandler:   handler,
				})
				store := &mockActivationStore{data: &ActivationData{Token: token, HeartbeatSecret: "hb", ServerID: "srv"}}
				t.Setenv("DAGU_LICENSE", "")
				t.Setenv("DAGU_LICENSE_KEY", "")
				t.Setenv("DAGU_LICENSE_FILE", "")

				m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
				require.NoError(t, m.Start(context.Background()))

				result, err := m.Deactivate(context.Background())
				require.NoError(t, err)

				assert.True(t, result.ReleaseFailed)
				assert.True(t, m.Checker().IsCommunity())
				assert.Equal(t, 1, store.removeCalls)
			})
		}
	})

	t.Run("an activation the console already dropped counts as released", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())
		srv := newMockCloudServer(t, mockCloudServerConfig{
			heartbeatHandler: heartbeatHandlerFn(token),
			releaseHandler:   errorHandlerFn(http.StatusUnauthorized, "unauthorized"),
		})
		store := &mockActivationStore{data: &ActivationData{Token: token, HeartbeatSecret: "hb", ServerID: "srv"}}
		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		result, err := m.Deactivate(context.Background())
		require.NoError(t, err)
		assert.False(t, result.ReleaseFailed)
	})

	t.Run("nil store does not cause error", func(t *testing.T) {
		pub, priv := testKeyPair(t)
		token := signToken(t, priv, validClaims())

		t.Setenv("DAGU_LICENSE", "")
		t.Setenv("DAGU_LICENSE_KEY", "")
		t.Setenv("DAGU_LICENSE_FILE", "")

		dir := t.TempDir()
		jwtPath := filepath.Join(dir, "license.jwt")
		require.NoError(t, os.WriteFile(jwtPath, []byte(token), 0600))

		m := NewManager(ManagerConfig{LicenseDir: dir}, pub, nil, slog.Default())
		require.NoError(t, m.Start(context.Background()))

		assert.False(t, m.Checker().IsCommunity())

		_, err := m.Deactivate(context.Background())
		require.NoError(t, err)
		assert.True(t, m.Checker().IsCommunity())
	})
}

// A process without the license manager reads the saved activation's
// credentials, and has none until there is a verifiable one.
// Whoever waits for a license that works is told of a new one, of a renewed
// one, and of credentials that another process saved, but not of the hourly
// refresh.
func TestManager_OnChange(t *testing.T) {
	t.Parallel()
	pub, priv := testKeyPair(t)
	other := validClaims()
	other.ID = "lic-other"
	refreshed := signToken(t, priv, validClaims())

	for name, test := range map[string]struct {
		claims   *LicenseClaims
		saved    *ActivationData
		answer   string
		activate bool
		want     int
	}{
		"Refreshed":      {claims: validClaims(), answer: refreshed},
		"Renewed":        {claims: expiredInGraceClaims(), answer: refreshed, want: 1},
		"OtherLicense":   {claims: validClaims(), answer: signToken(t, priv, other), want: 1},
		"NewCredentials": {claims: validClaims(), answer: refreshed, want: 1, saved: &ActivationData{Token: refreshed, HeartbeatSecret: "new-secret", LicenseKey: "lic-key", ServerID: "server-001"}},
		"Activated":      {claims: validClaims(), activate: true, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newMockCloudServer(t, mockCloudServerConfig{
				activateHandler: activateHandlerFn(refreshed, "new-secret"),
				heartbeatHandler: func(w http.ResponseWriter, r *http.Request) {
					var req HeartbeatRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					if test.saved != nil && req.HeartbeatSecret != test.saved.HeartbeatSecret {
						errorHandlerFn(http.StatusUnauthorized, "invalid credentials")(w, r)
						return
					}
					heartbeatHandlerFn(cmp.Or(test.answer, refreshed))(w, r)
				},
			})
			m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub,
				&mockActivationStore{data: test.saved}, slog.Default())
			t.Cleanup(m.Stop)
			ad := makeAD("server-001")
			m.state.Update(test.claims, ad.Token)
			m.setActivation(ad)
			var changes atomic.Int32
			m.OnChange(func() { changes.Add(1) })

			if test.activate {
				_, err := m.ActivateWithKey(t.Context(), "KEY")
				require.NoError(t, err)
			} else {
				m.doHeartbeat(t.Context(), ad)
				m.doHeartbeat(t.Context(), m.currentActivation())
			}
			assert.EqualValues(t, test.want, changes.Load())
		})
	}
}

// Those who learn of a change read the store, so a license that could not be
// saved counts as changed again once it is.
func TestManager_OnChangeAfterFailedSave(t *testing.T) {
	t.Parallel()
	pub, priv := testKeyPair(t)
	token := signToken(t, priv, validClaims())
	srv := newMockCloudServer(t, mockCloudServerConfig{
		activateHandler: activateHandlerFn(token, "secret"), heartbeatHandler: heartbeatHandlerFn(token),
	})
	store := &mockActivationStore{saveErr: errors.New("disk is full")}
	m := NewManager(ManagerConfig{LicenseDir: t.TempDir(), CloudURL: srv.URL}, pub, store, slog.Default())
	t.Cleanup(m.Stop)
	var changes atomic.Int32
	m.OnChange(func() { changes.Add(1) })
	_, err := m.ActivateWithKey(t.Context(), "KEY")
	require.NoError(t, err)
	// The activation starts a heartbeat in the background, which counts as a
	// change too when it ends before the stop.
	m.Stop()
	before := changes.Load()
	require.Positive(t, before)

	store.mu.Lock()
	store.saveErr = nil
	store.mu.Unlock()
	m.doHeartbeat(t.Context(), m.currentActivation())
	m.doHeartbeat(t.Context(), m.currentActivation())
	assert.Equal(t, before+1, changes.Load())
}

func TestStoredCloudCredentials(t *testing.T) {
	t.Parallel()
	pub, priv := testKeyPair(t)
	claims := validClaims()
	claims.ID = "lic-1"
	claims.Subject = "ws-1"
	store := &mockActivationStore{}
	creds := StoredCloudCredentials(store, pub, "https://console.example/")

	_, ok := creds()
	assert.False(t, ok, "no activation yet")

	store.data = &ActivationData{Token: signToken(t, priv, claims), HeartbeatSecret: "hb-secret", ServerID: "srv-1"}
	got, ok := creds()
	require.True(t, ok)
	assert.Equal(t, CloudCredentials{
		CloudURL:        "https://console.example",
		LicenseID:       "lic-1",
		ServerID:        "srv-1",
		HeartbeatSecret: "hb-secret",
		WorkspaceID:     "ws-1",
		Plan:            "pro",
	}, got)

	_, otherPriv := testKeyPair(t)
	store.data = &ActivationData{Token: signToken(t, otherPriv, claims), HeartbeatSecret: "hb-secret", ServerID: "srv-1"}
	_, ok = creds()
	assert.False(t, ok, "a token another key signed")

	got, ok = StoredCloudCredentials(&mockActivationStore{data: &ActivationData{
		Token: signToken(t, priv, claims), HeartbeatSecret: "hb-secret", ServerID: "srv-1",
	}}, pub, "")()
	require.True(t, ok)
	assert.Equal(t, defaultCloudURL, got.CloudURL)
}

// A server that is not connected signs no identity token, and the admin is told
// to connect it, so records that do not tell are an error, not a no.
func TestConnectedToCloud(t *testing.T) {
	t.Setenv("DAGU_LICENSE", "")
	t.Setenv("DAGU_LICENSE_KEY", "")
	t.Setenv("DAGU_LICENSE_FILE", "")
	pub, priv := testKeyPair(t)
	_, otherPriv := testKeyPair(t)
	online := ActivationData{
		Token: signToken(t, priv, validClaims()), HeartbeatSecret: "hb-secret", ServerID: "srv-1", LicenseKey: "KEY-1",
	}
	serverID := func() (string, error) { return "srv-1", nil }
	offlineDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(offlineDir, "license.jwt"), []byte(online.Token), 0o600))

	for name, test := range map[string]struct {
		cfg     ManagerConfig
		change  func(*ActivationData)
		none    bool
		loadErr error
		want    bool
		wantErr string
	}{
		"Activated":       {want: true},
		"ActivatedByKey":  {cfg: ManagerConfig{ConfigKey: "KEY-1"}, want: true},
		"Expired":         {change: func(ad *ActivationData) { ad.Token = signToken(t, priv, expiredInGraceClaims()) }, want: true},
		"NoLicense":       {none: true},
		"OfflineLicense":  {cfg: ManagerConfig{LicenseDir: offlineDir}, none: true},
		"NoSecret":        {change: func(ad *ActivationData) { ad.HeartbeatSecret = "" }},
		"Unreadable":      {loadErr: errors.New("disk error"), wantErr: "disk error"},
		"KeyNotActivated": {cfg: ManagerConfig{ConfigKey: "KEY-1"}, none: true, wantErr: "not activated yet"},
		"OtherKey":        {cfg: ManagerConfig{ConfigKey: "KEY-2"}, wantErr: "not activated yet"},
		"ForeignToken":    {change: func(ad *ActivationData) { ad.Token = signToken(t, otherPriv, validClaims()) }, wantErr: "does not verify"},
		"OtherServerID":   {change: func(ad *ActivationData) { ad.ServerID = "srv-2" }, wantErr: "activated for the server ID srv-2, but the server's ID is srv-1; activate the license again"},
	} {
		t.Run(name, func(t *testing.T) {
			store := &mockActivationStore{loadErr: test.loadErr}
			if !test.none {
				ad := online
				if test.change != nil {
					test.change(&ad)
				}
				store.data = &ad
			}
			connected, err := ConnectedToCloud(test.cfg, pub, store, serverID)
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, connected)
		})
	}

	// An inline license wins over an earlier activation, and never checks in.
	t.Setenv("DAGU_LICENSE", online.Token)
	connected, err := ConnectedToCloud(ManagerConfig{}, pub, &mockActivationStore{data: &online}, serverID)
	require.NoError(t, err)
	assert.False(t, connected)
}

// changingActivationStore holds different credentials on every load.
type changingActivationStore struct {
	mockActivationStore
	base  ActivationData
	loads atomic.Int32
}

func (s *changingActivationStore) Load() (*ActivationData, error) {
	data := s.base
	data.HeartbeatSecret = fmt.Sprintf("rotated-%d", s.loads.Add(1))
	return &data, nil
}
