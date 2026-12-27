// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudidentity_test

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang-jwt/jwt/v5"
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
	serverID = "01900000-0000-7000-8000-000000000042"
	cloudURL = "https://console.example.com"
	issuer   = cloudURL + "/oidc/servers/" + serverID
)

// upload is one request that fakeCloud got.
type upload struct {
	at   time.Time
	keys []string
}

// fakeCloud is Dagu Cloud. It serves what it is sent unless answer says
// otherwise. It replaces keys that it serves only with a proof, and an upload
// that it refuses for the lack of one is not in uploads.
type fakeCloud struct {
	license atomic.Value
	// hang makes it answer nothing.
	hang bool

	mu      sync.Mutex
	uploads []upload
	answer  answerFunc
	// before runs once, when an upload is on its way, and after runs once, when
	// the answer to one that it took is.
	before, after func()
	// held are the keys that it serves.
	held []identity.JWK
	// allowed is the ID of a new key that may give the proof, since an owner
	// allowed it.
	allowed string
	// behind is how far its clock is behind the server's.
	behind time.Duration
}

// allowPage is where an owner allows a server's new key.
const allowPage = cloudURL + "/servers/act-1/settings"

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

// serves returns the IDs of the keys that verifiers find.
func (c *fakeCloud) serves() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return idsOf(c.held)
}

func idsOf(keys []identity.JWK) []string {
	var ids []string
	for _, key := range keys {
		ids = append(ids, key.ID)
	}
	return ids
}

// allow does what an owner does for a server that lost its keys.
func (c *fakeCloud) allow(keyID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.allowed = keyID
}

// setBehind sets how far its clock is behind the server's.
func (c *fakeCloud) setBehind(behind time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.behind = behind
}

// checkProof refuses, as Dagu Cloud does, to replace the keys it serves with
// keys unless one of them signed proof for exactly those.
func (c *fakeCloud) checkProof(keys identity.JWKS, proof string) error {
	sent := idsOf(keys.Keys)
	if len(c.held) == 0 || slices.Equal(slices.Sorted(slices.Values(sent)), slices.Sorted(slices.Values(idsOf(c.held)))) {
		return nil
	}
	provers := slices.Clone(c.held)
	for _, key := range keys.Keys {
		if key.ID == c.allowed {
			provers = append(provers, key)
		}
	}
	required := &cloudconn.RefusalError{Status: http.StatusConflict, Code: cloudconn.CodeKeyProofRequired,
		Message: "a proof is required", ConnectURL: allowPage, KeyIDs: idsOf(provers)}
	if proof == "" {
		return required
	}
	var claims struct {
		jwt.RegisteredClaims
		Keys []string `json:"keys"`
	}
	_, err := jwt.ParseWithClaims(proof, &claims, func(token *jwt.Token) (any, error) {
		i := slices.IndexFunc(provers, func(key identity.JWK) bool { return key.ID == token.Header["kid"] })
		if i < 0 {
			return nil, required
		}
		modulus, err := base64.RawURLEncoding.DecodeString(provers[i].Modulus)
		return &rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: 65537}, err
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(serverID), jwt.WithSubject(serverID),
		jwt.WithAudience(issuer+"/keys"), jwt.WithIssuedAt(), jwt.WithExpirationRequired(), jwt.WithLeeway(5*time.Minute),
		jwt.WithTimeFunc(func() time.Time { return time.Now().Add(-c.behind) }))
	if errors.Is(err, required) {
		return required
	}
	if errors.Is(err, jwt.ErrTokenExpired) || errors.Is(err, jwt.ErrTokenUsedBeforeIssued) {
		return &cloudconn.RefusalError{Status: http.StatusConflict, Code: cloudconn.CodeClockSkew, Message: "the proof has expired"}
	}
	if err != nil || !slices.Equal(claims.Keys, sent) {
		return &cloudconn.RefusalError{Status: http.StatusBadRequest, Code: "invalid_request", Message: fmt.Sprint("invalid proof: ", err)}
	}
	return nil
}

