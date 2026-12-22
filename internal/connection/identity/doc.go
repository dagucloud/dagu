// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package identity signs the tokens by which a cloud recognizes a server's
// DAGs, with a key that the server generates and keeps.
//
// A [Minter] mints a token for a step or a secret. It signs with the current
// key of the server's [KeySet], names the issuer that the server is pinned
// to, and derives the subject from the records of the run. A [KeyStore]
// keeps the key set and the pin. Verifiers learn the public keys from the
// set's [JWKS] or PEM form and the issuer's [Discovery] document.
//
// Code that runs a step or resolves a secret asks a [Source], which mints on
// the server's host or asks the coordinator.
package identity
