// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"reflect"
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

// UsedIdentity is an identity that a run of a DAG uses.
type UsedIdentity struct {
	Identity Identity
	// Step is the first step or handler that gets the identity. It is empty
	// when a secret uses it.
	Step string
}

// UsedIdentities returns the identities that the secrets, the steps, and the
// handlers of the DAG use, inherited ones included. It has each once, those of
// the secrets first. The admission of a run checks them in this order, also
// when a worker asks the coordinator. An identity that the DAG names and
// nothing uses is not among them.
func (d *DAG) UsedIdentities() []UsedIdentity {
	if d == nil {
		return nil
	}
	var used []UsedIdentity
	add := func(step string, identities []Identity) {
		for _, identity := range identities {
			if !slices.ContainsFunc(used, func(u UsedIdentity) bool { return u.Identity == identity }) {
				used = append(used, UsedIdentity{Identity: identity, Step: step})
			}
		}
	}
	add("", d.SecretIdentities())
	for _, step := range d.IdentitySteps() {
		add(step.Name, d.IdentitiesOf(step))
	}
	return used
}

// UsesIdentity reports whether the DAG has UsedIdentities.
func (d *DAG) UsesIdentity() bool {
	return len(d.UsedIdentities()) > 0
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

// SecretIdentities returns the identities that the DAG's secrets use, each
// once: the connections that they name, and for a secret that names none, the
// DAG's target of its provider. The connections of the DAG count for such a
// secret too, since only their records tell their providers.
func (d *DAG) SecretIdentities() []Identity {
	var identities []Identity
	add := func(identity Identity) {
		if !slices.Contains(identities, identity) {
			identities = append(identities, identity)
		}
	}
	for _, secret := range d.Secrets {
		provider := IdentityProvider(secret.Provider)
		switch {
		case secret.Identity == secretref.IdentityNone:
		case secret.Identity != "":
			add(Identity{Connection: secret.Identity})
		case slices.Contains(IdentityProviders(), provider):
			for _, own := range d.Identities {
				if own.Target == nil || own.Target.Provider == provider {
					add(own)
				}
			}
		}
	}
	return identities
}

// identityConsumer is the consumer by which the key identity names a
// connection. It is connection.ConsumerIdentity, of a package above this one.
const identityConsumer = "identity"

// identityConnections returns the connections that the DAG's secrets use as
// identities, each with that consumer alone.
func (d *DAG) identityConnections() []ConnectionRef {
	var refs []ConnectionRef
	for _, identity := range d.SecretIdentities() {
		if identity.Connection != "" {
			refs = append(refs, ConnectionRef{Name: identity.Connection, Consumers: []string{identityConsumer}})
		}
	}
	return refs
}

// IdentityUse is an identity that a DAG names, and what gets its credentials.
type IdentityUse struct {
	Identity Identity
	// OfDAG reports whether the DAG itself names the identity, rather than
	// only steps or secrets of it.
	OfDAG bool
	// Steps are the names of the steps and handlers that get the identity,
	// in the order they are written.
	Steps []string
	// Secrets are the names of the secrets that are read with the identity,
	// for as far as the DAG tells: which secrets get a connection of the DAG
	// depends on the connection's provider.
	Secrets []string
}

// IdentityUses returns every identity that the DAG, a secret, a step, or a
// handler names, each once and in this order.
func (d *DAG) IdentityUses() []IdentityUse {
	var uses []IdentityUse
	use := func(identity Identity) *IdentityUse {
		i := slices.IndexFunc(uses, func(use IdentityUse) bool { return reflect.DeepEqual(use.Identity, identity) })
		if i < 0 {
			i = len(uses)
			uses = append(uses, IdentityUse{Identity: identity})
		}
		return &uses[i]
	}
	for _, identity := range d.Identities {
		use(identity).OfDAG = true
	}
	for _, secret := range d.Secrets {
		if identity, ok := d.identityOf(secret); ok {
			u := use(identity)
			u.Secrets = append(u.Secrets, secret.Name)
		}
	}
	d.walkSteps(func(step *Step) {
		for _, identity := range d.IdentitiesOf(*step) {
			u := use(identity)
			u.Steps = append(u.Steps, step.Name)
		}
	})
	return uses
}

// identityOf returns the identity that secret names, or else the target that
// the DAG has for the secret's provider.
func (d *DAG) identityOf(secret secretref.Ref) (Identity, bool) {
	switch secret.Identity {
	case secretref.IdentityNone:
		return Identity{}, false
	case "":
		i := slices.IndexFunc(d.Identities, func(own Identity) bool {
			return own.Target != nil && string(own.Target.Provider) == secret.Provider
		})
		if i < 0 {
			return Identity{}, false
		}
		return d.Identities[i], true
	default:
		return Identity{Connection: secret.Identity}, true
	}
}
