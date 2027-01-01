// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
)

func substituteCommandTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		// Cold-start of powershell.exe (JIT + antivirus scan) can exceed 10s
		// on a fresh machine before process caches warm up.
		return 30 * time.Second
	}
	return 2 * time.Second
}

// buildShellCommand creates an exec.Cmd with appropriate arguments for the shell type.
func buildShellCommand(shell, cmdStr string) *exec.Cmd {
	return buildShellCommandContext(context.Background(), shell, cmdStr)
}

func buildShellCommandContext(ctx context.Context, shell, cmdStr string) *exec.Cmd {
	if shell == "" {
		return exec.CommandContext(ctx, "sh", "-c", cmdStr) //nolint:gosec
	}

	name, args := splitShellCommand(shell)
	return exec.CommandContext(ctx, name, buildShellArgsForCommand(name, args, cmdStr)...) //nolint:gosec
}

func splitShellCommand(shell string) (string, []string) {
	if _, err := os.Stat(shell); err == nil {
		return shell, nil
	}

	command, args, err := cmdutil.SplitCommand(shell)
	if err != nil || command == "" {
		return shell, nil
	}
	return command, args
}

func appendPowerShellCommandArgs(args []string, cmdStr string) []string {
	result := append([]string(nil), args...)
	commandFlagIndex := shellArgIndex(result, "-Command", "-C")
	if commandFlagIndex < 0 {
		commandFlagIndex = len(result)
	}

	prefix := append([]string(nil), result[:commandFlagIndex]...)
	suffix := append([]string(nil), result[commandFlagIndex:]...)
	if !hasShellArg(result, "-NoProfile") {
		prefix = append(prefix, "-NoProfile")
	}
	if !hasShellArg(result, "-NonInteractive") {
		prefix = append(prefix, "-NonInteractive")
	}
	result = append(prefix, suffix...)
	if !hasShellArg(result, "-Command", "-C") {
		result = append(result, "-Command")
	}
	// A using directive must be the first statement, so it cannot follow the import.
	if fields := strings.Fields(cmdStr); len(fields) > 0 && strings.EqualFold(fields[0], "using") {
		return append(result, cmdStr)
	}
	return append(result, cmdutil.PowerShellImportCoreModules+"; "+cmdStr)
}

func appendShellCommandArgs(args []string, flag, cmdStr string) []string {
	result := append([]string(nil), args...)
	if !hasShellArg(result, flag) {
		result = append(result, flag)
	}
	return append(result, cmdStr)
}

func shellArgIndex(args []string, flags ...string) int {
	for i, arg := range args {
		for _, flag := range flags {
			if strings.EqualFold(arg, flag) {
				return i
			}
		}
	}
	return -1
}

func hasShellArg(args []string, flags ...string) bool {
	return shellArgIndex(args, flags...) >= 0
}

// runCommandWithContext executes cmdStr in a shell using the EnvScope from context,
// falling back to the process environment, without Dagu's internal and
// credential variables, when no scope is present.
func runCommandWithContext(ctx context.Context, cmdStr string) (string, error) {
	commandCtx, cancel, timeout := withCommandTimeout(ctx, substituteCommandTimeout())
	defer cancel()

	// Unresolved bindings become shell-safe tokens, while expanded variables and
	// resolved references are formatted as literal data for the active shell.
	protected, _ := commandCtx.Value(protectedReferencesKey{}).(protectedReferences)
	shellName := commandShellNameFromContext(ctx)
	cmdStr, err := restoreProtectedCommandArguments(cmdStr, shellName, protected)
	if err != nil {
		return "", err
	}

	var cmd *exec.Cmd
	if shell, ok := commandSubstitutionShellFromContext(ctx); ok {
		cmd = buildShellCommandArgsContext(commandCtx, shell, cmdStr)
	} else {
		cmd = buildShellCommandContext(commandCtx, shellCommandFromContext(ctx), cmdStr)
	}
	if dir, ok := commandSubstitutionWorkingDirFromContext(ctx); ok {
		cmd.Dir = dir
	}

	scope := GetEnvScope(ctx)
	if scope == nil {
		scope = NewEnvScope(nil, true)
	}
	cmd.Env = scope.ToSlice()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf(
				"failed to execute command %q: timed out after %v\nstderr=%s",
				cmdStr, timeout, stderr.String(),
			)
		}
		return "", fmt.Errorf(
			"failed to execute command %q: %w\nstderr=%s",
			cmdStr, err, stderr.String(),
		)
	}
	return restoreProtectedReferences(strings.TrimSpace(stdout.String()), protected.fromCommand), nil
}