func (c *fakeCloud) PublishIdentityKeys(ctx context.Context, keys identity.JWKS, proof string) (cloudconn.IdentityIssuer, error) {
	c.mu.Lock()
	before := c.before
	c.before = nil
	c.mu.Unlock()
	if before != nil {
		before()
	}
	sent := upload{at: time.Now(), keys: idsOf(keys.Keys)}
	c.mu.Lock()
	answer := c.answer
	if answer == nil && !c.hang {
		if err := c.checkProof(keys, proof); err != nil {
			c.mu.Unlock()
			return cloudconn.IdentityIssuer{}, err
		}
		c.held, c.allowed = keys.Keys, ""
	}
	c.uploads = append(c.uploads, sent)
	after := c.after
	c.after = nil
	c.mu.Unlock()
	if after != nil {
		after()
	}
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

// server is a Dagu server that is connected to Dagu Cloud, with one key.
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
			ID: identitytest.ServerID(serverID), CloudURL: cloudURL,
			Licensed: func(context.Context) (bool, error) { return true, nil },
		},
		state: &memory{}, audit: &auditLog{}, log: &bytes.Buffer{},
	}
	s.cloud.license.Store("lic-1")
	_, err := identity.EnsureKeys(t.Context(), s.keys, time.Now())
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

func replaceAll(set identity.KeySet) (identity.KeySet, error) { return set.ReplaceCurrent(time.Now()) }

// published returns the IDs of the keys that the server publishes.
func (s *server) published() []string {
	set, err := s.keys.Keys(s.t.Context())
	require.NoError(s.t, err)
	return idsOf(set.JWKS(time.Now()).Keys)
}

// A start uploads the keys once, also when Dagu Cloud acknowledged them before:
// the record of that may be older than what Dagu Cloud has.
func TestUploadAtStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		started := time.Now().UTC()
		uploader, stop := s.start()
		require.Len(t, s.cloud.got(), 1)
		assert.Len(t, s.cloud.got()[0].keys, 1)
		assert.Equal(t, cloudidentity.Status{AcknowledgedAt: started}, uploader.Status(t.Context()))
		time.Sleep(24 * time.Hour)
		stop()

		uploader, stop = s.start()
		time.Sleep(24 * time.Hour)
		stop()
		assert.Len(t, s.cloud.got(), 2, "a start")
		assert.Equal(t, started, uploader.Status(t.Context()).AcknowledgedAt, "Dagu Cloud has had the keys since then")
		s.runStarts()
		assert.Len(t, s.cloud.got(), 2, "a run sends acknowledged keys never again")

		keys := s.rotate(addNext)
		uploader, stop = s.start()
		require.Len(t, s.cloud.got(), 3)
		assert.Equal(t, keys, s.cloud.got()[2].keys)
		assert.False(t, uploader.Status(t.Context()).AcknowledgedAt.IsZero())
		stop()

		s.cloud.license.Store("lic-2")
		_, stop = s.start()
		stop()
		assert.Len(t, s.cloud.got(), 4, "another license may be another workspace's")
		assert.Empty(t, s.audit.entries)
	})
}

// A run's process makes the first key. The server creates none by itself, and
// learns of that one when it is asked for the status.
func TestStatusFindsNewKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		s.keys = &identitytest.KeyStore{}
		uploader, stop := s.start()
		defer stop()
		_, err := s.keys.Keys(t.Context())
		require.ErrorIs(t, err, identity.ErrNoKeySet, "a server that uses no identity gets no key")
		assert.Zero(t, uploader.Status(t.Context()))

		keys, err := identity.EnsureKeys(t.Context(), s.keys, time.Now())
		require.NoError(t, err)
		require.Empty(t, s.cloud.got())
		assert.Zero(t, uploader.Status(t.Context()))
		synctest.Wait()
		require.Len(t, s.cloud.got(), 1)
		assert.Equal(t, []string{keys[0].ID}, s.cloud.got()[0].keys)
		assert.False(t, uploader.Status(t.Context()).AcknowledgedAt.IsZero())
	})
}

