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
			ctx := WithCommandSubstitutionShell(context.Background(), []string{path})
			got, err := runCommandWithContext(ctx, "Write-Output '“y” é 한글 日本'")
			require.NoError(t, err)
			assert.Equal(t, "“y” é 한글 日本", got)
		})
	}
}
