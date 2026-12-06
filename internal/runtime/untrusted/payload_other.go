// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package untrusted

func (*isolation) shareReadOnlyCopy(_, path string) (string, error) { return path, errNeedsLinux }
