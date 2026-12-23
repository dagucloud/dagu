// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

// inlineSubjectNote warns of a sub that names a DAG by its name alone.
var inlineSubjectNote = api.IdentitySetupNote{
	Code: api.IdentitySetupNoteCodeInlineSubject,
	Message: "The sub holds only the name of this DAG, since its file is outside the DAG directory. " +
		"Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. " +
		"For a sub that names the file, keep the file itself in the DAG directory, not a link to it.",
}

// errNoIdentityKey is why a caller who may not create the server's first key
// gets no setup that holds it.
var errNoIdentityKey = errors.New("this server has no signing key yet, and the setup for this provider must hold it. " +
	"Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup")

// GetIdentitySetup returns what the provider of an identity must trust, and
// the documents that make it do so.
func (a *API) GetIdentitySetup(ctx context.Context, request api.GetIdentitySetupRequestObject) (api.GetIdentitySetupResponseObject, error) {
	body := request.Body
	if body == nil {
		return nil, ErrInvalidRequestBody
	}
	owner, err := a.identityOwnerOf(ctx, request.Params.Workspace, body.Dag)
	if err != nil {
		return nil, err
	}
	target, err := a.identityToSetUp(ctx, owner.workspace, body)
	if err != nil {
		return nil, err
	}
	if target.Scope == ir.IdentityScopeDAG && body.Dag == nil {
		return nil, badConnectionRequest("dag is required: the scope of the identity is dag, so its sub names one DAG")
	}

	resp := api.GetIdentitySetup200JSONResponse{
		Provider:      api.ConnectionProviderName(target.Provider),
		Identity:      *toConnectionIdentity(target),
		TrustBoundary: setup.TrustBoundary,
		Notes:         []api.IdentitySetupNote{},
	}
	if err := a.setUpIdentity(ctx, *target, owner, body, &resp); err != nil {
		if refused, ok := errors.AsType[*Error](err); ok {
			return nil, refused
		}
		resp.Error = new(err.Error())
		if errors.Is(err, errNoIdentityKey) {
			resp.ErrorCode = new(api.IdentitySetupErrorCodeNoKey)
		}
	}
	return resp, nil
}

// identityOwner is what the subject of an identity token names besides the
// server.
type identityOwner struct {
	// workspace is the workspace whose connections the DAG uses, as a request
	// names it.
	workspace *string
	// namespace is what the subject names, or empty for the default one.
	namespace string
	// dag is zero for an owner that is no DAG.
	dag identity.DAGRef
}

// identityOwnerOf returns the owner that dagFile, the file name of a DAG, or
// without one rawWorkspace stands for, once the caller may see it.
func (a *API) identityOwnerOf(ctx context.Context, rawWorkspace, dagFile *string) (identityOwner, error) {
	owner := identityOwner{workspace: rawWorkspace}
	if dagFile == nil {
		ws, err := a.connectionOwner(ctx, rawWorkspace, auth.Role.IsSet)
		if err != nil {
			return identityOwner{}, err
		}
		owner.namespace = a.identityNamespace(ws)
		return owner, nil
	}

	if *dagFile == "" {
		return identityOwner{}, badConnectionRequest("dag is empty")
	}
	if err := ir.ValidateDAGName(*dagFile); err != nil {
		return identityOwner{}, badConnectionRequest(err.Error())
	}
	dag, err := a.getDAGForSettings(ctx, *dagFile)
	if err != nil {
		return identityOwner{}, err
	}
	owner.dag = identity.DAGFile{
		Path:       listedPath(dag.SourceFile),
		Name:       dag.Name,
		DAGsDir:    a.config.Paths.DAGsDir,
		LibraryDir: a.config.Paths.AltDAGsDir,
	}.Ref()
	if owner.namespace = a.connectionNamespace(); owner.namespace != "" {
		// Its connections take no workspace.
		if _, err := a.connectionOwner(ctx, rawWorkspace, auth.Role.IsSet); err != nil {
			return identityOwner{}, err
		}
		return owner, nil
	}

	workspaceName := dagWorkspaceName(dag)
	if workspaceName == invalidWorkspaceLabelName {
		return identityOwner{}, badConnectionRequest(fmt.Sprintf("The workspace labels of the DAG %s name no single valid workspace", *dagFile))
	}
	if rawWorkspace != nil {
		given, err := parseConnectionWorkspace(rawWorkspace)
		if err != nil {
			return identityOwner{}, err
		}
		if given != secretpkg.NormalizeWorkspace(workspaceName) {
			return identityOwner{}, badConnectionRequest(fmt.Sprintf(
				"The DAG %s is not of the workspace %s", *dagFile, connectionWorkspaceToAPI(given)))
		}
	}
	owner.workspace, owner.namespace = &workspaceName, workspaceName
	return owner, nil
}

