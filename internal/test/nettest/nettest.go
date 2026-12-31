// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package nettest holds network addresses and listeners for tests.
package nettest

// RefusedAddr is a loopback TCP address that refuses a dial on every system.
// No system assigns port 1 to a listener on port 0 and no test binds it, so a
// parallel test cannot take it, as it can take a port freed by closing a
// listener. It relies on the host serving nothing on port 1 (tcpmux). Port 0
// is not used: macOS fails that dial without refusing it, and coordinator
// addresses need a port from 1 to 65535.
//
// As a string, RefusedAddr sorts before every other 127.0.0.1 address.
const RefusedAddr = "127.0.0.1:1"

// RefusedAddrIPv6 is port 1 on the IPv6 loopback, which no test binds
// either. A dial to it fails at once. It is refused where the host has an
// IPv6 loopback address and fails another way where it has none, such as
// "cannot assign requested address", so a test can rely on the failure but
// not on a refusal.
//
// As a string, RefusedAddrIPv6 sorts after every 127.0.0.1 address, so a
// test can place an address nothing answers after a loopback listener in an
// order by address.
const RefusedAddrIPv6 = "[::1]:1"
