// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package chrometest

import (
	"fmt"
	"os/exec"
	"strings"
)

// profileHolders reports the processes whose command line names dir, and
// every Chrome process, since Chrome helpers do not all name the profile.
func profileHolders(dir string) string {
	escaped := strings.ReplaceAll(dir, "'", "''")
	script := fmt.Sprintf(`$all = Get-CimInstance Win32_Process
"processes naming the profile:"
$all | Where-Object { $_.CommandLine -like '*%s*' } | ForEach-Object { "  $($_.ProcessId) $($_.ParentProcessId) $($_.Name)" }
"chrome processes:"
$all | Where-Object { $_.Name -eq 'chrome.exe' } | ForEach-Object { $line = [string]$_.CommandLine; "  $($_.ProcessId) $($_.ParentProcessId) $($_.CreationDate) $($line.Substring(0, [Math]::Min(160, $line.Length)))" }`, escaped)
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput() //nolint:gosec // the script lists processes for a test's failure message
	if err != nil {
		return fmt.Sprintf("list processes: %v\n%s", err, out)
	}
	return string(out)
}