// listedPath returns path with its file name as the directory lists it. A file
// system that ignores case also finds a file by other spellings, which are not
// in the sub of the runs that a schedule starts.
func listedPath(path string) string {
	if !fileutil.IsCaseInsensitiveFS(path) {
		return path
	}
	dir, name := filepath.Split(path)
	// What cannot be listed keeps its spelling.
	entries, _ := os.ReadDir(dir)
	listed := name
	for _, entry := range entries {
		if entry.Name() == name {
			return path
		}
		if strings.EqualFold(entry.Name(), name) {
			listed = entry.Name()
		}
	}
	return filepath.Join(dir, listed)
}

// identityNamespace returns the namespace that the subject of a DAG names
// whose connections belong to ws, or empty for the default one.
func (a *API) identityNamespace(ws string) string {
	if a.connectionNamespace() == "" && ws == secretpkg.GlobalWorkspace {
		return ""
	}
	return ws
}

// identityToSetUp returns the target that body names, with its defaults: that
// of a connection of the workspace, or the one it describes.
func (a *API) identityToSetUp(ctx context.Context, workspace *string, body *api.IdentitySetupRequest) (*ir.IdentityTarget, error) {
	var target *ir.IdentityTarget
	switch {
	case (body.Connection == nil) == (body.Provider == nil):
		return nil, badConnectionRequest("Give either connection, or provider and identity")
	case body.Connection != nil:
		if !a.ConnectionsEnabled() {
			return nil, errConnectionsUnavailable
		}
		if body.Identity != nil {
			return nil, badConnectionRequest("identity is taken only with provider: a connection has its own")
		}
		conn, err := a.getConnection(ctx, *body.Connection, workspace, auth.Role.IsSet)
		if err != nil {
			return nil, err
		}
		if conn.Identity == nil {
			return nil, badConnectionRequest(fmt.Sprintf("Connection %q is no identity connection", conn.Name))
		}
		target = conn.Identity
	default:
		var err error
		if target, err = identityTarget(connection.Provider(*body.Provider), body.Identity); err != nil {
			return nil, err
		}
	}
	return new(target.WithDefaults()), nil
}

