// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// TestIdentity trades a token with the provider of an identity, as a run of its
// DAG does, and returns what the provider answered.
func (a *API) TestIdentity(ctx context.Context, request api.TestIdentityRequestObject) (api.TestIdentityResponseObject, error) {
	// The provider gets a token that is as good as a run's, so only who may both
	// write and run the DAG may have it sent. Every role that writes also runs.
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	id, err := a.namedIdentity(ctx, request.Body)
	if err != nil {
		return nil, err
	}
	if err := a.requireDAGWriteForWorkspace(ctx, id.namespace); err != nil {
		return nil, err
	}
	if err := a.requireLibraryWrite(ctx, valueOf(request.Body.Dag), id.definition); err != nil {
		return nil, err
	}
	// Without a server ID, the test itself says why no token can be signed.
	if _, err := a.identitySubject(id); err != nil && !errors.Is(err, identity.ErrNoIssuer) {
		return nil, badConnectionRequest(err.Error())
	}
	tested := probe.Request{Target: id.target, Name: id.name, Namespace: id.namespace, DAG: id.dag}
	if a.identityUploader != nil {
		if err := a.identityUploader.UploadForTest(ctx); err != nil {
			tested.UploadFailure = "an admin finds the reason in the server's log"
			if a.readsServerErrors(ctx) {
				tested.UploadFailure = err.Error()
			}
		}
	}
	result, err := a.identityProber.Test(ctx, tested)
	if a.identityUploader != nil {
		// The test may have created the first key. Dagu Cloud is sent the keys
		// until it has them.
		a.identityUploader.KeysChanged()
	}
	if err != nil {
		return nil, &Error{Code: api.ErrorCodeConflict, Message: a.cannotSign(ctx, err).Error(), HTTPStatus: http.StatusConflict}
	}
	a.auditIdentityTest(ctx, id, result)
	return api.TestIdentity200JSONResponse{
		Ok:        result.Failure == "",
		Error:     ptrOf(result.Failure),
		Issuer:    result.Issuer,
		Subject:   result.Subject,
		Audience:  result.Audience,
		Principal: ptrOf(result.Principal),
		Trust:     result.Trust,
		Notes:     nonNil(result.Notes),
	}, nil
}

// IdentityTestData returns what TestIdentity does, to a caller outside REST
// with the same rights.
func (a *API) IdentityTestData(ctx context.Context, body api.IdentityRequest) (api.IdentityTest, error) {
	request := api.TestIdentityRequestObject{Body: &body}
	if err := a.requireExternalIdentityAccess(ctx, "TestIdentity", request); err != nil {
		return api.IdentityTest{}, err
	}
	resp, err := a.TestIdentity(ctx, request)
	if err != nil {
		return api.IdentityTest{}, err
	}
	answer, ok := resp.(api.TestIdentity200JSONResponse)
	if !ok {
		return api.IdentityTest{}, fmt.Errorf("unexpected identity test response %T", resp)
	}
	return api.IdentityTest(answer), nil
}

// auditIdentityTest records whose token a test of id sent, to which target and
// host, which sub and aud the token had, and the outcome. The entry holds no
// token, and is written also when the client left.
func (a *API) auditIdentityTest(ctx context.Context, id namedIdentity, result *probe.Result) {
	details := map[string]any{
		"identity":  id.name,
		"namespace": cmp.Or(id.namespace, namespace.DefaultName),
		"provider":  string(id.target.Provider),
		"target":    id.target.Name(),
		"host":      result.Host,
		"subject":   result.Subject,
		"audience":  result.Audience,
		"ok":        result.Failure == "",
	}
	if dag := id.dag.String(); dag != "" {
		details["dag"] = dag
	}
	if result.Failure != "" {
		details["reason"] = result.Failure
	}
	a.logAudit(context.WithoutCancel(ctx), audit.CategorySystem, "identity_test", details)
}
