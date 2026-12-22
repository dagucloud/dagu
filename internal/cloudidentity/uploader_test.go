// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudidentity_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
)

const issuer = "https://console.example.com/oidc/servers/01900000-0000-7000-8000-000000000042"

// upload is one request that fakeCloud got.
type upload struct {
	at   time.Time
	keys []string
}

// fakeCloud is Dagu Cloud. It serves what it is sent unless answer says
// otherwise.
type fakeCloud struct {
	license string

	mu      sync.Mutex
	uploads []upload
	answer  answerFunc
}

type answerFunc func(keys identity.JWKS) (cloudconn.IdentityIssuer, error)

func (c *fakeCloud) LicenseID() string { return c.license }

// respond makes answer the answer to later uploads. Nil serves what was sent.
func (c *fakeCloud) respond(answer answerFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = answer
}

// got returns the uploads so far.
func (c *fakeCloud) got() []upload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.uploads)
}

func (c *fakeCloud) PublishIdentityKeys(_ context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	sent := upload{at: time.Now()}
	for _, key := range keys.Keys {
		sent.keys = append(sent.keys, key.ID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uploads = append(c.uploads, sent)
	if c.answer != nil {
		return c.answer(keys)
	}
	// The order of a key set means nothing.
	served := slices.Clone(keys.Keys)
	slices.Reverse(served)
	return cloudconn.IdentityIssuer{Issuer: issuer, JWKS: identity.JWKS{Keys: served}}, nil
}

// memory is a StateStore.
type memory struct {
	mu   sync.Mutex
	data []byte
}

func (m *memory) Load(context.Context) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data, m.data != nil, nil
}

func (m *memory) Save(_ context.Context, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = data
	return nil
}

// auditLog is an audit.Store that keeps its entries.
type auditLog struct {
	audit.Store
	entries []*audit.Entry
}

func (l *auditLog) Append(_ context.Context, entry *audit.Entry) error {
	l.entries = append(l.entries, entry)
	return nil
}

// server is a Dagu server pinned to its issuer at Dagu Cloud, with one key.
type server struct {
	t     *testing.T
	keys  *identitytest.KeyStore
	cloud *fakeCloud
	state *memory
	audit *auditLog
	log   *bytes.Buffer
}

func newServer(t *testing.T) *server {
	s := &server{
		t: t, keys: &identitytest.KeyStore{}, cloud: &fakeCloud{license: "lic-1"},
		state: &memory{}, audit: &auditLog{}, log: &bytes.Buffer{},
	}
	_, err := s.keys.PinIssuer(t.Context(), issuer)
	require.NoError(t, err)
	_, err = identity.EnsureKeys(t.Context(), s.keys, time.Now())
	require.NoError(t, err)
	return s
}

func (s *server) config() cloudidentity.Config {
	return cloudidentity.Config{Keys: s.keys, Issuer: issuer, Cloud: s.cloud, State: s.state, Audit: s.audit}
}

// start runs an uploader, as a start of the server does, and waits until it
// has nothing left to do for now.
func (s *server) start() (uploader *cloudidentity.Uploader, stop func()) {
	ctx, cancel := context.WithCancel(logger.WithLogger(s.t.Context(),
		logger.NewLogger(logger.WithQuiet(), logger.WithFormat("text"), logger.WithWriter(s.log))))
	uploader = cloudidentity.New(s.config())
	done := make(chan struct{})
	go func() {
		defer close(done)
		uploader.Run(ctx)
	}()
	synctest.Wait()
	return uploader, func() {
		cancel()
		<-done
	}
}

// rotate changes the key set and returns the IDs of its keys.
func (s *server) rotate(changes ...func(identity.KeySet) (identity.KeySet, error)) []string {
	var ids []string
	for _, change := range changes {
		set, err := s.keys.UpdateKeys(s.t.Context(), change)
		require.NoError(s.t, err)
		ids = nil
		for _, key := range set {
			ids = append(ids, key.ID)
		}
	}
	return ids
}

func addNext(set identity.KeySet) (identity.KeySet, error) { return set.AddNext(time.Now()) }

func activateNext(set identity.KeySet) (identity.KeySet, error) {
	return set.ActivateNext(time.Now(), 0)
}

// A start uploads the keys only when they are not those that Dagu Cloud last
// acknowledged for the license.
func TestUploadAtStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		started := time.Now().UTC()
		uploader, stop := s.start()
		require.Len(t, s.cloud.got(), 1)
		assert.Len(t, s.cloud.got()[0].keys, 1)
		assert.Equal(t, cloudidentity.Status{Hosted: true, AcknowledgedAt: started}, uploader.Status(t.Context()))
		time.Sleep(24 * time.Hour)
		stop()

		_, stop = s.start()
		stop()
		assert.Len(t, s.cloud.got(), 1, "the keys are unchanged")

		keys := s.rotate(addNext)
		uploader, stop = s.start()
		require.Len(t, s.cloud.got(), 2)
		assert.Equal(t, keys, s.cloud.got()[1].keys)
		assert.False(t, uploader.Status(t.Context()).AcknowledgedAt.IsZero())
		stop()

		s.cloud.license = "lic-2"
		_, stop = s.start()
		stop()
		assert.Len(t, s.cloud.got(), 3, "another license may be another workspace's")
		assert.Empty(t, s.audit.entries)
	})
}

