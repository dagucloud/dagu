// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package aigateway

import "syscall"

// errConnRefused is the error of a dial that the remote host refused.
const errConnRefused = syscall.ECONNREFUSED
