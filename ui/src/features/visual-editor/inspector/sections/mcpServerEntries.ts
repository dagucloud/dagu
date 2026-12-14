// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type CliProvider, findCliProvider } from '@/lib/cliProviders';
import { isPlainObject } from '../paramsForm';
import type { FieldChange } from '../types';
import type { ModelAction } from '../widgets/modelStep';

/** The key of a step's `with` that names its MCP servers (Spec 095 One Key). */
export const MCP_SERVERS_PROPERTY = 'mcp_servers';

const CONNECTION_KEY = 'connection';
const TOOLS_KEY = 'tools';
const UNATTENDED_KEY = 'unattended';
const ENTRY_KEYS = [CONNECTION_KEY, TOOLS_KEY, UNATTENDED_KEY];

/**
 * An entry of `mcp_servers` as the form reads it: one that names an mcp
 * connection, by its name alone (`short`) or as an object with the
 * allow-list `tools` and `unattended` when it sets them, or one that the
 * form leaves to the YAML, such as a Google preset or an inline entry.
 */
export type McpServerEntry =
  | {
      kind: 'connection';
      connection: string;
      short: boolean;
      tools?: string[];
      unattended?: string[];
    }
  | { kind: 'other'; raw: unknown };

/** An entry of `mcp_servers` that names an mcp connection. */
export type ConnectionEntry = Extract<McpServerEntry, { kind: 'connection' }>;

/** A tool of an entry, as its row shows it. */
export interface ToolRow {
  name: string;
  /** Whether the connection's catalog lists the tool. */
  listed: boolean;
  /** Whether the step offers the tool to the model. */
  offered: boolean;
  /** Whether the step calls the tool without a person. */
  unattended: boolean;
}

/**
 * Why a step cannot name MCP servers in this version of Dagu, or null when
 * it can: `dagu validate` takes `mcp_servers` on chat.completion, and on
 * agent.run with an agent CLI that reaches the MCP gateway.
 */
export type McpServersRefusal = 'action' | 'provider' | null;

/**
 * Why a step of action with the `with` block value cannot name MCP servers,
 * given clis, the built-in CLIs.
 */
export function mcpServersRefusal(
  action: ModelAction,
  value: unknown,
  clis: readonly CliProvider[] | undefined
): McpServersRefusal {
  switch (action) {
    case 'chat.completion':
      return null;
    case 'agent.run': {
      const provider = isPlainObject(value) ? value.provider : undefined;
      return findCliProvider(clis, provider)?.agentRunKeys.includes(
        MCP_SERVERS_PROPERTY
      )
        ? null
        : 'provider';
    }
    case 'harness.run':
      return 'action';
  }
}

/** The rule of the loader for the name of a connection. */
const CONNECTION_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** Whether the loader takes name as the name of a connection. */
export function isConnectionName(name: string): boolean {
  return CONNECTION_NAME.test(name);
}

/**
 * Whether the server takes name as a tool name: a name that is blank or
 * holds a reference fails validation.
 */
export function isToolName(name: string): boolean {
  return name.trim() !== '' && !name.includes('$');
}

function namesOf(value: unknown): string[] | undefined | null {
  if (value === undefined) {
    return undefined;
  }
  return Array.isArray(value) &&
    value.every((name): name is string => typeof name === 'string')
    ? value
    : null;
}

function readEntry(raw: unknown): McpServerEntry {
  if (typeof raw === 'string') {
    // A name with a slash names a Google preset.
    return raw.includes('/')
      ? { kind: 'other', raw }
      : { kind: 'connection', connection: raw, short: true };
  }
  if (!isPlainObject(raw)) {
    return { kind: 'other', raw };
  }
  const connection = raw[CONNECTION_KEY];
  if (
    typeof connection !== 'string' ||
    Object.keys(raw).some((key) => !ENTRY_KEYS.includes(key))
  ) {
    return { kind: 'other', raw };
  }
  const tools = namesOf(raw[TOOLS_KEY]);
  const unattended = namesOf(raw[UNATTENDED_KEY]);
  if (tools === null || unattended === null) {
    return { kind: 'other', raw };
  }
  return {
    kind: 'connection',
    connection,
    short: false,
    tools,
    unattended,
  };
}

/** The entries of value, `mcp_servers` of a step, or null when it is no list. */
export function readEntries(value: unknown): McpServerEntry[] | null {
  if (value === undefined || value === null) {
    return [];
  }
  return Array.isArray(value) ? value.map(readEntry) : null;
}

