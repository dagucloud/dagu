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
	"net/http"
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
	// runTimeout bounds how long a run waits for an upload.
	runTimeout = 5 * time.Second
)

// auditAction and auditUser are what an audit entry of keys that differ says
// was done, and by whom.
const (
	auditAction = "identity_keys_mismatch"
	auditUser   = "system"
)

// sentAgain ends an error that a person resolves outside Dagu.
const sentAgain = "The server then sends its keys again by itself, at the latest for the next run with an identity"

// Config is what an Uploader works with.
type Config struct {
	// Server gives the server's issuer, and whether the server is connected to
	// Dagu Cloud.
	Server identity.Server
	// Keys keeps the server's key set.
	Keys  identity.KeyStore
	Cloud Cloud
	// State keeps what Dagu Cloud last answered.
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
	PublishIdentityKeys(ctx context.Context, keys identity.JWKS, proof string) (cloudconn.IdentityIssuer, error)
}

// StateStore keeps one record, which the processes of a server share. A reader
// never sees a part of a record.
type StateStore interface {
	Load(ctx context.Context) (data []byte, found bool, err error)
	Save(ctx context.Context, data []byte) error
}

// Status is how the server's keys stand at Dagu Cloud. It is zero while the
// server has no key or no issuer.
type Status struct {
	// AcknowledgedAt is when Dagu Cloud took the keys that the server
	// publishes now. It is zero while it has not, and once it refused them
	// since.
	AcknowledgedAt time.Time
	// Error says why Dagu Cloud does not have the keys, or why they cannot be
	// read. It is empty once Dagu Cloud has them, and before the first answer.
	Error string
	// NextActivatableAt is from when the server's next key can sign, since
	// verifiers know it by then. It is zero without a next key, and while Dagu
	// Cloud lacks that key.
	NextActivatableAt time.Time
}

// Uploader uploads a server's public keys to Dagu Cloud when they change. Each
// process of the server may have one.
//
// Keys that Dagu Cloud took, refused in a way that asking again does not clear,
// or serves differently, are sent again only when Run starts, after
// LicenseChanged, and by UploadForTest.
type Uploader struct {
	cfg  Config
	wake chan struct{}

	mu sync.Mutex
	// failure is why Run's last upload failed, or nil. A refusal is not kept
	// here but in the record.
	failure error
	// asked is what the last upload that was looked at is about.
	asked answer
	// askAgain makes Run send keys again that Dagu Cloud answered.
	askAgain bool
}

// record is what Dagu Cloud answered. The processes of a server share it.
type record struct {
	// Accepted is the last upload that Dagu Cloud took. It goes on serving
	// these keys after it refused others. It is zero when Dagu Cloud was
	// found to serve something else since.
	Accepted answer `json:"accepted,omitzero"`
	// Since is when Dagu Cloud first took each key of Accepted.
	Since map[string]time.Time `json:"since,omitempty"`
	// Refused is the last upload that it refused since, in a way that asking
	// again does not clear. The keys can be those of Accepted, which it does not
	// serve any more then, such as those of a license that was revoked.
	Refused answer `json:"refused,omitzero"`
}

// answer is the answer to one upload. It is about those keys, of that license:
// another license may be of another workspace, where the server has to publish
// anew.
type answer struct {
	LicenseID string    `json:"license_id"`
	Issuer    string    `json:"issuer"`
	KeyIDs    []string  `json:"key_ids"`
	At        time.Time `json:"at"`
	// Reason is why Dagu Cloud refused the keys.
	Reason string `json:"reason,omitempty"`
}

// activatableAt returns from when key can sign for issuer: once Dagu Cloud has
// served it for as long as a verifier may go on using the keys it read before.
// It returns the zero time while Dagu Cloud lacks key.
func (r record) activatableAt(issuer string, key identity.Key) time.Time {
	since := r.Since[key.ID]
	if r.Accepted.Issuer != issuer || since.IsZero() {
		return time.Time{}
	}
	if key.CreatedAt.After(since) {
		since = key.CreatedAt
	}
	return since.Add(identity.ActivationDelay)
}

// refusalError is why Dagu Cloud does not have the keys, when sending them
// again would not change that.
type refusalError struct{ reason string }

func (e *refusalError) Error() string { return e.reason }

