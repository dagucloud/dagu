// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// errCannotSign stands for the reason of a server that cannot sign tokens, for
// a caller who may not read it.
var errCannotSign = errors.New("the server cannot sign identity tokens, so it has no setup to show. An admin finds the reason in the server's log")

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
		switch {
		case errors.Is(err, errNoIdentityKey):
			resp.ErrorCode = new(api.IdentitySetupErrorCodeNoKey)
		case errors.Is(err, identity.ErrNotConnected):
			resp.ErrorCode = new(api.IdentitySetupErrorCodeNotConnected)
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
	name, err := a.listedDAGName(ctx, *dagFile)
	if err != nil {
		return identityOwner{}, err
	}
	dag, err := a.getDAGForSettings(ctx, name)
	if err != nil {
		return identityOwner{}, err
	}
	owner.dag = identity.DAGFile{
		Path:       dag.SourceFile,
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

// listedDAGName returns name, or the file name that the directory of its DAG
// lists when the two differ. A file system that ignores case also finds a DAG by
// other spellings, which are not in the sub of the runs that a schedule starts.
func (a *API) listedDAGName(ctx context.Context, name string) (string, error) {
	path, err := a.dagRepository.Locate(ctx, name)
	if err != nil || path == "" || !fileutil.IsCaseInsensitiveFS(path) {
		// Loading the DAG says why there is none.
		return name, nil
	}
	entries, err := fileutil.ReadDir(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("list the directory of the DAG %s: %w", name, err)
	}
	found, listed := filepath.Base(path), name
	for _, entry := range entries {
		if entry.Name() == found {
			return name, nil
		}
		if strings.EqualFold(entry.Name(), found) {
			listed = entry.Name()
		}
	}
	return listed, nil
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
	if status.ServerID == "" {
		// No sub is known either.
		return a.cannotSign(ctx, status.Err)
	}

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
		return a.cannotSign(ctx, status.Err)
	}
	holdsKeys, keys := setup.HoldsKeys(target.Provider), status.Keys
	if len(keys) == 0 {
		// Without a key, only a setup that holds the keys cannot be made.
		if keys, err = a.createIdentityKey(ctx, owner.workspace); err != nil && (holdsKeys || !errors.Is(err, errNoIdentityKey)) {
			return err
		}
	}
	var jwks []byte
	if holdsKeys {
		if jwks, err = json.Marshal(keys.JWKS(time.Now())); err != nil {
			return err
		}
	}
	if len(keys) > 0 && a.identityUploader != nil {
		if !holdsKeys {
			// The provider reads the keys at the issuer.
			a.identityUploader.UploadForRun(ctx)
		}
		a.identityUploader.KeysChanged()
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
			Template:     stack.Template,
			TemplateFile: setup.TemplateFile,
			Cli:          stack.CLI,
			Account:      stack.Account,
		}
	}
	return nil
}

// cannotSign logs cause, why the server cannot sign a token, and returns it for
// an admin. It can name files of the server, so another caller gets
// errCannotSign, as does everyone while an external policy, which knows no
// admin, decides. Every caller learns that the server is not connected.
func (a *API) cannotSign(ctx context.Context, cause error) error {
	if errors.Is(cause, identity.ErrNotConnected) {
		return identity.ErrNotConnected
	}
	logger.Warn(ctx, "The setup of an identity cannot be made: the server cannot sign tokens", tag.Error(cause))
	if _, external := a.externalSubject(ctx); external || a.requireAdmin(ctx) != nil {
		return errCannotSign
	}
	return cause
}

// createIdentityKey creates the server's first key for a caller who may create
// connections of workspace, and fails with errNoIdentityKey for another one.
func (a *API) createIdentityKey(ctx context.Context, workspace *string) (identity.KeySet, error) {
	_, err := a.connectionOwner(ctx, workspace, auth.Role.CanManageAudit)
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
	keys, err := a.identity.EnsureKeys(ctx)
	if err != nil {
		return nil, a.cannotSign(ctx, err)
	}
	return keys, nil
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
	if issuer, err := a.identity.IssuerURL(); err == nil {
		resp.Issuer = &issuer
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