// Dagu Cloud drops a retired key 20 minutes after it retired, also when the
// server restarts in between, and nothing else is sent but the keys of a start.
func TestRetiredKeyLeaves(t *testing.T) {
	t.Parallel()
	for name, restart := range map[string]struct {
		after, down time.Duration
		uploads     int
	}{
		"Running":        {uploads: 3},
		"RestartsBefore": {after: 5 * time.Minute, down: time.Minute, uploads: 4},
		"DownMeanwhile":  {after: 5 * time.Minute, down: time.Hour, uploads: 3},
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
				require.Len(t, s.cloud.got(), restart.uploads)
				assert.Equal(t, upload{at: retired, keys: keys}, s.cloud.got()[1])
				assert.Equal(t, upload{at: want, keys: keys[1:]}, s.cloud.got()[restart.uploads-1])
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
		assert.Equal(t, cloudidentity.Status{Error: "cloud is down"}, uploader.Status(t.Context()))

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
// when they or the license changed, and when the server starts.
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

// Whoever has the workspace's server key can send Dagu Cloud keys for this
// server's ID, so it replaces keys only with a proof from one of them. Every
// rotation has one, whatever became of the uploads before.
func TestKeysReplacedWithProof(t *testing.T) {
	t.Parallel()
	down := func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
		return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
	}
	for name, change := range map[string]func(*server){
		"Rotation": func(s *server) { s.rotate(addNext) },
		"Leak":     func(s *server) { s.rotate(replaceAll) },
		"RotationsWhileDown": func(s *server) {
			s.cloud.respond(down)
			for range 2 {
				s.rotate(addNext, activateNext)
				time.Sleep(time.Hour)
			}
			s.cloud.respond(nil)
		},
		"FourRotationsAtOnce": func(s *server) {
			s.rotate(addNext, activateNext, addNext, activateNext, addNext, activateNext, addNext)
		},
		"LeaksWhileDown": func(s *server) {
			s.cloud.respond(down)
			s.rotate(addNext, replaceAll, replaceAll)
			s.cloud.respond(nil)
		},
		// Dagu Cloud then has a key that the server never knew it has.
		"LeakAfterLostAnswer": func(s *server) {
			set, err := s.keys.Keys(s.t.Context())
			require.NoError(s.t, err)
			s.cloud.respond(down)
			s.rotate(addNext, activateNext, addNext)
			next, err := s.keys.Keys(s.t.Context())
			require.NoError(s.t, err)
			s.cloud.held = slices.DeleteFunc(next.JWKS(time.Now()).Keys, func(key identity.JWK) bool { return key.ID == set[0].ID })
			s.rotate(replaceAll)
			s.cloud.respond(nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				uploader, stop := s.start()
				defer stop()
				change(s)
				uploader.KeysChanged()
				synctest.Wait()
				assert.Equal(t, s.published(), s.cloud.serves())
				status := uploader.Status(t.Context())
				assert.Empty(t, status.Error)
				assert.False(t, status.AcknowledgedAt.IsZero())
				set, err := s.keys.Keys(t.Context())
				require.NoError(t, err)
				assert.Len(t, set, len(s.published()), "a private key is kept after Dagu Cloud dropped its key")
			})
		})
	}
}

// A server without any of the keys that Dagu Cloud has says what to do, and
// needs no restart once an owner allowed its new key.
func TestLostKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		_, stop := s.start()
		stop()
		lost := s.cloud.serves()

		s.keys, s.state = &identitytest.KeyStore{}, &memory{}
		_, err := identity.EnsureKeys(t.Context(), s.keys, time.Now())
		require.NoError(t, err)
		uploader, stop := s.start()
		defer stop()
		fresh := s.published()
		status := uploader.Status(t.Context())
		assert.Zero(t, status.AcknowledgedAt)
		assert.Contains(t, status.Error, fresh[0])
		assert.Contains(t, status.Error, allowPage)
		s.runStarts()
		time.Sleep(time.Hour)
		assert.Equal(t, lost, s.cloud.serves())

		s.cloud.allow(fresh[0])
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		assert.Equal(t, fresh, s.cloud.serves())
		assert.Empty(t, uploader.Status(t.Context()).Error)
	})
}

