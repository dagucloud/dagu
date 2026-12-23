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
	"sync/atomic"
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

const (
	serverID  = "01900000-0000-7000-8000-000000000042"
	cloudURL  = "https://console.example.com"
	publicURL = "https://dagu.example.com"
	issuer    = cloudURL + "/oidc/servers/" + serverID
)

// upload is one request that fakeCloud got.
type upload struct {
	at   time.Time
	keys []string
}

// fakeCloud is Dagu Cloud. It serves what it is sent unless answer says
// otherwise.
type fakeCloud struct {
	license atomic.Value
	// hang makes it answer nothing.
	hang bool

	mu      sync.Mutex
	uploads []upload
	answer  answerFunc
}

type answerFunc func(keys identity.JWKS) (cloudconn.IdentityIssuer, error)

func (c *fakeCloud) LicenseID() string { return c.license.Load().(string) }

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

func (c *fakeCloud) PublishIdentityKeys(ctx context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	sent := upload{at: time.Now()}
	for _, key := range keys.Keys {
		sent.keys = append(sent.keys, key.ID)
	}
	c.mu.Lock()
	c.uploads = append(c.uploads, sent)
	answer := c.answer
	c.mu.Unlock()
	if c.hang {
		<-ctx.Done()
		return cloudconn.IdentityIssuer{}, ctx.Err()
	}
	if answer != nil {
		return answer(keys)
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
	t        *testing.T
	identity identity.Server
	keys     *identitytest.KeyStore
	cloud    *fakeCloud
	state    *memory
	audit    *auditLog
	log      *bytes.Buffer
}

func newServer(t *testing.T) *server {
	s := &server{
		t: t, keys: &identitytest.KeyStore{}, cloud: &fakeCloud{},
		identity: identity.Server{
			ID: serverID, CloudURL: cloudURL, PublicURL: publicURL,
			Licensed: func(context.Context) (bool, error) { return true, nil },
		},
		state: &memory{}, audit: &auditLog{}, log: &bytes.Buffer{},
	}
	s.cloud.license.Store("lic-1")
	_, err := s.keys.PinIssuer(t.Context(), issuer)
	require.NoError(t, err)
	_, err = identity.EnsureKeys(t.Context(), s.keys, time.Now())
	require.NoError(t, err)
	return s
}

func (s *server) config() cloudidentity.Config {
	return cloudidentity.Config{Server: s.identity, Keys: s.keys, Cloud: s.cloud, State: s.state, Audit: s.audit}
}

// start runs an uploader, as a start of the server does, and waits until it
// has nothing left to do for now.
func (s *server) start() (uploader *cloudidentity.Uploader, stop func()) {
	ctx, cancel := context.WithCancel(s.logged())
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

// runStarts uploads as another process does at the start of a run.
func (s *server) runStarts() {
	cloudidentity.New(s.config()).UploadForRun(s.logged())
}

func (s *server) logged() context.Context {
	return logger.WithLogger(s.t.Context(),
		logger.NewLogger(logger.WithQuiet(), logger.WithFormat("text"), logger.WithWriter(s.log)))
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

		s.cloud.license.Store("lic-2")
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

// Asking again does not clear these refusals, so the keys are sent again only
// when they, the issuer, or the license changed, and when the server starts.
func TestRefused(t *testing.T) {
	t.Parallel()
	refuse := func(status int, code, message string) error {
		return &cloudconn.RefusalError{Status: status, Code: code, Message: message}
	}
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"IssuerElsewhere": {refuse(http.StatusConflict, cloudconn.CodeIssuerElsewhere, "it belongs to another workspace"), "another Dagu Cloud workspace"},
		"Unauthorized":    {refuse(http.StatusUnauthorized, "unauthorized", "the server's credentials are not valid"), "are not valid; renew the server's license"},
		"InvalidRequest":  {refuse(http.StatusBadRequest, "invalid_request", "the server ID is not a UUID in lowercase"), "the server ID is not a UUID in lowercase"},
		"NotConnected":    {cloudconn.ErrNotConnected, "not connected to Dagu Cloud"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
					return cloudconn.IdentityIssuer{}, test.err
				})
				uploader, stop := s.start()
				time.Sleep(24 * time.Hour)
				s.runStarts()
				got := uploader.Status(t.Context())
				synctest.Wait()
				assert.Zero(t, got.AcknowledgedAt)
				assert.Contains(t, got.Error, test.want)
				assert.Len(t, s.cloud.got(), 1)

				s.rotate(addNext)
				uploader.KeysChanged()
				synctest.Wait()
				assert.Len(t, s.cloud.got(), 2, "a rotation")
				uploader.KeysChanged()
				synctest.Wait()
				assert.Len(t, s.cloud.got(), 2, "the same keys")
				uploader.LicenseChanged()
				synctest.Wait()
				assert.Len(t, s.cloud.got(), 3, "a change of the license")
				stop()

				s.cloud.respond(nil)
				uploader, stop = s.start()
				stop()
				assert.Len(t, s.cloud.got(), 4, "a start")
				assert.Empty(t, uploader.Status(t.Context()).Error)
			})
		})
	}
}