// New returns an Uploader. It sends nothing by itself.
func New(cfg Config) *Uploader {
	return &Uploader{cfg: cfg, wake: make(chan struct{}, 1)}
}

// issuer returns the server's issuer, or "" when it has none, as for a
// cloud_url without HTTPS. There is nothing to upload then.
func (u *Uploader) issuer() string {
	issuer, _ := u.cfg.Server.IssuerURL()
	return issuer
}

// KeysChanged makes Run look at the keys again. Call it after they changed. It
// does not wait for the upload.
func (u *Uploader) KeysChanged() {
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

// LicenseChanged makes Run send the keys whatever Dagu Cloud answered to them
// before. Call it after the server got another license or other credentials. It
// does not wait for the upload.
func (u *Uploader) LicenseChanged() {
	u.mu.Lock()
	u.askAgain = true
	u.mu.Unlock()
	u.KeysChanged()
}

// Run uploads the keys that the server publishes until ctx is done: at once,
// after KeysChanged and LicenseChanged, and when a retired key leaves them. A
// failed upload is repeated with growing waits. Run creates no key: it uploads
// nothing before the server's first one.
//
// The first upload does not depend on what Dagu Cloud answered before, since a
// restored data directory holds an older answer.
func (u *Uploader) Run(ctx context.Context) {
	backoff := minBackoff
	askAgain := true
	for {
		expiry, err := u.sync(ctx, askAgain)
		if ctx.Err() != nil {
			return
		}
		refused := u.report(ctx, err)
		retry := err != nil && !refused

		var wake <-chan time.Time
		switch {
		case retry:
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
		case <-u.wake:
		case <-wake:
		}
		u.mu.Lock()
		// Keys that were to be sent again are, until Dagu Cloud answers.
		askAgain, u.askAgain = u.askAgain || retry && askAgain, false
		u.mu.Unlock()
	}
}

// UploadForRun sends the keys before a run, or a setup of an identity, needs
// them at the server's issuer. It creates the first key if there is none.
// It returns within a few seconds, and logs a failure as a warning, since the
// caller goes on without the upload. While the server cannot sign a token, it
// does nothing.
func (u *Uploader) UploadForRun(ctx context.Context) { _ = u.uploadOnce(ctx, false) }

// UploadForTest is UploadForRun for a test of an identity, which needs to know
// what Dagu Cloud serves now. So it sends the keys whatever Dagu Cloud answered
// to them before, and also returns the failure that it logs. Without one, Dagu
// Cloud serves exactly these keys, unless the server cannot sign a token.
func (u *Uploader) UploadForTest(ctx context.Context) error { return u.uploadOnce(ctx, true) }

func (u *Uploader) uploadOnce(ctx context.Context, askAgain bool) error {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	if _, err := u.cfg.Server.Issuer(ctx); err != nil {
		// Minting fails for the same reason, and reports it.
		return nil
	}
	_, err := identity.EnsureKeys(ctx, u.cfg.Keys, time.Now())
	if err == nil {
		_, err = u.sync(ctx, askAgain)
	}
	if err != nil {
		logger.Warn(ctx, "Dagu Cloud did not take the server's identity keys, so clouds may refuse its tokens", tag.Error(err))
	}
	return err
}

// Status returns how the server's keys stand at Dagu Cloud. When it finds keys
// that were not sent yet, as after another process of the server changed them,
// Run uploads them.
func (u *Uploader) Status(ctx context.Context) Status {
	if u.issuer() == "" {
		return Status{}
	}
	set, last, err := u.read(ctx)
	if err == nil && len(set) == 0 {
		return Status{}
	}
	var status Status
	if next, ok := nextKey(set); ok {
		status.NextActivatableAt = last.activatableAt(u.issuer(), next)
	}
	question := u.question(set.JWKS(time.Now()))
	refused := last.Refused.isTo(question)
	u.mu.Lock()
	failure, asked := u.failure, u.asked
	u.mu.Unlock()
	switch {
	case err != nil:
		status.Error = err.Error()
	case !refused && last.Accepted.isTo(question):
		status.AcknowledgedAt = last.Accepted.At
	case refused && failure == nil:
		status.Error = last.Refused.Reason
	default:
		if failure != nil {
			status.Error = failure.Error()
		}
		// Run repeats a failed upload of the same keys by itself.
		if failure == nil || !asked.isTo(question) {
			u.KeysChanged()
		}
	}
	return status
}

// CheckActivation fails with identity.ErrRotationRefused when the server's next
// key must not sign yet, because Dagu Cloud does not have it, or not for long
// enough: clouds would refuse every token that it signs. It fails with another
// error when it cannot tell. Without a next key, it does not fail.
func (u *Uploader) CheckActivation(ctx context.Context) error {
	if _, err := u.cfg.Server.IssuerURL(); err != nil {
		return fmt.Errorf("%w: %w", identity.ErrRotationRefused, err)
	}
	set, last, err := u.read(ctx)
	if err != nil {
		return err
	}
	next, ok := nextKey(set)
	if !ok {
		return nil
	}
	allowed := last.activatableAt(u.issuer(), next)
	if allowed.IsZero() {
		if _, err := u.cfg.Server.Issuer(ctx); err != nil {
			// The failure of an earlier upload does not say what is wrong now.
			return fmt.Errorf("%w: %w", identity.ErrRotationRefused, err)
		}
		reason := cmp.Or(u.Status(ctx).Error, "the server is sending it")
		return fmt.Errorf("%w: Dagu Cloud does not have the next key, so clouds that fetch the keys would refuse every token that it signs: %s. "+
			"It can be activated one hour after Dagu Cloud gets it", identity.ErrRotationRefused, reason)
	}
	if time.Now().Before(allowed) {
		return fmt.Errorf("%w: verifiers may not know the next key yet, since Dagu Cloud got it less than an hour ago; it can be activated from %s",
			identity.ErrRotationRefused, allowed.UTC().Format(time.RFC3339))
	}
	return nil
}

func nextKey(set identity.KeySet) (key identity.Key, ok bool) {
	i := slices.IndexFunc(set, func(key identity.Key) bool { return key.State == identity.KeyNext })
	if i < 0 {
		return identity.Key{}, false
	}
	return set[i], true
}

// read returns the server's keys, or none before its first, and what Dagu Cloud
// answered.
func (u *Uploader) read(ctx context.Context) (identity.KeySet, record, error) {
	set, err := u.cfg.Keys.Keys(ctx)
	if err != nil && !errors.Is(err, identity.ErrNoKeySet) {
		return nil, record{}, err
	}
	last, err := u.lastRecord(ctx)
	return set, last, err
}

// sync uploads the keys unless Dagu Cloud answered to them already, or in any
// case with askAgain. It returns when they next change by themselves, or the
// zero time. There is nothing to upload while the server has no key or no
// issuer.
func (u *Uploader) sync(ctx context.Context, askAgain bool) (expiry time.Time, err error) {
	for {
		now := time.Now()
		set, err := u.cfg.Keys.Keys(ctx)
		if errors.Is(err, identity.ErrNoKeySet) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, err
		}
		if _, err := u.cfg.Server.ID(); err != nil {
			return time.Time{}, fmt.Errorf("open the server ID: %w", err)
		}
		if u.issuer() == "" {
			return time.Time{}, nil
		}
		expiry = set.NextExpiry(now)
		keys := set.JWKS(now)
		last, err := u.lastRecord(ctx)
		if err != nil {
			return expiry, err
		}
		question := u.question(keys)
		u.mu.Lock()
		u.asked = question
		u.mu.Unlock()
		if last.Refused.isTo(question) && !askAgain {
			return expiry, &refusalError{last.Refused.Reason}
		}
		if last.Accepted.isTo(question) && !askAgain {
			return expiry, nil
		}
		err = u.send(ctx, set, keys, last)
		if errors.Is(err, identity.ErrKeysLost) && u.changed(ctx, question.KeyIDs, now) {
			// Another process replaced the keys and sent the new ones, so these
			// are no longer the server's.
			continue
		}
		if err != nil {
			return expiry, err
		}
		// Another process may have changed the keys and sent them in the
		// meantime. These ones may have arrived last, and may hold a key that
		// leaked, so the keys are compared again.
		askAgain = false
	}
}

