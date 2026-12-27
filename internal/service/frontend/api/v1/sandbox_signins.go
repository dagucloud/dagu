// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// ListSandboxSignIns lists, for each agent CLI that a person can sign in,
// whether it has a sign-in for a namespace on a host, to a caller who can
// see the DAGs of the namespace (Spec 117, "Agents"). On the host of a
// worker, it gives the ID by which a command there names the namespace.
func (a *API) ListSandboxSignIns(ctx context.Context, request api.ListSandboxSignInsRequestObject) (api.ListSandboxSignInsResponseObject, error) {
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	_, ns, err := a.signInNamespace(ctx, valueOf(request.Params.Namespace), auth.Role.IsSet, func(context.Context) error { return nil })
	if err != nil {
		return nil, err
	}
	list, err := host.SignIns(ctx, ns)
	if err != nil {
		return nil, sandboxHostError(err)
	}
	resp := api.ListSandboxSignIns200JSONResponse{SignIns: make([]api.SandboxSignIn, 0, len(list))}
	if worker != "" && ns.ID != "" {
		resp.NamespaceId = &ns.ID
	}
	for _, in := range list {
		resp.SignIns = append(resp.SignIns, api.SandboxSignIn{Cli: in.CLI, SignedIn: in.SignedIn})
	}
	return resp, nil
}

// DeleteSandboxSignIn deletes the sign-in of an agent CLI for a namespace on
// a host, for an admin.
func (a *API) DeleteSandboxSignIn(ctx context.Context, request api.DeleteSandboxSignInRequestObject) (api.DeleteSandboxSignInResponseObject, error) {
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	ctx, ns, err := a.signInNamespace(ctx, valueOf(request.Params.Namespace), auth.Role.IsAdmin, a.requireAdmin)
	if err != nil {
		return nil, err
	}
	cli := request.Params.Cli
	err = host.SignOut(ctx, ns, cli)
	if err := a.auditHostAction(ctx, "sandbox_sign_out", map[string]any{"cli": cli}, request.Params.Host, worker, err,
		func(err error) error { return signInError(cli, err) }); err != nil {
		return nil, err
	}
	return api.DeleteSandboxSignIn204Response{}, nil
}

// signInNamespace returns the namespace of sign-ins called name, the default
// one when name is empty, with ctx, which names it in the audit log, when the
// role of the caller in it is one that allowed accepts. A namespace that the
// caller cannot see answers 404, as one that does not exist. While
// namespaces are off, serverWide requires the role, and only the default
// namespace has sign-ins.
func (a *API) signInNamespace(ctx context.Context, name string, allowed func(auth.Role) bool, serverWide func(context.Context) error) (context.Context, storage.Namespace, error) {
	name = cmp.Or(name, namespace.DefaultName)
	if !a.NamespacesEnabled() {
		if err := serverWide(ctx); err != nil {
			return nil, storage.Namespace{}, err
		}
		if name != namespace.DefaultName {
			return nil, storage.Namespace{}, signInNamespaceNotFound(name)
		}
		return ctx, storage.Namespace{Name: namespace.DefaultName}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, storage.Namespace{}, err
	}
	access, err := a.namespaceRequests.Get(ctx, user, name)
	switch {
	case errors.Is(err, namespace.ErrNotFound):
		return nil, storage.Namespace{}, signInNamespaceNotFound(name)
	case err != nil:
		return nil, storage.Namespace{}, err
	case !access.Role.IsSet():
		return nil, storage.Namespace{}, signInNamespaceNotFound(name)
	case !allowed(access.Role):
		return nil, storage.Namespace{}, errInsufficientPermissions
	}
	return withAuditNamespace(ctx, access.Namespace), storage.NamespaceOf(access.Namespace), nil
}

// signInNamespaceNotFound is the error of a namespace of sign-ins that the
// caller cannot see.
func signInNamespaceNotFound(name string) error {
	return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("namespace %q not found", name)}
}

// signInError returns the API error of err, an error of the sign-out of cli.
func signInError(cli string, err error) error {
	switch {
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrNoSignIn):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("%s has no sign-in", cli)}
	}
	return sandboxHostError(err)
}
