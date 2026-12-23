// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package identity signs the tokens by which a cloud recognizes a server's
// DAGs, with a key that the server generates and keeps.
//
// A [Minter] mints a token for a step or a secret. It signs with the current
// key of the server's [KeySet], names the server's issuer at Dagu Cloud, and
// derives the subject from the records of the run. A [KeyStore] keeps the key
// set. Verifiers learn the public keys from Dagu Cloud, which publishes the
// set's [JWKS], or from a setup that holds them.
//
// Code that runs a step or resolves a secret asks a [Source], which mints on
// the server's host or asks the coordinator.
package identity
