// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// errIdentityCoordinatorUpgrade fails a token request to a coordinator that
// mints no identity tokens.
var errIdentityCoordinatorUpgrade = errors.New("the coordinator must be upgraded to mint identity tokens for workers")

// remoteIdentities is the source of the identity tokens of one run on a
// worker. The coordinator holds the signing key and mints each token from its
// own records of the run (Spec 116 "Tokens on Workers"). The source keeps no
// token.
type remoteIdentities struct {
	client coordinator.IdentityTokenClient
	owner  serviceregistry.HostInfo
	// run is the attempt that was dispatched to this worker.
	run coordinator.WorkerAttempt
	// claimToken is the claim token of the attempt's task, which proves to the
	// coordinator that the attempt was dispatched to this worker.
	claimToken string
	// dag and dagRunID are the run that uses the tokens: the attempt's, or that
	// of a child DAG in its process.
	dag      *ir.DAG
	dagRunID string
	// call is how a step of the attempt's process called dag, or nil for the
	// attempt's own run.
	call *identity.Call
	now  func() time.Time
}

var _ identity.Admission = (*remoteIdentities)(nil)

// Admit checks each identity that the DAG names on the coordinator, whose
// records also name the attempt.
func (s *remoteIdentities) Admit(ctx context.Context, _ string) error {
	providers := make(map[string]ir.IdentityProvider)
	var checked []ir.Identity
	var errs []error
	check := func(step string, identities []ir.Identity) error {
		for _, named := range identities {
			if slices.Contains(checked, named) {
				continue
			}
			checked = append(checked, named)
			req := identity.TokenRequest{Connection: named.Connection, Step: step}
			if named.Target != nil {
				req.Provider = string(named.Target.Provider)
			}
			_, target, err := s.ask(ctx, req, true)
			if errors.Is(err, errIdentityCoordinatorUpgrade) {
				return err
			}
			if err != nil {
				errs = append(errs, err)
			}
			providers[named.Connection] = target.Provider
		}
		return nil
	}
	if err := check("", s.dag.SecretIdentities()); err != nil {
		return err
	}
	for _, step := range s.dag.IdentitySteps() {
		if err := check(step.Name, step.Identities); err != nil {
			return err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return identity.CheckProviders(s.dag, func(name string) (ir.IdentityProvider, error) { return providers[name], nil })
}

func (s *remoteIdentities) Token(ctx context.Context, req identity.TokenRequest) (*identity.Token, error) {
	sent := s.now()
	resp, target, err := s.ask(ctx, req, false)
	if err != nil {
		return nil, err
	}
	return &identity.Token{
		Value: resp.GetToken(),
		// The coordinator counts the lifetime from its answer, which can take
		// a while to arrive.
		Lifetime: time.Duration(resp.GetLifetimeSeconds())*time.Second - s.now().Sub(sent),
		ID:       resp.GetTokenId(),
		Issuer:   resp.GetIssuer(),
		Subject:  resp.GetSubject(),
		Audience: target.Audience,
		Target:   target,
	}, nil
}

// ask sends req to the coordinator and returns its answer with the settings of
// the identity. An answer to a check holds no token.
func (s *remoteIdentities) ask(ctx context.Context, req identity.TokenRequest, checkOnly bool) (*coordinatorv1.MintIdentityTokenResponse, ir.IdentityTarget, error) {
	name := cmp.Or(req.Connection, req.Provider)
	mint := &coordinatorv1.MintIdentityTokenRequest{
		WorkerId: s.run.WorkerID, AttemptKey: s.run.AttemptKey, AttemptId: s.run.AttemptID, ClaimToken: s.claimToken,
		DagName: s.dag.Name, DagRunId: s.dagRunID,
		Connection: req.Connection, Provider: req.Provider,
		StepName: req.Step, StepRetry: int32(req.StepRetry), //nolint:gosec // A retry count is small.
		CheckOnly: checkOnly,
	}
	if s.call != nil {
		definition := sha256.Sum256(s.call.Definition)
		mint.CallName, mint.DefinitionSha256 = s.call.Name, definition[:]
	}
	resp, err := s.client.MintIdentityToken(ctx, s.owner, mint)
	if err != nil {
		return nil, ir.IdentityTarget{}, identityTokenError(name, err)
	}
	target, err := convert.ProtoToIdentityTarget(resp.GetTarget())
	if err != nil {
		return nil, ir.IdentityTarget{}, fmt.Errorf("identity %q: the coordinator answered settings that this worker cannot use: %w", name, err)
	}
	return resp, target, nil
}

// identityTokenError names the identity called name in the coordinator's
// error.
func identityTokenError(name string, err error) error {
	st, ok := status.FromError(err)
	switch {
	case !ok:
		return fmt.Errorf("identity %q: %w", name, err)
	case st.Code() == codes.Unimplemented:
		return fmt.Errorf("identity %q: %w", name, errIdentityCoordinatorUpgrade)
	default:
		return errors.New(naming("identity", name, st.Message()))
	}
}
