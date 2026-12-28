// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
)

// setupScript creates a temporary executable script file containing the provided script.
func setupScript(workDir, script, command string, shell []string) (string, error) {
	return setupScriptForExecution(workDir, script, command, shell, false)
}

// scriptDirPattern names the folder of the script of a sandboxed step.
const scriptDirPattern = "dagu_script-*"

// setupScript writes the script of cfg to a new file. A sandbox shares
// folders, so the file of a sandboxed step is alone in a folder of its own,
// which the sandbox can see without the rest of the temporary directory.
func (cfg *commandConfig) setupScript() (string, error) {
	if !cfg.Sandboxed {
		return setupScriptForExecution(cfg.Dir, cfg.Script, cfg.Command, cfg.Shell, cfg.UserSpecifiedShell)
	}
	dir, err := os.MkdirTemp("", scriptDirPattern)
	if err != nil {
		return "", fmt.Errorf("failed to create script folder: %w", err)
	}
	file, err := writeScript(cfg.Script, cfg.Command, cfg.Shell, cfg.UserSpecifiedShell, func(pattern string) (*os.File, error) {
		return os.CreateTemp(dir, pattern)
	})
	if err != nil {
		_ = fileutil.RemoveAll(dir)
		return "", err
	}
	return file, nil
}

// removeScript removes the script file that setupScript wrote. The folder
// of a sandboxed step was shared, so a program of the sandbox may have put
// symbolic links in it.
func (cfg *commandConfig) removeScript(file string) error {
	if cfg.Sandboxed {
		return sandbox.RemoveAll(filepath.Dir(file))
	}
	return fileutil.Remove(file)
}

func setupScriptForExecution(workDir, script, command string, shell []string, userSpecifiedShell bool) (string, error) {
	return writeScript(script, command, shell, userSpecifiedShell, func(pattern string) (*os.File, error) {
		return createScriptTemp(workDir, pattern)
	})
}

// writeScript writes script to the file that create makes with a name of
// the pattern it gets, and returns the path of the file.
func writeScript(script, command string, shell []string, userSpecifiedShell bool, create func(pattern string) (*os.File, error)) (string, error) {
	// Determine file extension based on the actual execution path. Scripts that
	// are passed to an explicit command or directly to a shebang interpreter should
	// preserve their original first line so the intended interpreter can handle them.
	shellCmd := ""
	if command == "" && len(shell) > 0 && (userSpecifiedShell || !hasShebang(script)) {
		shellCmd = shell[0]
	}
	ext := cmdutil.GetScriptExtension(shellCmd)
	pattern := "dagu_script-*" + ext

	file, err := create(pattern)
	if err != nil {
		return "", fmt.Errorf("failed to create script file: %w", err)
	}

	// cleanup removes the temp file on error
	cleanup := func() {
		_ = file.Close()
		_ = fileutil.Remove(file.Name())
	}

	// Apply shell-specific preprocessing
	script = preprocessScript(script, ext)

	if _, err = file.WriteString(script); err != nil {
		cleanup()
		return "", fmt.Errorf("failed to write script to file: %w", err)
	}

	if err = fileutil.Sync(file); err != nil {
		cleanup()
		return "", fmt.Errorf("failed to sync script file: %w", err)
	}

	// Add execute permissions to the script file, for its owner alone: the
	// script can hold the values of secrets.
	if err = os.Chmod(file.Name(), 0o700); err != nil { // nolint: gosec
		cleanup()
		return "", fmt.Errorf("failed to set execute permissions on script file: %w", err)
	}

	_ = file.Close()
	return file.Name(), nil
}

func createScriptTemp(workDir, pattern string) (*os.File, error) {
	file, err := os.CreateTemp("", pattern)
	if err == nil {
		return file, nil
	}
	return createScriptTempFallback(workDir, pattern, err)
}

