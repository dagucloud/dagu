// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The three kinds of tool of a chat or agent step (Spec 090 UI contract): a
 * DAG tool, an MCP server, and a built-in tool of an agent CLI.
 */
export type ToolKind = 'dag' | 'mcp' | 'builtin';

/** The one label of each kind, which every place of the editor shows. */
const LABELS: Record<ToolKind, string> = {
  dag: 'DAG',
  mcp: 'MCP',
  builtin: 'Built-in',
};

// Literal strings, so that Tailwind finds every class in this file.
const CLASSES: Record<ToolKind, string> = {
  dag: 'text-tool-dag bg-tool-dag/10',
  mcp: 'text-tool-mcp bg-tool-mcp/10',
  builtin: 'text-tool-builtin bg-tool-builtin/10',
};

/** The label of a kind, as a key of the translations. */
export function kindLabel(kind: ToolKind): string {
  return LABELS[kind];
}

/** The Tailwind classes of the colour of a kind. */
export function kindClasses(kind: ToolKind): string {
  return CLASSES[kind];
}
