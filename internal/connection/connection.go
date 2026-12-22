// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"fmt"
	"regexp"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Key identifies a connection. A name is unique in its owner.
type Key struct {
	// Workspace is the owner: a workspace name, or secret.GlobalWorkspace
	// for the connections of DAGs without a workspace label, or, while
	// namespaces are on, a namespace name as the registry spells it. It is
	// empty for the notification connection.
	Workspace string
	Name      string
}

// NotificationName is the name of the notification connection, the one
// connection that the notification SMTP settings own.
const NotificationName = "notifications"

// NotificationKey returns the key of the notification connection, which
// belongs to no workspace.
func NotificationKey() Key {
	return Key{Name: NotificationName}
}

// Connection is the metadata of one authorized account. Its tokens are in
// its TokenState.
type Connection struct {
	// ID tells a connection apart from an earlier one with the same Key.
	// The store assigns it when the connection is created.
	ID        string
	Workspace string
	Name      string
	Provider  Provider
	// App is the ID of the App that holds the client, or the shared key of a
	// model connection. It is empty for a model connection with its own key
	// or none, for a static mcp connection, and for an identity connection.
	App      string
	Grant    Grant
	Services []Service
	// Scopes are requested beyond those of the services' presets.
	Scopes []string
	// BoundHosts may receive the token beyond the services' presets.
	BoundHosts []string
	// Resource is the canonical server URL of an MCP connection. A static
	// one keeps only the URL's origin here; the full URL can hold a secret,
	// so it is in its StaticCredential.
	Resource         string
	AllowTokenExport bool
	// Model is set only for ProviderModel.
	Model *ModelSettings
	// Identity is what an identity connection reaches. It is set only for a
	// provider with WorkloadIdentity.
	Identity *ir.IdentityTarget
	Holder   Holder
	// CloudAccount is the account that Dagu Cloud keys a cloud-held
	// connection by: a GitHub account's numeric ID.
	CloudAccount string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Service is a preset service a connection uses, such as gmail.
type Service struct {
	Name   string
	Access Access
}

// Grant is the OAuth grant a connection obtains its tokens with, or how a
// connection without OAuth authorizes its requests.
type Grant string

const (
	GrantAuthorizationCode Grant = "authorization_code"
	GrantDeviceCode        Grant = "device_code"
	GrantClientCredentials Grant = "client_credentials"
	// GrantAPIKey is a model connection with its own key, or on a shared
	// key.
	GrantAPIKey Grant = "api_key"
	// GrantNone is a model connection of a local model, with no key.
	GrantNone Grant = "none"
	// GrantStatic is an mcp connection with a fixed token or headers.
	GrantStatic Grant = "static"
	// GrantWorkloadIdentity is an identity connection, whose target trusts
	// the tokens this server signs.
	GrantWorkloadIdentity Grant = "workload_identity"
)

// Access is the level of access a connection asks of a service.
type Access string

const (
	AccessRead  Access = "read"
	AccessWrite Access = "write"
)

// Holder says who keeps a connection's tokens.
type Holder string

const (
	// HolderLocal is this server.
	HolderLocal Holder = "local"
	// HolderCloud is Dagu Cloud, which holds the connections of a cloud-held
	// provider. It is refused for any other.
	HolderCloud Holder = "cloud"
)

// namePattern holds lowercase letters, digits, and hyphens, starting with a
// letter or digit so that a name never reads as a command-line flag.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Key returns the key that identifies c.
func (c *Connection) Key() Key {
	return Key{Workspace: c.Workspace, Name: c.Name}
}

// Validate reports whether the connection can be stored. A reserved holder
// fails with ErrReserved; any other invalid field fails with ErrInvalid.
func (c *Connection) Validate() error {
	if err := c.Key().Validate(); err != nil {
		return err
	}
	if err := validateProvider(c.Provider); err != nil {
		return err
	}
	if c.Provider.CloudHeld() {
		return c.validateCloudHeld()
	}
	if c.CloudAccount != "" {
		return invalidf("a cloud account is set only for a connection Dagu Cloud holds")
	}
	if c.Identity != nil && !c.Provider.WorkloadIdentity() {
		return invalidf("identity settings are set only for an identity connection, not for %s", c.Provider)
	}
	switch {
	case c.Provider.HoldsModelKey():
		if err := c.validateModel(); err != nil {
			return err
		}
	case c.Provider.WorkloadIdentity():
		if err := c.validateIdentity(); err != nil {
			return err
		}
	case c.Grant == GrantStatic:
		if err := c.validateStatic(); err != nil {
			return err
		}
	case c.App == "":
		return invalidf("app is required")
	case c.Model != nil:
		return invalidf("model settings are set only for %s", ProviderModel)
	}
	switch c.Grant {
	case GrantAuthorizationCode, GrantDeviceCode, GrantClientCredentials, GrantStatic:
	case GrantAPIKey, GrantNone:
		if !c.Provider.HoldsModelKey() {
			return invalidf("the %s grant is only for %s", c.Grant, ProviderModel)
		}
	case GrantWorkloadIdentity:
		if !c.Provider.WorkloadIdentity() {
			return invalidf("the %s grant is only for an identity connection, not for %s", c.Grant, c.Provider)
		}
	default:
		return invalidf("unknown grant %q", c.Grant)
	}
	if err := c.validateResource(); err != nil {
		return err
	}
	for _, svc := range c.Services {
		if err := ValidateName(svc.Name); err != nil {
			return fmt.Errorf("service: %w", err)
		}
		if svc.Access != AccessRead && svc.Access != AccessWrite {
			return invalidf("service %q: unknown access %q", svc.Name, svc.Access)
		}
	}
	switch c.Holder {
	case HolderLocal:
	case HolderCloud:
		return fmt.Errorf("%w: holder %q", ErrReserved, c.Holder)
	default:
		return invalidf("unknown holder %q", c.Holder)
	}
	return nil
}

// validateCloudHeld reports whether c, of a provider that Dagu Cloud holds,
// names its account and services, and leaves to Dagu Cloud everything else.
func (c *Connection) validateCloudHeld() error {
	if c.Holder != HolderCloud {
		return invalidf("a %s connection is held by Dagu Cloud", c.Provider)
	}
	if c.CloudAccount == "" {
		return invalidf("a cloud account is required")
	}
	if c.App != "" || c.Grant != "" || len(c.Scopes) > 0 || len(c.BoundHosts) > 0 || c.Resource != "" || c.Model != nil || c.Identity != nil {
		return invalidf("a %s connection sets no app, grant, scopes, hosts, resource, model, or identity", c.Provider)
	}
	if c.AllowTokenExport {
		return invalidf("a %s connection's token cannot be exported", c.Provider)
	}
	if len(c.Services) == 0 {
		return invalidf("a service is required")
	}
	// A service's access sets the scopes it asks for, so each service is
	// listed once.
	seen := make(map[string]bool, len(c.Services))
	for _, svc := range c.Services {
		if _, ok := LookupPreset(c.Provider, svc.Name); !ok {
			return invalidf("unknown %s service %q", c.Provider, svc.Name)
		}
		if svc.Access != AccessRead && svc.Access != AccessWrite {
			return invalidf("service %q: unknown access %q", svc.Name, svc.Access)
		}
		if seen[svc.Name] {
			return invalidf("service %q is listed twice", svc.Name)
		}
		seen[svc.Name] = true
	}
	return nil
}

// validateResource reports whether c's Resource fits its provider: an mcp
// connection signs in with the authorization code grant to the canonical
// URL of its MCP server, or holds a static credential, and no other
// connection has a resource.
func (c *Connection) validateResource() error {
	if c.Provider != ProviderMCP {
		if c.Resource != "" {
			return invalidf("a resource is set only for %s", ProviderMCP)
		}
		return nil
	}
	if c.Grant == GrantStatic {
		// validateStatic checked the resource.
		return nil
	}
	if c.Grant != GrantAuthorizationCode {
		return invalidf("an %s connection uses the %s or %s grant, not %s", ProviderMCP, GrantAuthorizationCode, GrantStatic, c.Grant)
	}
	canonical, err := CanonicalResource(c.Resource)
	if err != nil {
		return err
	}
	if canonical != c.Resource {
		return invalidf("MCP server URL %q is not in its canonical form %q", c.Resource, canonical)
	}
	return nil
}

// Validate reports whether k names a connection, failing with ErrInvalid
// when it does not.
func (k Key) Validate() error {
	switch k.Workspace {
	case "", secret.GlobalWorkspace, namespace.DefaultName:
	default:
		if err := workspace.ValidateName(k.Workspace); err != nil && namespace.ValidateName(k.Workspace) != nil {
			return invalidf("workspace: %v", err)
		}
	}
	return ValidateName(k.Name)
}

// ValidateName reports whether name is a valid connection or service name:
// lowercase letters, digits, and hyphens, up to 63 characters, starting
// with a letter or digit. It fails with ErrInvalid.
func ValidateName(name string) error {
	if !namePattern.MatchString(name) {
		return invalidf("name %q must be up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit", name)
	}
	return nil
}

// signsInUser reports whether g obtains tokens for a user who signs in.
func (g Grant) signsInUser() bool {
	return g == GrantAuthorizationCode || g == GrantDeviceCode
}
