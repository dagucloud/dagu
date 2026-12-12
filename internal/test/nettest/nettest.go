// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package nettest holds network addresses for tests.
package nettest

// RefusedAddr is a loopback TCP address where nothing listens, so a dial to
// it is refused. Its port is privileged and outside the range any system
// assigns to a listener on port 0, so no test can take it; a port freed by
// closing a listener can be bound by a parallel test before the dial.
const RefusedAddr = "127.0.0.1:1"
