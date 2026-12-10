// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
)

const (
	// renewalCheckInterval is how often a running worker checks whether its
	// certificate is due for renewal.
	renewalCheckInterval = 24 * time.Hour
	// renewalRetryInterval is how long a worker waits after a renewal that
	// failed.
	renewalRetryInterval = time.Hour
)

// errExpired is the failure of a worker whose kept certificate expired and
// that has no worker.invite to enroll again with.
func errExpired() failure {
	return failure{
		cause: "This worker's certificate expired",
		next:  `Get a new command from "Add worker" to add it again.`,
	}
}

// renewalDue reports whether the worker certificate leaf is due for renewal
// at now: less than two thirds of its validity remain. Durations saturate,
// so a certificate with no expiry date never is.
func renewalDue(leaf *x509.Certificate, now time.Time) bool {
	validity := leaf.NotAfter.Sub(leaf.NotBefore)
	return leaf.NotAfter.Sub(now) < validity/3*2
}

// expired reports whether the certificate of c has expired at now.
func (c *credential) expired(now time.Time) bool {
	return now.After(c.cert.Leaf.NotAfter)
}

// startRenewal renews the worker certificate in the background, by Spec 108
// §Renewal, until ctx ends or the membership closes. It does nothing for a
// membership that renews nothing or already renews.
func (m *Membership) startRenewal(ctx context.Context) {
	if m.opts.renew == nil || m.stopRenewal != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	m.stopRenewal = cancel
	m.renewalDone = make(chan struct{})
	go m.keepRenewed(ctx)
}

// keepRenewed checks at once, and then once a day, whether the worker
// certificate is due for renewal, and renews it when it is. A failed renewal
// is tried again an hour later. A refusal as revoked is handled as on any
// other call of the worker, and ends the renewals.
func (m *Membership) keepRenewed(ctx context.Context) {
	defer close(m.renewalDone)
	for {
		wait := renewalCheckInterval
		if err := m.renewIfDue(ctx); err != nil {
			// A refusal that arrives as the worker stops is still kept.
			switch {
			case coordinator.IsWorkerRemoved(err):
				m.refused(ctx)
				return
			case ctx.Err() != nil:
				return
			}
			logger.Warn(ctx, "Failed to renew the worker certificate", tag.Error(err), tag.Interval(renewalRetryInterval))
			wait = renewalRetryInterval
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// renewIfDue renews the worker certificate when it is due, with the first
// coordinator in worker.coordinators that renews it. It returns a refusal as
// revoked at once, the error of keeping a renewed certificate, and otherwise
// the last coordinator's error when none renewed it.
func (m *Membership) renewIfDue(ctx context.Context) error {
	cred := m.currentCredential()
	if cred == nil || cred.removed || !renewalDue(cred.cert.Leaf, time.Now()) {
		return nil
	}
	var last error
	for _, address := range m.cfg.Worker.Coordinators {
		cert, err := m.opts.renew(ctx, m.config, address)
		if err == nil {
			return m.keepRenewal(ctx, cert)
		}
		if coordinator.IsWorkerRemoved(err) || ctx.Err() != nil {
			return err
		}
		logger.Debug(ctx, "Worker certificate not renewed", tag.Addr(address), tag.Error(err))
		last = err
	}
	return last
}

// keepRenewal keeps renewal, the renewed certificate for its key, when the
// worker keeps its credential, and then makes the worker present it on every
// later connection. A renewal it cannot keep leaves the current certificate
// in use, so a later attempt keeps the next one. A credential that a refusal
// as revoked marked meanwhile stays as it is.
func (m *Membership) keepRenewal(ctx context.Context, renewal tls.Certificate) error {
	m.credMu.Lock()
	defer m.credMu.Unlock()
	if m.cred == nil || m.cred.removed {
		return nil
	}
	cert := tls.Certificate{Certificate: renewal.Certificate, PrivateKey: m.cred.cert.PrivateKey, Leaf: renewal.Leaf}
	renewed := *m.cred
	renewed.cert = cert
	if m.lock != nil {
		if err := m.store.save(&renewed); err != nil {
			return fmt.Errorf("keep the renewed certificate: %s", reason(err))
		}
	}
	m.cred = &renewed
	m.config.ReplaceWorkerCertificate(cert)
	logger.Info(ctx, "Worker certificate renewed",
		slog.String("certificate-id", cert.Leaf.Subject.CommonName),
		slog.Time("expires-at", cert.Leaf.NotAfter),
	)
	return nil
}

// currentCredential returns the credential the worker uses, nil until it
// enrolls or on the peer token.
func (m *Membership) currentCredential() *credential {
	m.credMu.Lock()
	defer m.credMu.Unlock()
	return m.cred
}
