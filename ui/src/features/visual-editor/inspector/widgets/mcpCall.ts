// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldPathList, UiSchema } from '@rjsf/utils';
import { ConnectionProviderName } from '@/api/v1/schema';
import {
  CONNECTION_PROPERTY,
  connectionFits,
  type ConnectionTool,
  type ConnectionToolServer,
  type EditorConnectionHint,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { contextConnections } from './ConnectionField';
import { SHOWN_WHEN_OPTION, type ShownWhen } from './ObjectTemplate';

/** The fields of an mcp.call that its connection drives, in their order. */
export const SERVER_PROPERTY = 'server';
export const TOOL_PROPERTY = 'tool';
export const ARGUMENTS_PROPERTY = 'arguments';
const DRIVEN_PROPERTIES = [
  SERVER_PROPERTY,
  TOOL_PROPERTY,
  ARGUMENTS_PROPERTY,
] as const;

/**
 * What the tool listing of a call's connection gives its fields. `plain`
 * while the form has no list, the call names no connection, or the list
 * lacks the connection or it serves no mcp.call: the fields take text, as
 * without a list. `none` for a connection without MCP servers. `retry`
 * reads the list again, and the tools that failed to list.
 */
export type McpCallTools =
  | { state: 'plain' }
  | { state: 'loading' }
  | { state: 'none' }
  | { state: 'failed'; retry(): void }
  | { state: 'ready'; servers: ConnectionToolServer[]; retry(): void };

/** An mcp.call as its fields read it: its values and its connection's tools. */
export interface McpCall {
  /** The listed connection that the call names, when it serves an mcp.call. */
  connection?: EditorConnectionHint;
  server: string;
  tool: string;
  tools: McpCallTools;
}

/** A listed tool and its server: empty for an mcp connection's one server. */
export interface ListedTool {
  server: string;
  tool: ConnectionTool;
}

const PLAIN: McpCallTools = { state: 'plain' };
const LOADING: McpCallTools = { state: 'loading' };
const NONE: McpCallTools = { state: 'none' };

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// YAML reads a name such as 123 as a number.
function nameOf(value: unknown): string {
  return typeof value === 'string' || typeof value === 'number'
    ? String(value)
    : '';
}

function toolsOf(
  connection: EditorConnectionHint,
  retry: () => void
): McpCallTools {
  const { tools } = connection;
  switch (tools.state) {
    case 'none':
      return NONE;
    case 'unlisted':
      // A static mcp connection serves no mcp.call, which the step check
      // reports at the connection.
      return PLAIN;
    case 'unread':
    case 'loading':
      return LOADING;
    case 'failed':
      return { state: 'failed', retry };
    case 'ready':
      return tools.servers.length === 0
        ? NONE
        : { state: 'ready', servers: tools.servers, retry };
  }
}

/** The mcp.call whose config is data, with the tools that connections give it. */
export function mcpCallOf(
  data: unknown,
  connections: EditorConnections
): McpCall {
  const values = isRecord(data) ? data : {};
  const name = nameOf(values[CONNECTION_PROPERTY]);
  const call = {
    server: nameOf(values[SERVER_PROPERTY]),
    tool: nameOf(values[TOOL_PROPERTY]),
  };
  if (
    !name ||
    connections.state === 'unavailable' ||
    connections.state === 'failed'
  ) {
    return { ...call, tools: PLAIN };
  }
  if (connections.state === 'loading') {
    return { ...call, tools: LOADING };
  }
  const connection = connections.list.find((c) => c.name === name);
  if (!connection || !connectionFits('mcp', connection.provider)) {
    return { ...call, tools: PLAIN };
  }
  return {
    ...call,
    connection,
    tools: toolsOf(connection, connections.refresh),
  };
}

/**
 * The mcp.call of the field at path, from the form's data and connections
 * in formContext (`InspectorFormContext`).
 */
export function mcpCallAt(formContext: unknown, path: FieldPathList): McpCall {
  let data = (formContext as { formData?: unknown } | undefined)?.formData;
  for (const key of path.slice(0, -1)) {
    data =
      isRecord(data) || Array.isArray(data)
        ? (data as Record<string | number, unknown>)[key]
        : undefined;
  }
  return mcpCallOf(data, contextConnections(formContext));
}

/**
 * Whether the call takes no server: an mcp connection calls its one MCP
 * server, and a connection without MCP servers has none to name.
 */
export function takesNoServer(call: McpCall): boolean {
  return (
    call.connection?.provider === ConnectionProviderName.mcp ||
    call.tools.state === 'none'
  );
}

/**
 * Whether the server field shows: a call that takes no server shows it
 * only while it names one, so that it can be cleared.
 */
export function showsServer(call: McpCall): boolean {
  return call.server !== '' || !takesNoServer(call);
}

const serverShown: ShownWhen = (data, formContext) =>
  showsServer(mcpCallOf(data, contextConnections(formContext)));

/**
 * The listed servers whose tools the call can name: the one that its server
 * names, an mcp connection's one server, or every server while the call
 * names none, since a tool's server comes with the tool.
 */
export function serversInScope(
  servers: ConnectionToolServer[],
  server: string
): ConnectionToolServer[] {
  return servers.filter(
    (listed) =>
      listed.server === '' || server === '' || listed.server === server
  );
}

/** The tools of servers, each with its server. */
export function listedTools(servers: ConnectionToolServer[]): ListedTool[] {
  return servers.flatMap((listed) =>
    listed.tools.map((tool) => ({ server: listed.server, tool }))
  );
}

/** The listed tool that the call names, if its servers list it. */
export function namedTool(call: McpCall): ListedTool | undefined {
  if (call.tools.state !== 'ready' || !call.tool) {
    return undefined;
  }
  return listedTools(serversInScope(call.tools.servers, call.server)).find(
    (listed) => listed.tool.name === call.tool
  );
}

/**
 * The uiSchema entries of the fields of an mcp.call config that its
 * connection drives, for the config's properties, and the order that puts
 * them after the connection: server, tool, then arguments.
 */
export function mcpCallUiSchema(properties: string[]): UiSchema {
  const fields: Record<(typeof DRIVEN_PROPERTIES)[number], UiSchema> = {
    [SERVER_PROPERTY]: {
      'ui:field': 'McpServer',
      'ui:options': { [SHOWN_WHEN_OPTION]: serverShown },
    },
    [TOOL_PROPERTY]: { 'ui:field': 'McpTool' },
    [ARGUMENTS_PROPERTY]: {
      'ui:field': 'McpArguments',
      'ui:fieldReplacesAnyOrOneOf': true,
    },
  };
  const driven = DRIVEN_PROPERTIES.filter((name) => properties.includes(name));
  const others = properties.filter(
    (name) => !(driven as readonly string[]).includes(name)
  );
  const after = others.indexOf(CONNECTION_PROPERTY) + 1;
  return {
    ...Object.fromEntries(driven.map((name) => [name, fields[name]])),
    'ui:order': [...others.slice(0, after), ...driven, ...others.slice(after)],
  };
}