// The first attempt after a start may fail for another reason than the last
// refusal, which is then no reason to stop.
func TestRefusedThenDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, cloudconn.ErrNotConnected
		})
		_, stop := s.start()
		stop()

		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		uploader, stop := s.start()
		defer stop()
		assert.Equal(t, "cloud is down", uploader.Status(t.Context()).Error)
		s.cloud.respond(nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.False(t, uploader.Status(t.Context()).AcknowledgedAt.IsZero())
	})
}

// The server's license decides whether it may send keys, not the credentials
// that are on disk.
func TestNoUploadWithoutConnection(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		licensed func(context.Context) (bool, error)
		wantErr  string
	}{
		"OfflineLicense": {func(context.Context) (bool, error) { return false, nil }, "not connected to Dagu Cloud"},
		"OtherServer":    {func(context.Context) (bool, error) { return false, errors.New("activated for another server ID") }, "another server ID"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				s.identity.Licensed = test.licensed
				uploader, stop := s.start()
				defer stop()
				s.runStarts()
				time.Sleep(time.Hour)
				synctest.Wait()
				assert.Empty(t, s.cloud.got())
				assert.Contains(t, uploader.Status(t.Context()).Error, test.wantErr)
			})
		})
	}
}

// A status that finds other keys than those whose upload failed has them sent
// at once. The same keys wait for their next attempt.
func TestStatusFindsNewKeysWhileDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		uploader, stop := s.start()
		defer stop()
		uploader.Status(t.Context())
		synctest.Wait()
		require.Len(t, s.cloud.got(), 1)

		s.rotate(addNext)
		for range 2 {
			assert.Equal(t, "cloud is down", uploader.Status(t.Context()).Error)
			synctest.Wait()
			assert.Len(t, s.cloud.got(), 2)
		}
	})
}

// A status that is read while an upload is under way asks for no other one.
func TestStatusDuringUpload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			time.Sleep(time.Second)
			return cloudconn.IdentityIssuer{Issuer: "https://elsewhere.example.com"}, nil
		})
		uploader, stop := s.start()
		defer stop()
		assert.Equal(t, cloudidentity.Status{Hosted: true}, uploader.Status(t.Context()))
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.Len(t, s.cloud.got(), 1)
		assert.Len(t, s.audit.entries, 1)
	})
}

