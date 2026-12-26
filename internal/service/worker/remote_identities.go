// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
	// calls lead from the attempt's own run to dagRunID.
	calls []ir.DAGCall
	now   func() time.Time
}

var _ identity.Admission = (*remoteIdentities)(nil)

// Admit asks the coordinator, whose records also name the attempt.
func (s *remoteIdentities) Admit(ctx context.Context, _ string) error {
	err := s.client.AdmitIdentities(ctx, s.owner, &coordinatorv1.AdmitIdentitiesRequest{
		WorkerId: s.run.WorkerID, AttemptKey: s.run.AttemptKey, AttemptId: s.run.AttemptID, ClaimToken: s.claimToken,
		DagName: s.dag.Name, DagRunId: s.dagRunID, Calls: convert.DAGCallsToProto(s.calls),
	})
	if err != nil {
		return coordinatorIdentityError(err)
	}
	return nil
}

func (s *remoteIdentities) Token(ctx context.Context, req identity.TokenRequest) (*identity.Token, error) {
	sent := s.now()
	name := cmp.Or(req.Connection, req.Provider)
	resp, err := s.client.MintIdentityToken(ctx, s.owner, &coordinatorv1.MintIdentityTokenRequest{
		WorkerId: s.run.WorkerID, AttemptKey: s.run.AttemptKey, AttemptId: s.run.AttemptID, ClaimToken: s.claimToken,
		DagName: s.dag.Name, DagRunId: s.dagRunID, Calls: convert.DAGCallsToProto(s.calls),
		Connection: req.Connection, Provider: req.Provider,
		StepName: req.Step, StepRetry: int32(req.StepRetry), //nolint:gosec // A retry count is small.
	})
	if err != nil {
		return nil, identityTokenError(name, err)
	}
	target, err := convert.ProtoToIdentityTarget(resp.GetTarget())
	if err != nil {
		return nil, fmt.Errorf("identity %q: the coordinator answered settings that this worker cannot use: %w", name, err)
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

		CloudLacksKey: resp.GetCloudLacksKey(),
	}, nil
}

// identityTokenError names the identity called name in the coordinator's
// error.
func identityTokenError(name string, err error) error {
	err = coordinatorIdentityError(err)
	if strings.Contains(err.Error(), strconv.Quote(name)) {
		return err
	}
	return fmt.Errorf("identity %q: %w", name, err)
}

// coordinatorIdentityError returns err with the coordinator's own words when it
// answered.
func coordinatorIdentityError(err error) error {
	st, ok := status.FromError(err)
	switch {
	case !ok:
		return err
	case st.Code() == codes.Unimplemented:
		return errIdentityCoordinatorUpgrade
	default:
		return errors.New(st.Message())
	}
}
