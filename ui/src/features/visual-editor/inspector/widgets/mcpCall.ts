// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps, UiSchema } from '@rjsf/utils';
import { useEffect } from 'react';
import { ConnectionGrant, ConnectionProviderName } from '@/api/v1/schema';
import {
  CONNECTION_PROPERTY,
  connectionFits,
  resolveTool,
  toolsInScope,
  type ConnectionToolServer,
  type EditorConnectionHint,
  type EditorConnections,
  type ScopedTool,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { contextConnections } from './ConnectionField';
import {
  SHOWN_WHEN_OPTION,
  useObjectData,
  type ShownWhen,
} from './ObjectTemplate';

/** The fields of an mcp.call that its connection drives, in their order. */
export const SERVER_PROPERTY = 'server';
export const TOOL_PROPERTY = 'tool';
export const ARGUMENTS_PROPERTY = 'arguments';
const DRIVEN_PROPERTIES = [
  SERVER_PROPERTY,
  TOOL_PROPERTY,
  ARGUMENTS_PROPERTY,
] as const;
const URL_PROPERTY = 'url';

/**
 * What the tool listing of a call's connection gives its fields. `plain`
 * while the form has no list, the call names no connection or a `url`, or
 * the list lacks the connection or it serves no mcp.call: the fields take
 * text, as without a list. `none` for a connection without MCP servers.
 * `retry` reads the list again, and the tools that failed to list;
 * `retrying` holds while it runs.
 */
export type McpCallTools =
  | { state: 'plain' }
  | { state: 'loading' }
  | { state: 'none' }
  | { state: 'failed'; retry(): void; retrying: boolean }
  | {
      state: 'ready';
      servers: ConnectionToolServer[];
      retry(): void;
      retrying: boolean;
    };

/** An mcp.call as its fields read it: its values and its connection's tools. */
export interface McpCall {
  /** The listed connection that the call names, when it serves an mcp.call. */
  connection?: EditorConnectionHint;
  server: string;
  tool: string;
  /** The endpoint that the call names in place of its connection's servers. */
  url: string;
  tools: McpCallTools;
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
    case 'unread':
    case 'loading':
      return LOADING;
    case 'failed':
      return { state: 'failed', retry, retrying: Boolean(tools.retrying) };
    case 'ready':
      return tools.servers.length === 0
        ? NONE
        : {
            state: 'ready',
            servers: tools.servers,
            retry,
            retrying: Boolean(tools.retrying),
          };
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
    url: nameOf(values[URL_PROPERTY]),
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
    // A call with a url calls that endpoint, which the list does not hold.
    // A static mcp connection serves no mcp.call, which the step check
    // reports at the connection.
    tools:
      call.url || connection.grant === ConnectionGrant.static
        ? PLAIN
        : toolsOf(connection, connections.refresh),
  };
}

/**
 * The mcp.call of an rjsf field of its config, from the data of the config
 * and the connections of the form. A field that shows the call asks for
 * the tools of its connection while they are unread.
 */
export function useMcpCall(props: FieldProps): McpCall {
  const connections = contextConnections(props.registry.formContext);
  const call = mcpCallOf(useObjectData(), connections);
  // A static mcp connection serves no mcp.call, so its tools stay unread.
  const unread =
    connections.state === 'ready' &&
    call.connection?.tools.state === 'unread' &&
    call.connection.grant !== ConnectionGrant.static
      ? call.connection.name
      : '';
  useEffect(() => {
    if (unread && connections.state === 'ready') {
      connections.readTools(unread);
    }
  }, [connections, unread]);
  return call;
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
 * Whether the call must name a server: a connection with services calls
 * the server of one, unless the call names a url.
 */
export function needsServer(call: McpCall): boolean {
  return (
    call.connection !== undefined && !takesNoServer(call) && call.url === ''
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

/** The listed tools that the call can name (`toolsInScope`). */
export function callTools(call: McpCall): ScopedTool[] {
  return call.tools.state === 'ready'
    ? toolsInScope(call.tools.servers, call.server)
    : [];
}

/** The listed tool that the call names (`resolveTool`). */
export function namedTool(call: McpCall): ScopedTool | undefined {
  return call.tools.state === 'ready' && call.tool
    ? resolveTool(call.tools.servers, call.server, call.tool)
    : undefined;
}

/**
 * The servers in scope that list the call's tool. More than one leaves the
 * tool unresolved until the call names its server.
 */
export function toolServers(call: McpCall): string[] {
  return callTools(call)
    .filter((listed) => listed.tool.name === call.tool)
    .map((listed) => listed.server);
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