// An admin can pin Dagu Cloud before any token made a key.
func TestUploadBeforeFirstToken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.keys = &identitytest.KeyStore{}
		uploader, stop := s.start()
		defer stop()
		assert.Empty(t, s.cloud.got())
		_, err := s.keys.Keys(t.Context())
		require.ErrorIs(t, err, identity.ErrNoKeySet, "a server that uses no identity gets no key")

		require.NoError(t, s.keys.ReplaceIssuer(t.Context(), issuer))
		uploader.KeysChanged()
		synctest.Wait()
		assert.Len(t, s.cloud.got(), 1)
	})
}

// A run's process mints the first token, which makes the key and pins the
// issuer. The server learns of both when it is asked for the status.
func TestStatusFindsNewKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.keys = &identitytest.KeyStore{}
		uploader, stop := s.start()
		defer stop()

		keys, err := identity.EnsureKeys(t.Context(), s.keys, time.Now())
		require.NoError(t, err)
		_, err = s.keys.PinIssuer(t.Context(), issuer)
		require.NoError(t, err)
		require.Empty(t, s.cloud.got())
		assert.Equal(t, cloudidentity.Status{Hosted: true}, uploader.Status(t.Context()))
		synctest.Wait()
		require.Len(t, s.cloud.got(), 1)
		assert.Equal(t, []string{keys[0].ID}, s.cloud.got()[0].keys)
		assert.False(t, uploader.Status(t.Context()).AcknowledgedAt.IsZero())
	})
}

// A command that makes Dagu Cloud the issuer sends the keys itself. The server
// then has nothing left to send.
func TestUploadOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		command := cloudidentity.New(s.config())
		require.NoError(t, command.Upload(t.Context()))
		require.NoError(t, command.Upload(t.Context()))
		_, stop := s.start()
		stop()
		assert.Len(t, s.cloud.got(), 1)

		s.rotate(addNext)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		require.ErrorContains(t, command.Upload(t.Context()), "cloud is down")
	})
}

func TestNoUploadForAnotherIssuer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		require.NoError(t, s.keys.ReplaceIssuer(t.Context(), "https://dagu.example.com/oidc"))
		uploader, stop := s.start()
		defer stop()
		assert.Empty(t, s.cloud.got())
		assert.Zero(t, uploader.Status(t.Context()))
	})
}

// Dagu Cloud drops a retired key 20 minutes after it retired, also when the
// server restarts in between, and nothing else is sent.
func TestRetiredKeyLeaves(t *testing.T) {
	t.Parallel()
	for name, restart := range map[string]struct{ after, down time.Duration }{
		"Running":        {},
		"RestartsBefore": {after: 5 * time.Minute, down: time.Minute},
		"DownMeanwhile":  {after: 5 * time.Minute, down: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				uploader, stop := s.start()
				defer func() { stop() }()
				keys := s.rotate(addNext, activateNext)
				retired := time.Now()
				uploader.KeysChanged()
				synctest.Wait()

				want := retired.Add(20 * time.Minute)
				if restart.after > 0 {
					time.Sleep(restart.after)
					stop()
					time.Sleep(restart.down)
					if time.Now().After(want) {
						want = time.Now()
					}
					uploader, stop = s.start()
				}
				time.Sleep(24 * time.Hour)
				synctest.Wait()
				require.Len(t, s.cloud.got(), 3)
				assert.Equal(t, upload{at: retired, keys: keys}, s.cloud.got()[1])
				assert.Equal(t, upload{at: want, keys: keys[1:]}, s.cloud.got()[2])
				assert.Equal(t, want.UTC(), uploader.Status(t.Context()).AcknowledgedAt)
			})
		})
	}
}

