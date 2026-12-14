// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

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
 * Whether a step of action takes `mcp_servers` in this version of Dagu:
 * `dagu validate` refuses the key on every AI step but chat.completion.
 */
export function takesMcpServers(action: ModelAction): boolean {
  return action === 'chat.completion';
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

/** The lists of an entry that a change sets, each left out when it stays. */
interface Lists {
  tools?: string[];
  unattended?: string[];
}

/**
 * The changes that set the lists of next in the entry at index. An empty
 * `unattended` is left out, and an entry of a name alone becomes an object.
 */
function setLists(
  index: number,
  entry: ConnectionEntry,
  next: Lists
): FieldChange[] {
  const lists: Lists = {
    tools: TOOLS_KEY in next ? next.tools : entry.tools,
    unattended: UNATTENDED_KEY in next ? next.unattended : entry.unattended,
  };
  if (lists.unattended?.length === 0) {
    lists.unattended = undefined;
  }
  if (entry.short) {
    return [
      {
        path: [MCP_SERVERS_PROPERTY, index],
        value: {
          [CONNECTION_KEY]: entry.connection,
          ...(lists.tools ? { [TOOLS_KEY]: lists.tools } : {}),
          ...(lists.unattended ? { [UNATTENDED_KEY]: lists.unattended } : {}),
        },
      },
    ];
  }
  return (Object.keys(next) as (keyof Lists)[]).map((key) => ({
    path: [MCP_SERVERS_PROPERTY, index, key],
    value: lists[key],
  }));
}

/**
 * The changes that offer the tool name of the entry at index, or stop
 * offering it, given the names of the connection's catalog. An entry that
 * offers every tool gets the allow-list of the catalog. A tool that is no
 * longer offered no longer runs without a person either.
 */
export function offerTool(
  index: number,
  entry: ConnectionEntry,
  catalog: string[],
  name: string,
  offered: boolean
): FieldChange[] {
  const base = entry.tools ?? catalog;
  if (offered) {
    return setLists(index, entry, {
      tools: base.includes(name) ? base : [...base, name],
    });
  }
  const next: Lists = { tools: base.filter((tool) => tool !== name) };
  if (entry.unattended?.includes(name)) {
    next.unattended = entry.unattended.filter((tool) => tool !== name);
  }
  return setLists(index, entry, next);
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
  const others = (entry.unattended ?? []).filter((tool) => tool !== name);
  return setLists(index, entry, {
    unattended: unattended ? [...others, name] : others,
  });
}
