// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cloudidentity keeps the keys that Dagu Cloud serves under a server's
// identity issuer equal to those the server publishes (RFC 043).
package cloudidentity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

const (
	// minBackoff and maxBackoff bound the wait before a failed upload is
	// tried again.
	minBackoff = time.Second
	maxBackoff = 5 * time.Minute
)

// auditAction and auditUser are what an audit entry of keys that differ says
// was done, and by whom.
const (
	auditAction = "identity_keys_mismatch"
	auditUser   = "system"
)

// Config is what an Uploader works with.
type Config struct {
	// Keys keeps the server's key set and pinned issuer.
	Keys identity.KeyStore
	// Issuer is the server's issuer at Dagu Cloud. The keys are published
	// only while the server is pinned to it.
	Issuer string
	Cloud  Cloud
	// State keeps what Dagu Cloud last acknowledged.
	State StateStore
	// Audit gets an entry when Dagu Cloud serves other keys than the
	// server's. Nil records none.
	Audit audit.Store
}

// Cloud sends keys to Dagu Cloud with the server's credentials.
type Cloud interface {
	// LicenseID returns the license that the server is connected with, or ""
	// while it is not connected.
	LicenseID() string
	PublishIdentityKeys(ctx context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error)
}

// StateStore keeps one record, which the processes of a server share.
type StateStore interface {
	Load(ctx context.Context) (data []byte, found bool, err error)
	Save(ctx context.Context, data []byte) error
}

// Status is how the server's keys stand at Dagu Cloud.
type Status struct {
	// Hosted reports whether Dagu Cloud is the server's issuer. The other
	// fields are zero when it is not, or when the pinned issuer cannot be
	// read.
	Hosted bool
	// AcknowledgedAt is when Dagu Cloud took the keys that the server
	// publishes now. It is zero while it has not.
	AcknowledgedAt time.Time
	// Error says why the last upload failed, or why the keys cannot be read.
	// It is empty once Dagu Cloud has the keys.
	Error string
}

// Uploader uploads a server's public keys to Dagu Cloud when they change.
type Uploader struct {
	cfg     Config
	changed chan struct{}

	mu sync.Mutex
	// failure is why the last upload failed, or nil.
	failure error
}

// acknowledgment is what Dagu Cloud last took. Another license may be of
// another workspace, where the server has to publish anew.
type acknowledgment struct {
	LicenseID string    `json:"license_id"`
	Issuer    string    `json:"issuer"`
	KeyIDs    []string  `json:"key_ids"`
	At        time.Time `json:"acknowledged_at"`
}

// finalError is a failure that the same keys would meet again, so they are not
// sent again.
type finalError struct{ message string }

func (e *finalError) Error() string { return e.message }

// New returns an Uploader. It sends nothing until Run or Upload is called.
func New(cfg Config) *Uploader {
	return &Uploader{cfg: cfg, changed: make(chan struct{}, 1)}
}

// KeysChanged makes Run look at the key set and the pinned issuer again. Call
// it after either changed. It does not wait for the upload.
func (u *Uploader) KeysChanged() {
	select {
	case u.changed <- struct{}{}:
	default:
	}
}

// Run uploads the keys that the server publishes until ctx is done: at once
// unless Dagu Cloud has acknowledged them, after KeysChanged, and when a
// retired key leaves them. A failed upload is repeated with growing waits. Keys
// that Dagu Cloud refuses for good, or serves differently, are not sent again
// until they change. While the server has another issuer, Run uploads nothing.
func (u *Uploader) Run(ctx context.Context) {
	backoff := minBackoff
	for {
		expiry, err := u.sync(ctx)
		if ctx.Err() != nil {
			return
		}
		u.report(ctx, err)

		var wake <-chan time.Time
		_, final := errors.AsType[*finalError](err)
		switch {
		case err != nil && !final:
			wake = time.After(backoff/2 + rand.N(backoff/2+1)) //nolint:gosec // jitter, not cryptographic
			backoff = min(2*backoff, maxBackoff)
		case !expiry.IsZero():
			// The wait exists only while a retired key is published.
			wake = time.After(time.Until(expiry))
			backoff = minBackoff
		default:
			backoff = minBackoff
		}
		select {
		case <-ctx.Done():
			return
		case <-u.changed:
		case <-wake:
		}
	}
}