// A failed upload is repeated, with waits that grow to five minutes, and is
// logged once.
func TestRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		uploader, stop := s.start()
		defer stop()
		time.Sleep(time.Hour)
		synctest.Wait()
		failed := s.cloud.got()
		require.Greater(t, len(failed), 12)
		assert.LessOrEqual(t, failed[1].at.Sub(failed[0].at), time.Second)
		for i := range failed[1:] {
			assert.LessOrEqual(t, failed[i+1].at.Sub(failed[i].at), 5*time.Minute)
		}
		last := failed[len(failed)-1].at.Sub(failed[len(failed)-2].at)
		assert.GreaterOrEqual(t, last, 150*time.Second)
		assert.Equal(t, cloudidentity.Status{Hosted: true, Error: "cloud is down"}, uploader.Status(t.Context()))

		s.cloud.respond(nil)
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		assert.Len(t, s.cloud.got(), len(failed)+1)
		assert.Empty(t, uploader.Status(t.Context()).Error)
		stop()
		assert.Equal(t, 1, bytes.Count(s.log.Bytes(), []byte("cloud is down")))
	})
}

// Another workspace keeps the issuer, so asking again cannot help until
// something changes.
func TestIssuerElsewhere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, &cloudconn.RefusalError{
				Status: http.StatusConflict, Code: cloudconn.CodeIssuerElsewhere, Message: "the issuer belongs to another workspace",
			}
		})
		uploader, stop := s.start()
		defer stop()
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		got := uploader.Status(t.Context())
		assert.Zero(t, got.AcknowledgedAt)
		assert.Contains(t, got.Error, "another Dagu Cloud workspace")
		synctest.Wait()
		assert.Len(t, s.cloud.got(), 1)
		assert.Contains(t, s.log.String(), "level=ERROR")

		s.rotate(addNext)
		uploader.KeysChanged()
		synctest.Wait()
		assert.Len(t, s.cloud.got(), 2)
	})
}

// Dagu Cloud that serves something else than the server's keys is reported at
// once and never counts as an acknowledgment (criterion 11 of RFC 043).
func TestMismatch(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*cloudconn.IdentityIssuer){
		"ForeignKey": func(served *cloudconn.IdentityIssuer) {
			served.JWKS.Keys = append(slices.Clone(served.JWKS.Keys), identity.JWK{ID: "foreign"})
		},
		"ReplacedKey": func(served *cloudconn.IdentityIssuer) {
			served.JWKS.Keys = slices.Clone(served.JWKS.Keys)
			served.JWKS.Keys[0].Modulus = "AAAA"
		},
		"MissingKey":  func(served *cloudconn.IdentityIssuer) { served.JWKS.Keys = nil },
		"OtherIssuer": func(served *cloudconn.IdentityIssuer) { served.Issuer = "https://elsewhere.example.com" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				var served cloudconn.IdentityIssuer
				s.cloud.respond(func(keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
					served = cloudconn.IdentityIssuer{Issuer: issuer, JWKS: keys}
					change(&served)
					return served, nil
				})
				uploader, stop := s.start()
				defer stop()
				time.Sleep(24 * time.Hour)
				synctest.Wait()

				require.Len(t, s.cloud.got(), 1)
				got := uploader.Status(t.Context())
				assert.Zero(t, got.AcknowledgedAt)
				assert.NotEmpty(t, got.Error)
				assert.Contains(t, s.log.String(), "level=ERROR")
				require.Len(t, s.audit.entries, 1)
				entry := s.audit.entries[0]
				assert.Equal(t, audit.CategorySystem, entry.Category)
				assert.Equal(t, "identity_keys_mismatch", entry.Action)
				assert.Contains(t, entry.Details, s.cloud.got()[0].keys[0])
				assert.Contains(t, entry.Details, served.Issuer)
			})
		})
	}
}
