// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"slices"

	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// Spec 116, "Naming an identity". The rules in this file are the single
// source for the runtime and the coordinator, which hand a step or a secret
// its credentials.

// Identity is one entry of the key identity of a DAG or a step. Exactly one
// field is set.
type Identity struct {
	// Connection is the name of an identity connection of the run's
	// namespace.
	Connection string `json:"connection,omitempty"`
	// Target is a target written inline, with the defaults of its provider.
	Target *IdentityTarget `json:"target,omitempty"`
}

// NamesIdentity reports whether the DAG, a step, a handler, or a secret names
// an identity.
func (d *DAG) NamesIdentity() bool {
	if d == nil {
		return false
	}
	found := len(d.SecretIdentities()) > 0
	d.walkSteps(func(step *Step) {
		found = found || len(step.Identities) > 0
	})
	return found
}

// IdentitiesOf returns the identities whose credentials the process of step
// gets: those that the step names, or else those of the DAG when the step
// inherits them.
func (d *DAG) IdentitiesOf(step Step) []Identity {
	if step.InheritsIdentity {
		return d.Identities
	}
	return step.Identities
}

// IdentitySteps returns the steps for which IdentitiesOf is not empty: those
// that name an identity, and those that inherit the ones of the DAG. It covers
// the steps of the DAG, its handlers, and the bodies of its foreach steps, but
// no child DAG. A step with identity: false is not among them, nor is one
// without the key that does not inherit, such as a harness.run or agent.run
// step.
func (d *DAG) IdentitySteps() []Step {
	var steps []Step
	d.walkSteps(func(step *Step) {
		if len(d.IdentitiesOf(*step)) > 0 {
			steps = append(steps, *step)
		}
	})
	return steps
}

// SecretIdentities returns the identities that the DAG's secrets can be read
// with: those of the DAG, and the connections that the secrets name, each
// once.
func (d *DAG) SecretIdentities() []Identity {
	identities := slices.Clone(d.Identities)
	for _, secret := range d.Secrets {
		named := Identity{Connection: secret.Identity}
		if secret.Identity != "" && secret.Identity != secretref.IdentityNone && !slices.Contains(identities, named) {
			identities = append(identities, named)
		}
	}
	return identities
}

// identityConsumer is the consumer by which the key identity names a
// connection. It is connection.ConsumerIdentity, of a package above this one.
const identityConsumer = "identity"

// identityConnections returns the connections that the DAG names in its own
// key identity and in its secrets, each with that consumer alone.
func (d *DAG) identityConnections() []ConnectionRef {
	var refs []ConnectionRef
	for _, identity := range d.SecretIdentities() {
		if identity.Connection != "" {
			refs = append(refs, ConnectionRef{Name: identity.Connection, Consumers: []string{identityConsumer}})
		}
	}
	return refs
}