func commandShellNameFromContext(ctx context.Context) string {
	if shell, ok := commandSubstitutionShellFromContext(ctx); ok {
		return shell[0]
	}
	name, _ := splitShellCommand(shellCommandFromContext(ctx))
	return name
}

// hereDocSlot is where a value was written into a here-document body.
type hereDocSlot struct {
	start, end int
	doc        hereDoc
}

// errValueEndsHereDoc reports a value that would close the here-document or
// here-string it is inserted into, so that the body lines after it would run
// as commands.
var errValueEndsHereDoc = errors.New("an inserted value would end a here-document or here-string early")

// errValueEndsComment reports a value that would close the comment it is
// inserted into, so that the text after it would run as commands.
var errValueEndsComment = errors.New("an inserted value would end a comment early")

// errValueNotCmdWord reports a value that cmd.exe could read as syntax.
// cmd.exe has no quoting that keeps every value literal.
var errValueNotCmdWord = errors.New(`cmd.exe takes an inserted value only as one word of ASCII letters, digits, and - _ . / \ : characters`)

// errValueNotArithmeticNumber reports a value inside shell arithmetic. The
// shell expands arithmetic text again, so $(...) runs there even when quoted.
var errValueNotArithmeticNumber = errors.New("shell arithmetic takes an inserted value only as a plain decimal number")

// decimalNumberPattern matches a plain decimal number.
var decimalNumberPattern = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func restoreProtectedCommandArguments(cmdStr, shellName string, protected protectedReferences) (string, error) {
	cmdStr = restoreProtectedReferences(cmdStr, protected.toCommand)
	if !strings.ContainsRune(cmdStr, '\uE000') {
		return cmdStr, nil
	}

	byPlaceholder := make(map[string]shieldedValue, len(protected.literals)+8)
	for _, entry := range protected.literals {
		byPlaceholder[entry.placeholder] = entry
	}
	if protected.shield != nil {
		for _, entry := range protected.shield.entries {
			byPlaceholder[entry.placeholder] = entry
		}
	}
	if len(byPlaceholder) == 0 {
		return cmdStr, nil
	}

	isCmd := cmdutil.IsCmdShell(shellName)
	syntax := posixSyntax
	if cmdutil.IsPowerShell(shellName) {
		syntax = powerShellSyntax
	}
	var b strings.Builder
	var slots []hereDocSlot
	pos := 0
	for pos < len(cmdStr) {
		rel := strings.Index(cmdStr[pos:], "\uE000DAGU_")
		if rel < 0 {
			b.WriteString(cmdStr[pos:])
			break
		}
		idx := pos + rel
		matchedKey := ""
		var matchedEntry shieldedValue
		for key, entry := range byPlaceholder {
			if strings.HasPrefix(cmdStr[idx:], key) {
				matchedKey = key
				matchedEntry = entry
				break
			}
		}
		if matchedKey == "" {
			b.WriteString(cmdStr[pos : idx+len("\uE000DAGU_")])
			pos = idx + len("\uE000DAGU_")
			continue
		}

		b.WriteString(cmdStr[pos:idx])
		pos = idx + len(matchedKey)
		if isCmd {
			if !isCmdWord(matchedEntry.raw) {
				return "", errValueNotCmdWord
			}
			b.WriteString(matchedEntry.slotText())
			continue
		}
		info := shellQuoteInfoAt(cmdStr, idx, syntax)
		if info.arithmetic && !decimalNumberPattern.MatchString(matchedEntry.raw) {
			return "", errValueNotArithmeticNumber
		}
		// Outside $(( )), $[ ], and (( )), the shell reads an empty or padded
		// number as a number too.
		if number := strings.TrimSpace(matchedEntry.raw); number != "" && !decimalNumberPattern.MatchString(number) &&
			!syntax.powerShell && inArithmetic(cmdStr, idx) {
			return "", errValueNotArithmeticNumber
		}
		if info.comment == lineComment && strings.ContainsAny(matchedEntry.raw, syntax.lineBreaks) ||
			info.comment == blockComment && strings.Contains(matchedEntry.raw, "#>") {
			return "", errValueEndsComment
		}
		if syntax == powerShellSyntax && info.context == shellUnquoted && info.comment == 0 {
			var raw strings.Builder
			raw.WriteString(matchedEntry.raw)
			// Coalesce immediately adjacent unquoted placeholders (and, when this
			// placeholder starts a token, any immediately following single-quoted
			// literal) so PowerShell neither merges '' into a literal quote nor
			// splits "ab"'cd' into two arguments.
			startsToken := isPowerShellTokenStart(cmdStr[:idx])
			for {
				if strings.HasPrefix(cmdStr[pos:], "\uE000DAGU_") {
					nextKey, nextEntry := matchPlaceholder(cmdStr[pos:], byPlaceholder)
					if nextKey != "" {
						raw.WriteString(nextEntry.raw)
						pos += len(nextKey)
						continue
					}
				}
				if startsToken {
					if lit, end, ok := readPowerShellSingleQuotedLiteral(cmdStr, pos); ok {
						raw.WriteString(lit)
						pos = end
						continue
					}
				}
				break
			}
			b.WriteString(formatPowerShellUnquotedLiteral(raw.String(), cmdStr, idx, pos, syntax))
			continue
		}
		start := b.Len()
		b.WriteString(formatProtectedCommandLiteral(matchedEntry, shellName, info))
		if info.context == shellHereDoc {
			slots = append(slots, hereDocSlot{start: start, end: b.Len(), doc: info.hereDoc})
		}
	}
	restored := b.String()
	for _, slot := range slots {
		if slotEndsHereDoc(restored, slot, syntax) {
			return "", errValueEndsHereDoc
		}
	}
	return restored, nil
}

