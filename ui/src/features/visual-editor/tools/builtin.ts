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

/**
 * Whether the server takes text as a command pattern of `shell`: a pattern
 * that is empty or `*` would match every command.
 */
export function isCommandPattern(text: string): boolean {
  const pattern = text.trim();
  return pattern !== '' && pattern !== '*';
}
