// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// Spec 116, "Naming an identity". The rules in this file are the single
// source for the runtime and the coordinator, which hand a step its
// credentials.

// Identity is one entry of the key identity of a DAG or a step. Exactly one
// field is set.
type Identity struct {
	// Connection is the name of an identity connection of the run's
	// namespace.
	Connection string `json:"connection,omitempty"`
	// Target is a target written inline, with the defaults of its provider.
	Target *IdentityTarget `json:"target,omitempty"`
}

// NamesIdentity reports whether the DAG, a step, or a handler names an
// identity.
func (d *DAG) NamesIdentity() bool {
	if d == nil {
		return false
	}
	found := len(d.Identities) > 0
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

// identityConsumer is the consumer by which the key identity names a
// connection. It is connection.ConsumerIdentity, of a package above this one.
const identityConsumer = "identity"

// identityConnections returns the connections that the DAG names in its own
// key identity, each with that consumer alone.
func (d *DAG) identityConnections() []ConnectionRef {
	var refs []ConnectionRef
	for _, identity := range d.Identities {
		if identity.Connection != "" {
			refs = append(refs, ConnectionRef{Name: identity.Connection, Consumers: []string{identityConsumer}})
		}
	}
	return refs
}