// Upload sends the keys once, unless Dagu Cloud has them or is not the server's
// issuer. It is for a command, which does not run long enough for Run.
func (u *Uploader) Upload(ctx context.Context) error {
	_, err := u.sync(ctx)
	return err
}

// Status returns how the server's keys stand at Dagu Cloud. When it finds keys
// that Run does not know of, as after the first token, which another process of
// the server may mint, Run uploads them.
func (u *Uploader) Status(ctx context.Context) Status {
	if hosted, err := u.hosted(ctx); err != nil || !hosted {
		return Status{}
	}
	acknowledgedAt, err := u.acknowledgedAt(ctx)
	if err == nil && acknowledgedAt.IsZero() {
		u.mu.Lock()
		err = u.failure
		u.mu.Unlock()
		if err == nil {
			u.KeysChanged()
		}
	}
	status := Status{Hosted: true, AcknowledgedAt: acknowledgedAt}
	if err != nil {
		status.Error = err.Error()
	}
	return status
}

// acknowledgedAt returns when Dagu Cloud took the keys that the server
// publishes now, or the zero time when it has not.
func (u *Uploader) acknowledgedAt(ctx context.Context) (time.Time, error) {
	set, err := u.cfg.Keys.Keys(ctx)
	if err != nil && !errors.Is(err, identity.ErrNoKeySet) {
		return time.Time{}, err
	}
	acknowledged, err := u.acknowledged(ctx)
	if err != nil || !acknowledged.covers(u.wanted(set.JWKS(time.Now()))) {
		return time.Time{}, err
	}
	return acknowledged.At, nil
}

// sync uploads the keys unless Dagu Cloud acknowledged them, and returns when
// they next change by themselves, or the zero time.
func (u *Uploader) sync(ctx context.Context) (expiry time.Time, err error) {
	hosted, err := u.hosted(ctx)
	if err != nil || !hosted {
		return time.Time{}, err
	}
	// An admin can pin Dagu Cloud before the first token makes a key. The key
	// is then published before a cloud asks for it.
	now := time.Now()
	set, err := identity.EnsureKeys(ctx, u.cfg.Keys, now)
	if err != nil {
		return time.Time{}, err
	}
	expiry = set.NextExpiry(now)
	keys := set.JWKS(now)
	acknowledged, err := u.acknowledged(ctx)
	if err != nil {
		return expiry, err
	}
	wanted := u.wanted(keys)
	if acknowledged.covers(wanted) {
		return expiry, nil
	}

	served, err := u.cfg.Cloud.PublishIdentityKeys(ctx, keys)
	if refusal, ok := errors.AsType[*cloudconn.RefusalError](err); ok && refusal.Code == cloudconn.CodeIssuerElsewhere {
		return expiry, &finalError{fmt.Sprintf("the identity issuer %s belongs to another Dagu Cloud workspace, "+
			"so clouds that trust it refuse this server's tokens; connect the server to that workspace again, "+
			"or choose another issuer with \"dagu identity issuer set\"", u.cfg.Issuer)}
	}
	if err != nil {
		return expiry, err
	}
	if served.Issuer != u.cfg.Issuer || !sameKeys(served.JWKS, keys) {
		u.auditMismatch(ctx, wanted, served)
		return expiry, &finalError{fmt.Sprintf("Dagu Cloud does not serve what this server sent: "+
			"it serves the issuer %q with the keys %q instead of the issuer %q with the keys %q",
			served.Issuer, keyIDs(served.JWKS), wanted.Issuer, wanted.KeyIDs)}
	}
	wanted.At = time.Now().UTC()
	data, err := json.Marshal(wanted)
	if err == nil {
		err = u.cfg.State.Save(ctx, data)
	}
	if err != nil {
		return expiry, fmt.Errorf("save that Dagu Cloud has the identity keys: %w", err)
	}
	logger.Info(ctx, "Identity keys published through Dagu Cloud", tag.URL(u.cfg.Issuer), tag.Count(len(keys.Keys)))
	return expiry, nil
}