// changed reports whether the server publishes other keys at now than those with
// the IDs sent.
func (u *Uploader) changed(ctx context.Context, sent []string, now time.Time) bool {
	set, err := u.cfg.Keys.Keys(ctx)
	return err == nil && !slices.Equal(keyIDs(set.JWKS(now)), sent)
}

// send uploads keys, which set publishes, and saves Dagu Cloud's answer, given
// what it answered last.
//
// Dagu Cloud replaces keys that it has only with a proof from one of them, and
// says which those are. The record cannot say it, since an upload may have
// arrived although its answer did not.
func (u *Uploader) send(ctx context.Context, set identity.KeySet, keys identity.JWKS, last record) error {
	given := u.question(keys)
	served, err := u.publish(ctx, keys)
	if refused, ok := errors.AsType[*cloudconn.RefusalError](err); ok && refused.Code == cloudconn.CodeKeyProofRequired {
		if last.Accepted.isTo(given) {
			// Dagu Cloud has other keys than the record says, as after a
			// restore of the data directory. So a next key is new to it too.
			last = record{}
			if err := u.save(ctx, last); err != nil {
				return err
			}
		}
		served, err = u.prove(ctx, set, keys, refused)
	}
	var next record
	given.At = time.Now().UTC()
	switch {
	case err != nil:
		if given.Reason = u.refusal(err); given.Reason == "" {
			return err
		}
		next = last
		next.Refused = given
	case served.Issuer != u.issuer() || !sameKeys(served.JWKS, keys):
		u.auditMismatch(ctx, given, served)
		given.Reason = fmt.Sprintf("Dagu Cloud does not serve what this server sent: "+
			"it serves the issuer %q with the keys %q instead of the issuer %q with the keys %q",
			served.Issuer, keyIDs(served.JWKS), given.Issuer, given.KeyIDs)
		next = record{Refused: given}
	default:
		if last.Accepted.isTo(given) {
			// Dagu Cloud only confirmed what it had.
			given.At = last.Accepted.At
		}
		next = record{Accepted: given, Since: make(map[string]time.Time, len(given.KeyIDs))}
		for _, id := range given.KeyIDs {
			next.Since[id] = given.At
			if since, had := last.Since[id]; had && last.Accepted.Issuer == given.Issuer {
				next.Since[id] = since
			}
		}
	}

	if err := u.save(ctx, next); err != nil {
		return err
	}
	if given.Reason != "" {
		return &refusalError{given.Reason}
	}
	logger.Info(ctx, "Identity keys published through Dagu Cloud", tag.URL(u.issuer()), tag.Count(len(keys.Keys)))
	u.dropKeys(ctx, set, given.KeyIDs)
	return nil
}

