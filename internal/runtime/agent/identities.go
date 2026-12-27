// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
)

// identitySourceOf returns the source of the run's identity tokens. A workflow
// test case gets none, as it reads no connection record: a token would let a
// test act as the DAG.
func identitySourceOf(opts Options) identity.Source {
	if opts.TestSideEffects != nil {
		return nil
	}
	return opts.IdentitySource
}

// chooseAttemptID gives a run whose DAG uses an identity its attempt ID
// before the attempt exists, since its tokens name the attempt and a secret
// may need one before. A run of Options.NewAttemptID gets it here too, and
// every other run gets the ID with its attempt.
func (a *Agent) chooseAttemptID() error {
	usesIdentity := a.identitySource != nil && a.dag.UsesIdentity()
	if a.attemptID != "" || !a.newAttemptID && !usesIdentity {
		return nil
	}
	id, err := dagrun.NewAttemptID()
	if err != nil {
		return err
	}
	a.attemptID = id
	return nil
}

// admitIdentities checks the identities that the DAG uses, before a secret or
// a step needs one.
func (a *Agent) admitIdentities(ctx context.Context) error {
	admission, ok := a.identitySource.(identity.Admission)
	if !ok || !a.dag.UsesIdentity() {
		return nil
	}
	return admission.Admit(ctx, a.attemptID)
}