// slotEndsHereDoc reports whether a body line that holds part of the slot
// closes its here-document. Whole lines are checked, so text next to the
// slot, including another inserted value, counts too.
func slotEndsHereDoc(cmdStr string, slot hereDocSlot, syntax shellSyntax) bool {
	lineStart := strings.LastIndexAny(cmdStr[:slot.start], syntax.lineBreaks) + 1
	lineEnd := len(cmdStr)
	if i := strings.IndexAny(cmdStr[slot.end:], syntax.lineBreaks); i >= 0 {
		lineEnd = slot.end + i
	}
	lines := strings.FieldsFunc(cmdStr[lineStart:lineEnd], func(r rune) bool {
		return strings.ContainsRune(syntax.lineBreaks, r)
	})
	return slices.ContainsFunc(lines, slot.doc.ends)
}

var (
	posixDoubleQuotedReplacer = strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`$`, `\$`,
		"`", "\\`",
	)
	posixUnquotedHereDocReplacer = strings.NewReplacer(
		`\`, `\\`,
		`$`, `\$`,
		"`", "\\`",
	)
	posixANSICReplacer = strings.NewReplacer(
		`\`, `\\`,
		`'`, `\'`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
	)
	// PowerShell reads the typographic quotes as quotes too. The replacer
	// also serves @"..."@ here-strings, where a doubled quote stays two
	// quotes: a backtick before each quote and @ keeps a line from starting
	// with the footer.
	powerShellDoubleQuotedReplacer = strings.NewReplacer(
		"`", "``",
		`"`, "`\"",
		"@", "`@",
		"\u201C", "`\u201C",
		"\u201D", "`\u201D",
		"\u201E", "`\u201E",
		`$`, "`$",
		"\n", "`n",
		"\r", "`r",
		"\t", "`t",
		"\x00", "`0",
	)
	powerShellSingleQuotedReplacer = strings.NewReplacer(
		"'", "''",
		"\u2018", "\u2018\u2018",
		"\u2019", "\u2019\u2019",
		"\u201A", "\u201A\u201A",
		"\u201B", "\u201B\u201B",
	)
)