// setUpIdentity sets the claims of the tokens for target in resp, and the
// documents that make its provider trust them. The error says why there are no
// documents; resp then holds the claims that are known.
func (a *API) setUpIdentity(ctx context.Context, target ir.IdentityTarget, owner identityOwner, body *api.IdentitySetupRequest, resp *api.GetIdentitySetup200JSONResponse) error {
	status := a.identity.Status(ctx)
	resp.Issuer = ptrOf(status.Issuer)
	resp.IssuerSource = ptrOf(api.IdentityIssuerSource(status.IssuerSource))
	resp.IssuerPinned = status.IssuerPinned

	if body.Dag != nil {
		// A DAG whose path a sub cannot hold gets no token of any scope.
		if _, err := a.identity.Subject(ir.IdentityScopeDAG, owner.namespace, owner.dag); err != nil {
			return err
		}
	}
	subject, err := a.identity.Subject(target.Scope, owner.namespace, owner.dag)
	if err != nil {
		return err
	}
	resp.Subject = &subject
	if target.Scope == ir.IdentityScopeDAG && owner.dag.Source == identity.DAGSourceInline {
		resp.Notes = append(resp.Notes, inlineSubjectNote)
	}
	if status.Err != nil {
		return status.Err
	}
	var jwks []byte
	if setup.HoldsKeys(target.Provider) {
		keys := status.Keys
		if len(keys) == 0 {
			if keys, err = a.createIdentityKey(ctx, owner.workspace); err != nil {
				return err
			}
		}
		if jwks, err = json.Marshal(keys.JWKS(time.Now())); err != nil {
			return err
		}
	}
	existing := setup.Existing{Provider: valueOf(body.ProviderExists), Pool: valueOf(body.PoolExists)}
	if managed := body.ManagedIdentity; managed != nil {
		existing.ManagedIdentity = &setup.AzureManagedIdentity{ResourceGroup: managed.ResourceGroup, Name: managed.Name}
	}
	documents, err := setup.For(target, status.Issuer, subject, jwks, existing)
	if errors.Is(err, setup.ErrNoSetup) {
		return nil
	}
	if err != nil {
		return err
	}
	resp.Terraform = &documents.Terraform
	resp.Cli = &documents.CLI
	if stack := documents.CloudFormation; stack != nil {
		resp.CloudFormation = &api.IdentityCloudFormation{
			Template:        stack.Template,
			TemplateFile:    setup.TemplateFile,
			Cli:             stack.CLI,
			Account:         stack.Account,
			QuickCreateLink: ptrOf(stack.QuickCreateLink),
		}
	}
	return nil
}

// createIdentityKey creates the server's first key after the checks of a new
// connection of workspace. It fails with errNoIdentityKey for a caller who may
// not create one.
func (a *API) createIdentityKey(ctx context.Context, workspace *string) (identity.KeySet, error) {
	ws, err := a.connectionOwner(ctx, workspace, auth.Role.CanManageAudit)
	if err == nil {
		err = a.requireExternalConnectionsWrite(ctx)
	}
	switch {
	case errors.Is(err, errInsufficientPermissions), errors.Is(err, errExternalDenied),
		// The caller has no role for these connections.
		errors.Is(err, errConnectionNotFound):
		return nil, errNoIdentityKey
	case err != nil:
		return nil, err
	}
	if err := a.requireWorkspaceExists(ctx, ws); err != nil {
		return nil, err
	}
	return a.identity.EnsureKeys(ctx)
}

// setIdentityClaims sets in resp what the tokens for conn, an identity
// connection, name. It sets nothing for another connection, and while workload
// identity is off.
func (a *API) setIdentityClaims(ctx context.Context, resp *api.Connection, conn *connection.Connection) {
	if a.identity == nil || !conn.Provider.WorkloadIdentity() {
		return
	}
	prefix, err := a.identity.Subject(ir.IdentityScopeNamespace, a.identityNamespace(conn.Workspace), identity.DAGRef{})
	if err != nil {
		logger.Warn(ctx, "A connection's identity has no subject", tag.Name(conn.Name), tag.Error(err))
		return
	}
	resp.SubjectPrefix = &prefix
	// The setup says why there is no issuer.
	if discovery, err := a.identity.Discovery(ctx); err == nil {
		resp.Issuer = &discovery.Issuer
	}
}

// toDAGIdentities returns the identities that dag names, or nil when it names
// none.
func toDAGIdentities(dag *ir.DAG) *[]api.DAGIdentity {
	uses := dag.IdentityUses()
	if len(uses) == 0 {
		return nil
	}
	identities := make([]api.DAGIdentity, len(uses))
	for i, use := range uses {
		identities[i] = api.DAGIdentity{
			Connection: ptrOf(use.Identity.Connection),
			Identity:   toConnectionIdentity(use.Identity.Target),
			OfDag:      use.OfDAG,
			Steps:      nonNil(use.Steps),
			Secrets:    nonNil(use.Secrets),
		}
		if target := use.Identity.Target; target != nil {
			identities[i].Provider = new(api.ConnectionProviderName(target.Provider))
		}
	}
	return &identities
}