/**
 * The tools of entry: each that the catalog lists, in its order, then each
 * that the entry names and the catalog lacks, which fails the step when it
 * starts.
 */
export function toolRows(entry: ConnectionEntry, catalog: string[]): ToolRow[] {
  const named = [...(entry.tools ?? []), ...(entry.unattended ?? [])];
  const unlisted = named.filter(
    (name, i) => !catalog.includes(name) && named.indexOf(name) === i
  );
  return [...catalog, ...unlisted].map((name) => ({
    name,
    listed: catalog.includes(name),
    offered: entry.tools?.includes(name) ?? true,
    unattended: entry.unattended?.includes(name) ?? false,
  }));
}

/** The changes that add an entry for connection after count entries. */
export function addEntry(count: number, connection: string): FieldChange[] {
  return [{ path: [MCP_SERVERS_PROPERTY, count], value: connection }];
}

/** The changes that remove the entry at index of count entries. */
export function removeEntry(count: number, index: number): FieldChange[] {
  return count === 1
    ? [{ path: [MCP_SERVERS_PROPERTY], value: undefined }]
    : [{ path: [MCP_SERVERS_PROPERTY, index], value: undefined }];
}

type ListKey = typeof TOOLS_KEY | typeof UNATTENDED_KEY;

/**
 * The changes that remove name from the list key of the entry at index,
 * item by item from the last, so that the other items keep their comments
 * and quotes. A list of `unattended` that the removal empties goes.
 */
function removeName(
  index: number,
  entry: ConnectionEntry,
  key: ListKey,
  name: string
): FieldChange[] {
  const list = entry[key] ?? [];
  if (key === UNATTENDED_KEY && list.every((item) => item === name)) {
    return [{ path: [MCP_SERVERS_PROPERTY, index, key], value: undefined }];
  }
  return list
    .map((item, at) => (item === name ? at : -1))
    .filter((at) => at >= 0)
    .reverse()
    .map((at) => ({
      path: [MCP_SERVERS_PROPERTY, index, key, at],
      value: undefined,
    }));
}

/**
 * The changes that add name to the list key of the entry at index. An
 * entry of a name alone becomes an object with the list.
 */
function addName(
  index: number,
  entry: ConnectionEntry,
  key: ListKey,
  name: string
): FieldChange[] {
  if (entry.short) {
    return [
      {
        path: [MCP_SERVERS_PROPERTY, index],
        value: { [CONNECTION_KEY]: entry.connection, [key]: [name] },
      },
    ];
  }
  const list = entry[key];
  return list
    ? [{ path: [MCP_SERVERS_PROPERTY, index, key, list.length], value: name }]
    : [{ path: [MCP_SERVERS_PROPERTY, index, key], value: [name] }];
}

/**
 * The changes that offer the tool name of the entry at index, or stop
 * offering it, given the tool names of the connection's catalog. An entry
 * that offers every tool gets the allow-list of the catalog less the tool.
 * A tool that is no longer offered no longer runs without a person either.
 */
export function offerTool(
  index: number,
  entry: ConnectionEntry,
  catalog: string[],
  name: string,
  offered: boolean
): FieldChange[] {
  if (offered) {
    return entry.tools && !entry.tools.includes(name)
      ? addName(index, entry, TOOLS_KEY, name)
      : [];
  }
  const changes: FieldChange[] = [];
  if (entry.tools) {
    changes.push(...removeName(index, entry, TOOLS_KEY, name));
  } else {
    const tools = catalog.filter((tool) => tool !== name);
    changes.push(
      entry.short
        ? {
            path: [MCP_SERVERS_PROPERTY, index],
            value: { [CONNECTION_KEY]: entry.connection, [TOOLS_KEY]: tools },
          }
        : { path: [MCP_SERVERS_PROPERTY, index, TOOLS_KEY], value: tools }
    );
  }
  if (entry.unattended?.includes(name)) {
    changes.push(...removeName(index, entry, UNATTENDED_KEY, name));
  }
  return changes;
}

/**
 * The changes that let the tool name of the entry at index run without a
 * person, or stop it.
 */
export function runUnattended(
  index: number,
  entry: ConnectionEntry,
  name: string,
  unattended: boolean
): FieldChange[] {
  if (!unattended) {
    return removeName(index, entry, UNATTENDED_KEY, name);
  }
  return entry.unattended?.includes(name)
    ? []
    : addName(index, entry, UNATTENDED_KEY, name);
}