// hosted reports whether the server is pinned to its issuer at Dagu Cloud.
func (u *Uploader) hosted(ctx context.Context) (bool, error) {
	pinned, err := u.cfg.Keys.Issuer(ctx)
	return err == nil && pinned == u.cfg.Issuer, err
}

// wanted returns the acknowledgment that keys need, without its time.
func (u *Uploader) wanted(keys identity.JWKS) acknowledgment {
	return acknowledgment{LicenseID: u.cfg.Cloud.LicenseID(), Issuer: u.cfg.Issuer, KeyIDs: keyIDs(keys)}
}

// acknowledged returns what Dagu Cloud last took. A record that cannot be
// decoded counts as none, so the keys are sent again.
func (u *Uploader) acknowledged(ctx context.Context) (acknowledgment, error) {
	data, found, err := u.cfg.State.Load(ctx)
	if err != nil {
		return acknowledgment{}, fmt.Errorf("read which identity keys Dagu Cloud has: %w", err)
	}
	var last acknowledgment
	if !found || json.Unmarshal(data, &last) != nil {
		return acknowledgment{}, nil
	}
	return last, nil
}

// covers reports whether a acknowledges what wanted asks for.
func (a acknowledgment) covers(wanted acknowledgment) bool {
	return a.LicenseID == wanted.LicenseID && a.Issuer == wanted.Issuer && slices.Equal(a.KeyIDs, wanted.KeyIDs)
}

// report keeps err for Status and logs it. A failure that is retried is logged
// once, until another one takes its place.
func (u *Uploader) report(ctx context.Context, err error) {
	u.mu.Lock()
	last := u.failure
	u.failure = err
	u.mu.Unlock()
	if err == nil {
		return
	}
	if _, final := errors.AsType[*finalError](err); final {
		logger.Error(ctx, "Identity keys are not published through Dagu Cloud", tag.Error(err))
	} else if last == nil || last.Error() != err.Error() {
		logger.Warn(ctx, "Identity keys are not published through Dagu Cloud yet; trying again", tag.Error(err))
	}
}

// auditMismatch records that Dagu Cloud serves something else than it was sent.
func (u *Uploader) auditMismatch(ctx context.Context, sent acknowledgment, served cloudconn.IdentityIssuer) {
	if u.cfg.Audit == nil {
		return
	}
	details, err := json.Marshal(map[string]any{
		"issuer":         sent.Issuer,
		"key_ids":        sent.KeyIDs,
		"served_issuer":  served.Issuer,
		"served_key_ids": keyIDs(served.JWKS),
	})
	if err == nil {
		entry := audit.NewEntry(audit.CategorySystem, auditAction, "", auditUser).WithDetails(string(details))
		err = u.cfg.Audit.Append(ctx, entry)
	}
	if err != nil {
		logger.Warn(ctx, "Failed to write the audit entry of differing identity keys", tag.Error(err))
	}
}

// sameKeys reports whether a and b hold the same keys, in any order.
func sameKeys(a, b identity.JWKS) bool {
	return slices.Equal(sortedKeys(a), sortedKeys(b))
}

func sortedKeys(keys identity.JWKS) []identity.JWK {
	return slices.SortedFunc(slices.Values(keys.Keys), func(a, b identity.JWK) int {
		return cmp.Or(strings.Compare(a.ID, b.ID), strings.Compare(a.Modulus, b.Modulus))
	})
}

// keyIDs returns the kid of each key, sorted.
func keyIDs(keys identity.JWKS) []string {
	ids := make([]string, len(keys.Keys))
	for i, key := range keys.Keys {
		ids[i] = key.ID
	}
	slices.Sort(ids)
	return ids
}