// A restored data directory brings back older keys, and a record that Dagu
// Cloud has them.
func TestRestoredDataDirectory(t *testing.T) {
	t.Parallel()
	// restore rotates the keys after a backup and starts the server with it.
	restore := func(t *testing.T, changes ...func(identity.KeySet) (identity.KeySet, error)) (s *server, uploader *cloudidentity.Uploader) {
		s = newServer(t)
		s.rotate(addNext)
		_, stop := s.start()
		time.Sleep(time.Hour)
		stop()
		keys, err := s.keys.Keys(t.Context())
		require.NoError(t, err)
		record, _, err := s.state.Load(t.Context())
		require.NoError(t, err)

		s.rotate(changes...)
		_, stop = s.start()
		time.Sleep(time.Hour)
		stop()
		require.Len(t, s.cloud.serves(), 1)

		s.rotate(func(identity.KeySet) (identity.KeySet, error) { return keys, nil })
		require.NoError(t, s.state.Save(t.Context(), record))
		uploader, stop = s.start()
		t.Cleanup(stop)
		return s, uploader
	}

	// The next key of the backup is the one that Dagu Cloud has.
	t.Run("AfterRotation", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, uploader := restore(t, activateNext)
			assert.Equal(t, s.published(), s.cloud.serves())
			status := uploader.Status(t.Context())
			assert.Equal(t, time.Now().UTC(), status.AcknowledgedAt)
			assert.Equal(t, time.Now().UTC().Add(time.Hour), status.NextActivatableAt, "the time of the backup's record does not count")
		})
	})

	// The backup may hold the key that leaked.
	t.Run("AfterLeak", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, uploader := restore(t, replaceAll)
			served := s.cloud.serves()
			time.Sleep(24 * time.Hour)
			assert.Equal(t, served, s.cloud.serves())
			assert.NotContains(t, s.published(), served[0])
			status := uploader.Status(t.Context())
			assert.Zero(t, status.AcknowledgedAt)
			assert.Contains(t, status.Error, allowPage)
			require.ErrorIs(t, uploader.CheckActivation(t.Context()), identity.ErrRotationRefused)

			// The restored key may be the one that leaked, so the message says how
			// to replace it, and then names the fresh key.
			restored := s.published()[0]
			require.Contains(t, status.Error, "allow the new key "+restored)
			assert.Contains(t, status.Error, "'dagu identity rotate replace'")
			s.rotate(replaceAll)
			uploader.KeysChanged()
			synctest.Wait()
			assert.Contains(t, uploader.Status(t.Context()).Error, "allow the new key "+s.published()[0])
			assert.NotContains(t, uploader.Status(t.Context()).Error, restored)
		})
	})
}

// A wrong clock spoils every proof. The keys are sent once it is right, so a
// leaked key does not stay published.
func TestWrongClock(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]time.Duration{"Ahead": time.Hour, "Behind": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newServer(t)
				uploader, stop := s.start()
				defer stop()
				leaked := s.cloud.serves()
				s.cloud.setBehind(behind)
				s.rotate(replaceAll)
				uploader.KeysChanged()
				time.Sleep(24 * time.Hour)
				synctest.Wait()
				require.Equal(t, leaked, s.cloud.serves())
				status := uploader.Status(t.Context())
				assert.Zero(t, status.AcknowledgedAt)
				assert.Contains(t, status.Error, "clock")

				s.cloud.setBehind(0)
				time.Sleep(5 * time.Minute)
				synctest.Wait()
				assert.Equal(t, s.published(), s.cloud.serves())
				assert.Empty(t, uploader.Status(t.Context()).Error)
				stop()
				assert.Equal(t, 1, bytes.Count(s.log.Bytes(), []byte("level=WARN")))
			})
		})
	}
}

// An upload that was on its way when the keys were replaced for a leak has no
// proof from the new key, so it cannot bring the leaked key back.
func TestLateUploadKeepsLeakedKeyOut(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.rotate(addNext)
	s.runStarts()
	s.rotate(activateNext, addNext)
	s.cloud.before = func() {
		s.rotate(replaceAll)
		s.runStarts()
	}
	s.runStarts()
	assert.Equal(t, s.published(), s.cloud.serves())
	for _, sent := range s.cloud.got()[1:] {
		assert.Equal(t, s.published(), sent.keys)
	}
	assert.NotContains(t, s.log.String(), "level=WARN")
}

// The answer to an upload says nothing about keys that it did not hold. One of
// them may be the only one that can prove the next upload.
func TestLateAnswerKeepsNewerKey(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.runStarts()
	s.rotate(replaceAll)
	s.cloud.after = func() {
		s.rotate(replaceAll)
		s.runStarts()
		s.rotate(replaceAll)
	}
	s.runStarts()
	assert.Equal(t, s.published(), s.cloud.serves())
	assert.NotContains(t, s.log.String(), "level=WARN")
}

// Dagu Cloud stops serving the keys that it took once the license is revoked, so
// its refusal of the same keys counts, also while it cannot be reached since.
func TestRefusedAfterAccepted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		_, stop := s.start()
		stop()

		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, &cloudconn.RefusalError{Status: http.StatusUnauthorized}
		})
		uploader, stop := s.start()
		got := uploader.Status(t.Context())
		stop()
		assert.Zero(t, got.AcknowledgedAt)
		assert.Contains(t, got.Error, "renew the server's license")
		s.log.Reset()
		s.runStarts()
		assert.Contains(t, s.log.String(), "renew the server's license")
		assert.Len(t, s.cloud.got(), 2, "a run does not send refused keys again")

		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		uploader, stop = s.start()
		defer stop()
		assert.Equal(t, cloudidentity.Status{Error: "cloud is down"}, uploader.Status(t.Context()))
	})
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
		assert.Zero(t, uploader.Status(t.Context()))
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
		"Down": {wantErr: "cloud is down. It can be activated one hour after Dagu Cloud gets it", change: func(s *server, u *cloudidentity.Uploader) {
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

// A server that was disconnected is told to connect, and not why an upload
// failed before.
func TestCheckActivationNotConnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		var disconnected atomic.Bool
		s.identity.Licensed = func(context.Context) (bool, error) { return !disconnected.Load(), nil }
		uploader, stop := s.start()
		defer stop()
		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
		})
		s.rotate(addNext)
		uploader.KeysChanged()
		synctest.Wait()
		disconnected.Store(true)
		require.EqualError(t, uploader.CheckActivation(t.Context()),
			identity.ErrRotationRefused.Error()+": "+identity.ErrNotConnected.Error())
	})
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