// Dagu Cloud goes on serving the keys that it took, so the next key can sign
// once it is one of them, whatever became of later uploads.
func TestCheckActivation(t *testing.T) {
	t.Parallel()
	down := func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
		return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
	}
	for name, test := range map[string]struct {
		change  func(*server, *cloudidentity.Uploader)
		wantErr string
	}{
		"Uploaded": {change: func(s *server, u *cloudidentity.Uploader) {
			s.rotate(addNext)
			u.KeysChanged()
			time.Sleep(time.Hour)
		}},
		"RetiredKeyExpiredWhileDown": {change: func(s *server, u *cloudidentity.Uploader) {
			s.rotate(addNext, activateNext, addNext)
			u.KeysChanged()
			synctest.Wait()
			s.cloud.respond(down)
			time.Sleep(time.Hour)
		}},
		"DisconnectedSince": {change: func(s *server, u *cloudidentity.Uploader) {
			s.rotate(addNext)
			u.KeysChanged()
			synctest.Wait()
			s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
				return cloudconn.IdentityIssuer{}, cloudconn.ErrNotConnected
			})
			s.cloud.license.Store("")
			u.LicenseChanged()
			time.Sleep(time.Hour)
		}},
		"NoNextKey": {change: func(s *server, _ *cloudidentity.Uploader) {
			s.cloud.respond(down)
			s.rotate(addNext, activateNext)
		}},
		"OtherIssuer": {change: func(s *server, _ *cloudidentity.Uploader) {
			s.rotate(addNext)
			require.NoError(s.t, s.keys.ReplaceIssuer(s.t.Context(), publicURL+"/oidc"))
		}},
		"Down": {wantErr: "cloud is down. It can be activated one hour after Dagu Cloud gets it. Connect the server", change: func(s *server, u *cloudidentity.Uploader) {
			s.cloud.respond(down)
			s.rotate(addNext)
			u.KeysChanged()
		}},
		"Disconnected": {wantErr: "not connected to Dagu Cloud", change: func(s *server, u *cloudidentity.Uploader) {
			s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
				return cloudconn.IdentityIssuer{}, cloudconn.ErrNotConnected
			})
			s.rotate(addNext)
			u.KeysChanged()
		}},
		"ServedDifferently": {wantErr: "does not serve what this server sent", change: func(s *server, u *cloudidentity.Uploader) {
			s.rotate(addNext)
			u.KeysChanged()
			synctest.Wait()
			s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
				return cloudconn.IdentityIssuer{Issuer: "https://elsewhere.example.com"}, nil
			})
			s.cloud.license.Store("lic-2")
			u.LicenseChanged()
		}},
		"UnderWay": {wantErr: "the server is sending it. It can be activated one hour after Dagu Cloud gets it", change: func(s *server, _ *cloudidentity.Uploader) { s.rotate(addNext) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				uploader, stop := s.start()
				defer stop()
				test.change(s, uploader)
				synctest.Wait()
				err := uploader.CheckActivation(t.Context())
				if test.wantErr == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorIs(t, err, identity.ErrRotationRefused)
				require.ErrorContains(t, err, test.wantErr)
			})
		})
	}
}

// Verifiers can learn the next key only once Dagu Cloud has it, so the wait
// before it may sign starts then, and not when the key was made. A later upload
// of the same key does not start it again.
func TestActivationWaitsAfterAcceptance(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		uploader, stop := s.start()
		defer stop()
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		s.rotate(addNext, activateNext, addNext)
		uploader.KeysChanged()
		time.Sleep(19 * time.Minute)
		require.ErrorContains(t, uploader.CheckActivation(t.Context()), "cloud is down")
		require.Zero(t, uploader.Status(t.Context()).NextActivatableAt)

		s.cloud.respond(nil)
		uploader.KeysChanged()
		synctest.Wait()
		accepted := uploader.Status(t.Context()).AcknowledgedAt
		require.Equal(t, time.Now().UTC(), accepted)
		time.Sleep(identity.ActivationDelay - time.Second)
		require.True(t, uploader.Status(t.Context()).AcknowledgedAt.After(accepted), "sent again without the retired key")
		activatable := accepted.Add(identity.ActivationDelay)
		require.Equal(t, activatable, uploader.Status(t.Context()).NextActivatableAt)
		require.ErrorContains(t, uploader.CheckActivation(t.Context()), "it can be activated from "+activatable.Format(time.RFC3339))
		time.Sleep(time.Second)
		require.NoError(t, uploader.CheckActivation(t.Context()))
	})
}

// unreadable is a key store whose pinned issuer or keys cannot be read.
type unreadable struct {
	identity.KeyStore
	pin, keys bool
}

var errUnreadable = errors.New("input/output error")

func (s unreadable) Issuer(ctx context.Context) (string, error) {
	if s.pin {
		return "", errUnreadable
	}
	return s.KeyStore.Issuer(ctx)
}

