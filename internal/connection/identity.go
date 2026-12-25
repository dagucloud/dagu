// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ConsumerIdentity is the consumer of RFC 043's key identity, by which a DAG
// or a step names an identity connection.
const ConsumerIdentity = "identity"

// ErrIdentityConnection refuses an identity connection to every consumer but
// the key identity. It has no token to hand out.
var ErrIdentityConnection = errors.New("an identity connection serves only identity")

// ErrNotIdentityConnection refuses a connection of another kind to the key
// identity.
var ErrNotIdentityConnection = errors.New("identity takes only an identity connection")

// admitIdentity reports why consumers may not use c when one of them is the
// key identity or c is an identity connection. An identity connection takes
// only that consumer, at least once, and no other connection takes it.
func (c *Connection) admitIdentity(consumers []Consumer) error {
	if !c.Provider.WorkloadIdentity() {
		for _, consumer := range consumers {
			if consumer.Name == ConsumerIdentity {
				return fmt.Errorf("connection %q: %w, not one of the provider %s", c.Name, ErrNotIdentityConnection, c.Provider)
			}
		}
		return nil
	}
	if len(consumers) == 0 {
		return fmt.Errorf("connection %q: %w", c.Name, ErrIdentityConnection)
	}
	for _, consumer := range consumers {
		if consumer.Name != ConsumerIdentity {
			return fmt.Errorf("connection %q: %w", c.Name, ErrIdentityConnection)
		}
	}
	return nil
}

// validateIdentity reports whether c fits an identity provider: it has the
// grant workload_identity, a complete target of its own provider, and none
// of the fields that a credential or its consumers use.
func (c *Connection) validateIdentity() error {
	switch {
	case c.Grant != GrantWorkloadIdentity:
		return invalidf("the provider %s uses the %s grant, not %q", c.Provider, GrantWorkloadIdentity, c.Grant)
	case c.App != "", len(c.Services) > 0, len(c.Scopes) > 0, len(c.BoundHosts) > 0, c.Resource != "", c.Model != nil:
		return invalidf("an identity connection has no app, services, scopes, bound hosts, resource, or model")
	case c.AllowTokenExport:
		return invalidf("an identity connection has no token to export")
	case c.Identity == nil:
		return invalidf("an identity connection needs the settings of its target")
	case c.Identity.Provider != ir.IdentityProvider(c.Provider):
		return invalidf("the provider %s takes no identity settings of %s", c.Provider, c.Identity.Provider)
	}
	if err := c.Identity.Validate(); err != nil {
		return invalidf("%v", err)
	}
	return nil
}