func (u *Uploader) save(ctx context.Context, answered record) error {
	data, err := json.Marshal(answered)
	if err == nil {
		err = u.cfg.State.Save(ctx, data)
	}
	if err != nil {
		return fmt.Errorf("save Dagu Cloud's answer to the identity keys: %w", err)
	}
	return nil
}

// dropKeys deletes the keys of set that are not among those with the IDs sent,
// now that Dagu Cloud has the latter instead. It leaves every key that is newer
// than set: Dagu Cloud may have that one since. Keys that a failure leaves do no
// harm, and go after the next upload.
func (u *Uploader) dropKeys(ctx context.Context, set identity.KeySet, sent []string) {
	var old []string
	for _, key := range set {
		if !slices.Contains(sent, key.ID) {
			old = append(old, key.ID)
		}
	}
	if len(old) == 0 {
		return
	}
	_, err := u.cfg.Keys.UpdateKeys(ctx, func(latest identity.KeySet) (identity.KeySet, error) {
		return slices.DeleteFunc(latest, func(key identity.Key) bool { return slices.Contains(old, key.ID) }), nil
	})
	if err != nil {
		logger.Warn(ctx, "Failed to delete identity keys that are no longer needed", tag.Error(err))
	}
}

// publish sends keys to Dagu Cloud if the server is connected to it. The
// credentials alone do not tell: those of an activation stay on disk under an
// offline license, and those copied from another server are for the keys of that
// one.
func (u *Uploader) publish(ctx context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	connected, err := u.cfg.Server.Licensed(ctx)
	if err != nil {
		return cloudconn.IdentityIssuer{}, err
	}
	if !connected {
		return cloudconn.IdentityIssuer{}, cloudconn.ErrNotConnected
	}
	return u.cfg.Cloud.PublishIdentityKeys(ctx, keys, "")
}