// unreadable is a key store whose keys cannot be read.
type unreadable struct{ identity.KeyStore }

var errUnreadable = errors.New("input/output error")

func (unreadable) Keys(context.Context) (identity.KeySet, error) { return nil, errUnreadable }

type unreadableState struct{ cloudidentity.StateStore }

func (unreadableState) Load(context.Context) ([]byte, bool, error) { return nil, false, errUnreadable }

// Without an issuer, Dagu Cloud can have no key of the server.
func TestCheckActivationWithoutIssuer(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.identity.CloudURL = "http://console.example.com"
	err := cloudidentity.New(s.config()).CheckActivation(t.Context())
	require.ErrorIs(t, err, identity.ErrRotationRefused)
	require.ErrorContains(t, err, "license.cloud_url must be an HTTPS URL")
}

// Whether Dagu Cloud has the next key is then unknown, so it must not sign.
func TestCheckActivationUnreadable(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*cloudidentity.Config){
		"Keys":  func(cfg *cloudidentity.Config) { cfg.Keys = unreadable{cfg.Keys} },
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

// The issuer holds the server ID, so the keys wait until it can be read.
func TestServerIDUnreadable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		var readable atomic.Bool
		s.identity.ID = func() (string, error) {
			if !readable.Load() {
				return "", errUnreadable
			}
			return serverID, nil
		}
		_, stop := s.start()
		defer stop()
		assert.Empty(t, s.cloud.got())
		assert.Contains(t, s.log.String(), errUnreadable.Error())

		readable.Store(true)
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Len(t, s.cloud.got(), 1)
	})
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
		assert.NotContains(t, s.log.String(), "level=WARN")

		s.rotate(addNext)
		s.runStarts()
		assert.Len(t, s.cloud.got(), 2)
	})
}

// A test sends keys that Dagu Cloud answered before, since the record of that
// does not tell what Dagu Cloud serves now.
func TestUploadForTest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		uploader := cloudidentity.New(s.config())
		upload := func() error { return uploader.UploadForTest(s.logged()) }
		require.NoError(t, upload())
		accepted := uploader.Status(t.Context())

		s.cloud.held = nil
		require.NoError(t, upload())
		assert.Equal(t, s.published(), s.cloud.serves(), "a lost copy is back")
		assert.Equal(t, accepted, uploader.Status(t.Context()))

		s.cloud.respond(func(identity.JWKS) (cloudconn.IdentityIssuer, error) {
			return cloudconn.IdentityIssuer{}, &cloudconn.RefusalError{Status: http.StatusUnauthorized}
		})
		err := upload()
		require.ErrorContains(t, err, "renew the server's license")
		assert.Equal(t, cloudidentity.Status{Error: err.Error()}, uploader.Status(t.Context()))
		s.cloud.respond(nil)
		require.NoError(t, upload())
		assert.Equal(t, accepted, uploader.Status(t.Context()))

		s.cloud.hang = true
		started := time.Now()
		require.ErrorIs(t, upload(), context.DeadlineExceeded)
		assert.Equal(t, 5*time.Second, time.Since(started))
		assert.Equal(t, accepted, uploader.Status(t.Context()), "no answer is no refusal")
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

// A server that cannot sign a token gets no key and sends none.
func TestUploadForRunWithoutIssuer(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*server){
		"NotConnected": func(s *server) {
			s.identity.Licensed = func(context.Context) (bool, error) { return false, nil }
		},
		"UnknownLicense": func(s *server) {
			s.identity.Licensed = func(context.Context) (bool, error) { return false, errors.New("unreadable") }
		},
		"NoIssuer": func(s *server) { s.identity.CloudURL = "http://console.example.com" },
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