func createScriptTempFallback(workDir, pattern string, systemTempErr error) (*os.File, error) {
	if strings.TrimSpace(workDir) == "" {
		return nil, fmt.Errorf("system temp unavailable: %w", systemTempErr)
	}

	fallbackDir := filepath.Join(workDir, ".dagu", "tmp", "scripts")
	if err := os.MkdirAll(fallbackDir, 0o700); err != nil {
		return nil, fmt.Errorf(
			"system temp unavailable: %w; fallback %q unavailable: %v",
			systemTempErr, fallbackDir, err,
		)
	}

	file, err := os.CreateTemp(fallbackDir, pattern)
	if err != nil {
		return nil, fmt.Errorf(
			"system temp unavailable: %w; fallback %q failed: %v",
			systemTempErr, fallbackDir, err,
		)
	}
	return file, nil
}

// utf8BOM is the UTF-8 byte order mark. Windows PowerShell decodes a script file
// without one using the ANSI code page, which corrupts non-ASCII script text
// before the UTF-8 preamble below can run.
const utf8BOM = "\xEF\xBB\xBF"

func hasShebang(script string) bool {
	return strings.HasPrefix(script, "#!")
}

// powerShellPreambleStatements run before every PowerShell script and inline
// command. The first statement imports the two core modules by name. Without
// it, the first unknown cmdlet (the preamble's own New-Object, or Set-Content
// in a user script) makes Windows PowerShell discover the module through
// command auto-discovery, which analyzes every module on PSModulePath when the
// module analysis cache is cold: each module is imported, or its assembly is
// loaded in a throwaway AppDomain, before the script's first line runs. On a
// fresh machine that takes tens of seconds; a short-lived process never saves
// the cache, so it pays again every time. Importing by name skips discovery
// and costs a few milliseconds in both Windows PowerShell and pwsh, where the
// modules are already loaded.
var powerShellPreambleStatements = []string{
	cmdutil.PowerShellImportCoreModules,
	"$ErrorActionPreference = 'Stop'",
	"$utf8NoBom = New-Object -TypeName System.Text.UTF8Encoding -ArgumentList $false",
	"[Console]::InputEncoding = $utf8NoBom",
	"[Console]::OutputEncoding = $utf8NoBom",
	"$OutputEncoding = $utf8NoBom",
}

func powerShellPreamble() string {
	return strings.Join(powerShellPreambleStatements, "\n")
}

func powerShellInlineCommand(command string) string {
	parts := append([]string{}, powerShellPreambleStatements...)
	command = strings.TrimSpace(command)
	if command != "" {
		parts = append(parts, command)
	}
	return strings.Join(parts, "; ")
}

// preprocessScript returns the script content adjusted for the shell indicated by ext.
// For ".ps1" it prefixes a UTF-8 byte order mark so Windows PowerShell reads the
// file as UTF-8 regardless of the console code page, then prepends PowerShell
// directives that make cmdlet errors stop execution and normalize UTF-8
// console/pipeline encoding; for other extensions it returns the original script.
func preprocessScript(script, ext string) string {
	switch ext {
	case ".ps1":
		// pwsh accepts the BOM as well.
		return utf8BOM + powerShellPreamble() + "\n" + script
	default:
		return script
	}
}

// validateCommandStep checks that a Step has a valid command configuration.
// It considers a step valid when it provides Commands, a Script, both, or a non-nil SubDAG.
// Returns ir.ErrStepCommandIsRequired when none of those are present.
func validateCommandStep(step ir.Step) error {
	hasCommands := len(step.Commands) > 0

	switch {
	case hasCommands && step.Script != "":
		// Both commands and script provided - valid
	case hasCommands && step.Script == "":
		// Commands only - valid
	case !hasCommands && step.Script != "":
		// Script only - valid
	case step.SubDAG != nil:
		// Sub DAG - valid
	default:
		return ir.NewValidationError("command", nil, ir.ErrStepCommandIsRequired)
	}

	return nil
}
