// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package runtime_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// A PowerShell check imports the core modules before its command, as a step
// script does, so its first cmdlet does not make Windows PowerShell analyze
// every installed module. A using directive must stay the first statement.
func TestEvalConditions_PowerShellImportsCoreModules(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		check string
		want  string
	}{
		"cmdlet": {check: "Test-Path gate", want: cmdutil.PowerShellImportCoreModules + "; Test-Path gate"},
		"using":  {check: "using namespace System.IO; exit 0", want: "using namespace System.IO; exit 0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The fake PowerShell records the command it was given.
			shell := filepath.Join(t.TempDir(), "powershell")
			script := "#!/bin/sh\nfor arg; do last=$arg; done\nprintf '%s' \"$last\" > \"$0.command\"\n"
			require.NoError(t, os.WriteFile(shell, []byte(script), 0o700))

			require.NoError(t, evalConditions(newTestContext(), []string{shell}, []*ir.Condition{{Condition: tc.check}}))
			got, err := os.ReadFile(shell + ".command")
			require.NoError(t, err)
			require.Equal(t, tc.want, strings.TrimSpace(string(got)))
		})
	}
}