// isCmdWord reports whether cmd.exe reads value as one literal word.
func isCmdWord(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			strings.IndexByte(`-_./\:`, c) >= 0 {
			continue
		}
		return false
	}
	return true
}

func matchPlaceholder(s string, byPlaceholder map[string]shieldedValue) (string, shieldedValue) {
	for key, entry := range byPlaceholder {
		if strings.HasPrefix(s, key) {
			return key, entry
		}
	}
	return "", shieldedValue{}
}

func isPowerShellSingleQuote(r rune) bool {
	switch r {
	case '\'', '\u2018', '\u2019', '\u201A', '\u201B':
		return true
	}
	return false
}

func isPowerShellDoubleQuote(r rune) bool {
	switch r {
	case '"', '\u201C', '\u201D', '\u201E':
		return true
	}
	return false
}

func isPowerShellTokenStart(before string) bool {
	if before == "" {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(before)
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '(' || r == ',' || r == ';' || r == '|' || r == '&'
}

// readPowerShellSingleQuotedLiteral parses a single-quoted PowerShell string
// starting at cmdStr[pos] when it contains no placeholders, returning its
// unescaped text and the byte index immediately after its closing quote.
func readPowerShellSingleQuotedLiteral(cmdStr string, pos int) (string, int, bool) {
	if pos >= len(cmdStr) {
		return "", pos, false
	}
	openRune, openSize := utf8.DecodeRuneInString(cmdStr[pos:])
	if !isPowerShellSingleQuote(openRune) {
		return "", pos, false
	}
	var out strings.Builder
	i := pos + openSize
	for i < len(cmdStr) {
		if strings.HasPrefix(cmdStr[i:], "\uE000DAGU_") {
			return "", pos, false
		}
		r, size := utf8.DecodeRuneInString(cmdStr[i:])
		if isPowerShellSingleQuote(r) {
			nextRune, nextSize := utf8.DecodeRuneInString(cmdStr[i+size:])
			if nextSize > 0 && isPowerShellSingleQuote(nextRune) {
				out.WriteRune(r)
				i += size + nextSize
				continue
			}
			return out.String(), i + size, true
		}
		out.WriteRune(r)
		i += size
	}
	return "", pos, false
}

func endsWithActivePowerShellQuote(cmdStr string, idx int, syntax shellSyntax, match func(rune) bool, quoteCtx shellContext) bool {
	r, size := utf8.DecodeLastRuneInString(cmdStr[:idx])
	if size == 0 || !match(r) {
		return false
	}
	// A quote that closes a quoted span is never escaped by a preceding backtick
	// inside single quotes (e.g. 'a`').
	if shellQuoteInfoAt(cmdStr, idx-size, syntax).context == quoteCtx {
		return true
	}
	backticks := 0
	for i := idx - size; i > 0 && cmdStr[i-1] == '`'; i-- {
		backticks++
	}
	return backticks%2 == 0
}

func formatPowerShellUnquotedLiteral(raw, cmdStr string, startIdx, endPos int, syntax shellSyntax) string {
	if decimalNumberPattern.MatchString(raw) {
		// A quoted number is a string to PowerShell: '10' -gt 3 is false.
		return raw
	}
	nextRune, nextSize := utf8.DecodeRuneInString(cmdStr[endPos:])
	touchesSingle := endsWithActivePowerShellQuote(cmdStr, startIdx, syntax, isPowerShellSingleQuote, shellSingleQuoted) ||
		(nextSize > 0 && isPowerShellSingleQuote(nextRune))
	if !touchesSingle {
		return "'" + powerShellSingleQuotedReplacer.Replace(raw) + "'"
	}
	touchesDouble := endsWithActivePowerShellQuote(cmdStr, startIdx, syntax, isPowerShellDoubleQuote, shellDoubleQuoted) ||
		(nextSize > 0 && isPowerShellDoubleQuote(nextRune))
	if touchesDouble {
		return "$('" + powerShellSingleQuotedReplacer.Replace(raw) + "')"
	}
	return `"` + powerShellDoubleQuotedReplacer.Replace(raw) + `"`
}

func formatProtectedCommandLiteral(entry shieldedValue, shellName string, info shellQuoteInfo) string {
	slotText := entry.slotText()

	if cmdutil.IsPowerShell(shellName) {
		switch info.context {
		case shellSingleQuoted:
			return powerShellSingleQuotedReplacer.Replace(slotText)
		case shellDoubleQuoted:
			return powerShellDoubleQuotedReplacer.Replace(entry.raw)
		case shellHereDoc:
			if info.hereDoc.quoted {
				// An @'...'@ here-string reads no escapes.
				return slotText
			}
			return powerShellDoubleQuotedReplacer.Replace(slotText)
		case shellUnquoted:
			// Quoted as one word below.
		}
		if decimalNumberPattern.MatchString(entry.raw) {
			// A quoted number is a string to PowerShell: '10' -gt 3 is false.
			return entry.raw
		}
		return "'" + powerShellSingleQuotedReplacer.Replace(entry.raw) + "'"
	}

	switch info.context {
	case shellSingleQuoted:
		if info.ansic {
			return posixANSICReplacer.Replace(slotText)
		}
		return strings.ReplaceAll(slotText, "'", `'\''`)
	case shellDoubleQuoted:
		return posixDoubleQuotedReplacer.Replace(entry.raw)
	case shellHereDoc:
		if info.hereDoc.quoted {
			return slotText
		}
		return posixUnquotedHereDocReplacer.Replace(slotText)
	case shellUnquoted:
		// Quoted as one word below.
	}
	return cmdutil.ShellQuote(entry.raw)
}

func buildShellCommandArgsContext(ctx context.Context, shell []string, cmdStr string) *exec.Cmd {
	if len(shell) == 0 {
		return buildShellCommandContext(ctx, "", cmdStr)
	}

	name := shell[0]
	args := append([]string(nil), shell[1:]...)
	return exec.CommandContext(ctx, name, buildShellArgsForCommand(name, args, cmdStr)...) //nolint:gosec
}

func buildShellArgsForCommand(name string, args []string, cmdStr string) []string {
	if cmdutil.IsPowerShell(name) {
		return appendPowerShellCommandArgs(args, cmdStr)
	}
	return appendShellCommandArgs(args, cmdutil.ShellCommandFlag(name), cmdStr)
}

func shellCommandFromContext(ctx context.Context) string {
	if cfg := config.GetConfig(ctx); cfg != nil && cfg.Core.DefaultShell != "" {
		return cmdutil.GetShellCommand(cfg.Core.DefaultShell)
	}

	if scope := GetEnvScope(ctx); scope != nil {
		if shell, ok := scope.Get("SHELL"); ok && strings.TrimSpace(shell) != "" {
			return shell
		}
	}

	return cmdutil.GetShellCommand("")
}

func commandSubstitutionShellFromContext(ctx context.Context) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	shell, ok := ctx.Value(commandSubstitutionShellKey{}).([]string)
	if !ok || len(shell) == 0 {
		return nil, false
	}
	return append([]string(nil), shell...), true
}

func commandSubstitutionWorkingDirFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	dir, ok := ctx.Value(commandSubstitutionWorkingDirKey{}).(string)
	if !ok || strings.TrimSpace(dir) == "" {
		return "", false
	}
	return dir, true
}

func withCommandTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc, time.Duration) {
	if ctx == nil {
		ctx = context.Background()
	}

	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= timeout {
			return ctx, func() {}, remaining
		}
	}

	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	return commandCtx, cancel, timeout
}

// substituteCommandsWithContext replaces backtick-delimited commands in input
// with their execution output, using the EnvScope from context if available.
func substituteCommandsWithContext(ctx context.Context, input string) (string, error) {
	var result, cmdBuilder strings.Builder
	inCommand := false

	runes := []rune(input)
	for i := 0; i < len(runes); i++ {
		r := runes[i]

		// Count consecutive backslashes so an even run (e.g. \\`) preserves
		// the backslashes and lets the backtick open or close a command, while
		// an odd run escapes the backtick into the active builder.
		if r == '\\' {
			start := i
			for i < len(runes) && runes[i] == '\\' {
				i++
			}
			count := i - start
			dst := &result
			if inCommand {
				dst = &cmdBuilder
			}
			for range count {
				dst.WriteRune('\\')
			}
			if i < len(runes) && runes[i] == '`' && count%2 == 1 {
				dst.WriteRune('`')
				continue
			}
			i--
			continue
		}

		if r == '`' {
			if inCommand {
				if cmdBuilder.Len() == 0 {
					result.WriteString("``")
				} else {
					cmdStr := unescapeDollars(ctx, cmdBuilder.String())
					output, err := runCommandWithContext(ctx, cmdStr)
					if err != nil {
						return "", err
					}
					if shield := expandedValueShieldFrom(ctx); shield != nil {
						output = shield.shield(output)
					}
					result.WriteString(output)
				}
				cmdBuilder.Reset()
				inCommand = false
			} else {
				inCommand = true
			}
		} else if inCommand {
			cmdBuilder.WriteRune(r)
		} else {
			result.WriteRune(r)
		}
	}

	// Unclosed backtick: append the partial command as-is.
	if inCommand {
		result.WriteRune('`')
		result.WriteString(cmdBuilder.String())
	}

	return result.String(), nil
}