// prove sends keys, which set publishes, with the proof that refused asks for.
// Its errors for lost keys and a wrong clock say what a person does. Sending the
// keys again clears both then, so neither is a refusal that is kept.
func (u *Uploader) prove(ctx context.Context, set identity.KeySet, keys identity.JWKS, refused *cloudconn.RefusalError) (cloudconn.IdentityIssuer, error) {
	proof, err := set.ProveUpload(u.cfg.Server, refused.KeyIDs, keys, time.Now())
	if errors.Is(err, identity.ErrKeysLost) {
		var current string
		for _, key := range set {
			if key.State == identity.KeyCurrent {
				current = key.ID
			}
		}
		return cloudconn.IdentityIssuer{}, fmt.Errorf("%w, so clouds refuse its tokens. Restore the data directory that has the keys, "+
			"or have an owner of the Dagu Cloud workspace allow the new key %s at %s. If that key may have leaked, as after a restore "+
			"of an old backup, first replace it with 'dagu identity rotate replace'. %s", err, current, refused.ConnectURL, sentAgain)
	}
	if err != nil {
		return cloudconn.IdentityIssuer{}, err
	}
	served, err := u.cfg.Cloud.PublishIdentityKeys(ctx, keys, proof)
	if again, ok := errors.AsType[*cloudconn.RefusalError](err); ok && again.Code == cloudconn.CodeClockSkew {
		return cloudconn.IdentityIssuer{}, errors.New("the clock of this server is wrong, so Dagu Cloud does not take its new keys. " +
			"Set the clock. " + sentAgain)
	}
	return served, err
}

// refusal returns why Dagu Cloud does not take the keys, when err is a refusal
// that asking again does not clear, and "" otherwise.
func (u *Uploader) refusal(err error) string {
	if errors.Is(err, cloudconn.ErrNotConnected) {
		return err.Error()
	}
	refused, ok := errors.AsType[*cloudconn.RefusalError](err)
	switch {
	case !ok:
		return ""
	case refused.Code == cloudconn.CodeIssuerElsewhere:
		return fmt.Sprintf("the identity issuer %s belongs to another Dagu Cloud workspace, "+
			"so clouds that trust it refuse this server's tokens; connect the server to that workspace again and restart it", u.issuer())
	case refused.Status == http.StatusUnauthorized:
		return fmt.Sprintf("%v; renew the server's license or connect the server to Dagu Cloud again, and restart it", refused)
	case refused.Status == http.StatusBadRequest:
		return refused.Error()
	default:
		return ""
	}
}

// question returns what an answer to keys is about.
func (u *Uploader) question(keys identity.JWKS) answer {
	return answer{LicenseID: u.cfg.Cloud.LicenseID(), Issuer: u.issuer(), KeyIDs: keyIDs(keys)}
}

// isTo reports whether a is about what question asks.
func (a answer) isTo(question answer) bool {
	return a.LicenseID == question.LicenseID && a.Issuer == question.Issuer && slices.Equal(a.KeyIDs, question.KeyIDs)
}

// lastRecord returns what Dagu Cloud answered. A record that cannot be decoded
// counts as none, so the keys are sent again.
func (u *Uploader) lastRecord(ctx context.Context) (record, error) {
	data, found, err := u.cfg.State.Load(ctx)
	if err != nil {
		return record{}, fmt.Errorf("read which identity keys Dagu Cloud has: %w", err)
	}
	var last record
	if !found || json.Unmarshal(data, &last) != nil {
		return record{}, nil
	}
	return last, nil
}

// report logs err, keeps it for Status, and reports whether it is a refusal. A
// failure that is retried is logged once, until another one takes its place.
func (u *Uploader) report(ctx context.Context, err error) (refused bool) {
	_, refused = errors.AsType[*refusalError](err)
	u.mu.Lock()
	last := u.failure
	u.failure = err
	if refused {
		u.failure = nil
	}
	u.mu.Unlock()
	if refused {
		logger.Error(ctx, "Identity keys are not published through Dagu Cloud", tag.Error(err))
	} else if err != nil && (last == nil || last.Error() != err.Error()) {
		logger.Warn(ctx, "Failed to send the identity keys to Dagu Cloud; trying again", tag.Error(err))
	}
	return refused
}

// auditMismatch records that Dagu Cloud serves something else than it was sent.
func (u *Uploader) auditMismatch(ctx context.Context, sent answer, served cloudconn.IdentityIssuer) {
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
