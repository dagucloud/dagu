// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package cmd

import "github.com/spf13/cobra"

// runAsServiceUser keeps the user of the command: the official images, which
// it applies to, run on Linux only.
func runAsServiceUser(*cobra.Command, string) error { return nil }
