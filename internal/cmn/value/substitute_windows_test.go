// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package value

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// Windows PowerShell writes redirected output in the console code page unless
// it is told otherwise, and no legacy code page holds all of these characters.
func TestPowerShellSubstitutionOutputIsUTF8(t *testing.T) {
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed", shell)
			}
			// PowerShell leaves the console it shares on UTF-8, so an earlier run
			// would hide a missing encoding. Without a console there is none to set.
			if cp, err := windows.GetConsoleOutputCP(); err == nil {
				require.NoError(t, windows.SetConsoleOutputCP(437))
				t.Cleanup(func() { _ = windows.SetConsoleOutputCP(cp) })
			}
			ctx := WithCommandSubstitutionShell(context.Background(), []string{path})
			got, err := substituteCommandsWithContext(ctx, "`Write-Output '“y” é 한글 日本'`")
			require.NoError(t, err)
			assert.Equal(t, "“y” é 한글 日本", got)
		})
	}
}
