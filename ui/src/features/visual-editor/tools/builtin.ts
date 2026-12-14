// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The keys of the category `builtin` of an agent step (Spec 090). */
export const BUILTIN_TOOLS = [
  'read',
  'write',
  'edit',
  'search',
  'shell',
] as const;
export type BuiltinToolName = (typeof BUILTIN_TOOLS)[number];

/** The built-in tools of each agent provider (Spec 091 Built-in tools). */
const PROVIDER_TOOLS: Record<string, readonly BuiltinToolName[]> = {
  claude: BUILTIN_TOOLS,
  codex: [],
};

/**
 * The built-in tools of the provider of an agent step, or null for a
 * value that names no agent provider. The loader trims the provider.
 */
export function providerBuiltinTools(
  provider: unknown
): readonly BuiltinToolName[] | null {
  if (typeof provider !== 'string') return null;
  const name = provider.trim();
  return Object.prototype.hasOwnProperty.call(PROVIDER_TOOLS, name)
    ? PROVIDER_TOOLS[name]!
    : null;
}

// The white space of Go's strings.TrimSpace, which the loader uses: it has
// U+0085 and lacks U+FEFF, unlike String.prototype.trim.
const EDGE_SPACE =
  /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/g;

/** A command pattern as the loader reads it, without the space around it. */
export function trimPattern(text: string): string {
  return text.replace(EDGE_SPACE, '');
}

/**
 * Whether the loader takes text as a command pattern: a pattern that is
 * empty or `*` would match every command.
 */
function isCommandPattern(text: string): boolean {
  const pattern = trimPattern(text);
  return pattern !== '' && pattern !== '*';
}

function isPatternList(value: unknown): boolean {
  return (
    Array.isArray(value) &&
    value.every((item) => typeof item === 'string' && isCommandPattern(item))
  );
}

/**
 * Whether the form edits value as the `shell` entry of `builtin`: a map
 * with no key besides `allow` and `deny`. A key besides them would be lost
 * when the shell goes, and `shell: true` would allow every command.
 */
export function isShellForm(value: unknown): boolean {
  return (
    typeof value === 'object' &&
    value !== null &&
    !Array.isArray(value) &&
    Object.keys(value).every((key) => key === 'allow' || key === 'deny')
  );
}

/**
 * Whether the loader takes value as the `shell` entry of `builtin`: the
 * keys `allow`, a non-empty list of command patterns, and `deny`, a list
 * of command patterns.
 */
export function isShellEntry(value: Record<string, unknown>): boolean {
  const { allow, deny, ...rest } = value;
  return (
    Object.keys(rest).length === 0 &&
    isPatternList(allow) &&
    (allow as unknown[]).length > 0 &&
    (deny === undefined || isPatternList(deny))
  );
}