func substituteShellCommandsWithContext(ctx context.Context, input string) (string, error) {
	var result strings.Builder
	runes := []rune(input)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '$' || i+1 >= len(runes) || runes[i+1] != '(' {
			result.WriteRune(runes[i])
			continue
		}

		read, err := readShellCommandSubstitution(runes, i+2)
		if err != nil {
			return "", err
		}
		if !read.ok {
			result.WriteString("$(")
			i++
			continue
		}
		output, err := runCommandWithContext(ctx, unescapeDollars(ctx, read.cmd))
		if err != nil {
			return "", err
		}
		if shield := expandedValueShieldFrom(ctx); shield != nil {
			output = shield.shield(output)
		}
		result.WriteString(output)
		i = read.end
	}
	return result.String(), nil
}

type shellCommandSubstitutionRead struct {
	cmd string
	end int
	ok  bool
}

type commandSubstitutionShellKey struct{}
type commandSubstitutionWorkingDirKey struct{}

// WithCommandSubstitutionShell sets the shell used by command substitutions.
func WithCommandSubstitutionShell(ctx context.Context, shell []string) context.Context {
	if ctx == nil || len(shell) == 0 {
		return ctx
	}
	return context.WithValue(ctx, commandSubstitutionShellKey{}, append([]string(nil), shell...))
}

// WithCommandSubstitutionWorkingDir sets the working directory used by command substitutions.
func WithCommandSubstitutionWorkingDir(ctx context.Context, dir string) context.Context {
	if ctx == nil || strings.TrimSpace(dir) == "" {
		return ctx
	}
	return context.WithValue(ctx, commandSubstitutionWorkingDirKey{}, dir)
}

func readShellCommandSubstitution(runes []rune, start int) (shellCommandSubstitutionRead, error) {
	var cmd strings.Builder
	var escaped bool

	for i := start; i < len(runes); i++ {
		r := runes[i]
		if escaped {
			cmd.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			cmd.WriteRune(r)
			escaped = true
			continue
		}
		switch r {
		case '`':
			return shellCommandSubstitutionRead{}, fmt.Errorf("nested command substitution is not supported")
		case ')':
			return shellCommandSubstitutionRead{cmd: cmd.String(), end: i, ok: true}, nil
		case '$':
			if i+1 < len(runes) && runes[i+1] == '(' {
				return shellCommandSubstitutionRead{}, fmt.Errorf("nested command substitution is not supported")
			}
		}
		cmd.WriteRune(r)
	}
	return shellCommandSubstitutionRead{}, nil
}