func (s unreadable) Keys(ctx context.Context) (identity.KeySet, error) {
	if s.keys {
		return nil, errUnreadable
	}
	return s.KeyStore.Keys(ctx)
}

type unreadableState struct{ cloudidentity.StateStore }

func (unreadableState) Load(context.Context) ([]byte, bool, error) { return nil, false, errUnreadable }

// Whether Dagu Cloud has the next key is then unknown, so it must not sign.
func TestCheckActivationUnreadable(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*cloudidentity.Config){
		"Pin":   func(cfg *cloudidentity.Config) { cfg.Keys = unreadable{KeyStore: cfg.Keys, pin: true} },
		"Keys":  func(cfg *cloudidentity.Config) { cfg.Keys = unreadable{KeyStore: cfg.Keys, keys: true} },
		"State": func(cfg *cloudidentity.Config) { cfg.State = unreadableState{cfg.State} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			s.rotate(addNext)
			cfg := s.config()
			change(&cfg)
			require.ErrorIs(t, cloudidentity.New(cfg).CheckActivation(t.Context()), errUnreadable)
		})
	}
}

// The first token is minted by a run, and is of no use before Dagu Cloud has
// its key. A run also sends the keys that nobody could send before.
func TestUploadForRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.keys = &identitytest.KeyStore{}
		s.runStarts()
		s.runStarts()
		require.Len(t, s.cloud.got(), 1)
		keys, err := s.keys.Keys(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{keys[0].ID}, s.cloud.got()[0].keys)
		pinned, err := s.keys.Issuer(t.Context())
		require.NoError(t, err)
		assert.Empty(t, pinned, "only a token pins the issuer")
		assert.NotContains(t, s.log.String(), "level=WARN")

		s.rotate(addNext)
		s.runStarts()
		assert.Len(t, s.cloud.got(), 2)
	})
}

// A run goes on without Dagu Cloud, which may not answer at all.
func TestUploadForRunTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.cloud.hang = true
		started := time.Now()
		s.runStarts()
		assert.Equal(t, 5*time.Second, time.Since(started))
		assert.Contains(t, s.log.String(), "level=WARN")

		s.cloud.hang = false
		s.runStarts()
		assert.Len(t, s.cloud.got(), 2, "the next run tries again")
	})
}

// A server that has another issuer, or cannot tell which, gets no key and
// sends none.
func TestUploadForRunElsewhere(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*server){
		"NotConnected": func(s *server) {
			s.identity.Licensed = func(context.Context) (bool, error) { return false, nil }
		},
		"UnknownLicense": func(s *server) {
			s.identity.Licensed = func(context.Context) (bool, error) { return false, errors.New("unreadable") }
		},
		"Setting":       func(s *server) { s.identity.IssuerSetting = identity.IssuerServer },
		"Pinned":        func(s *server) { require.NoError(s.t, s.keys.ReplaceIssuer(s.t.Context(), publicURL+"/oidc")) },
		"NoCloudIssuer": func(s *server) { s.identity.CloudURL = "http://console.example.com" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			s.keys = &identitytest.KeyStore{}
			change(s)
			s.runStarts()
			assert.Empty(t, s.cloud.got())
			_, err := s.keys.Keys(t.Context())
			require.ErrorIs(t, err, identity.ErrNoKeySet)
		})
	}
}

// The keys that one process sends can arrive after those of a rotation in
// another, and must not bring back a key that leaked.
func TestKeysChangeDuringUpload(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	var rotated []string
	s.cloud.respond(func(sent identity.JWKS) (cloudconn.IdentityIssuer, error) {
		if rotated == nil {
			rotated = s.rotate(func(identity.KeySet) (identity.KeySet, error) { return identity.NewKeySet(time.Now()) })
		}
		return cloudconn.IdentityIssuer{Issuer: issuer, JWKS: sent}, nil
	})
	s.runStarts()
	uploads := s.cloud.got()
	require.Len(t, uploads, 2)
	assert.Equal(t, rotated, uploads[1].keys)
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
