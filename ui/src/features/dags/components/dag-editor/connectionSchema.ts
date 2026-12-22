// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { JSONSchema } from '@/lib/schema-utils';
import { ConnectionProviderName, type components } from '@/api/v1/schema';

type Connection = components['schemas']['Connection'];
export type ConnectionToolServer =
  components['schemas']['ConnectionToolServer'];
export type ConnectionTool = components['schemas']['ConnectionTool'];

/**
 * The MCP servers of a connection and their tools, as the editor read them.
 * `none` for a connection without MCP servers, and `unread` while no step
 * names the connection and no field asks for them: the editor lists the
 * tools of a named connection alone. `retrying` marks a listing that
 * failed, as a whole or for a server, while it is read again: it stays
 * shown until the new listing replaces it.
 */
export type EditorConnectionTools =
  | { state: 'none' }
  | { state: 'unread' }
  | { state: 'loading' }
  | { state: 'failed'; retrying?: boolean }
  | {
      state: 'ready';
      servers: ConnectionToolServer[];
      retrying?: boolean;
    };

/**
 * A connection of the DAG's workspace as the server listed it, with the
 * tools that the editor read for it.
 */
export interface EditorConnectionHint extends Connection {
  tools: EditorConnectionTools;
}

/**
 * The connections of the DAG's workspace, or of its namespace while namespaces
 * are on, as the editor reads them. `unavailable` while connections are
 * off, before the DAG is read, and for a DAG of a remote node, whose
 * connections this server does not serve. `workspace` is the workspace
 * that the list was read for, as the connection pages name it. `refresh`
 * reads the list again, and the tools that failed to list, and resolves
 * once the list is read. `readFailed` marks a list whose last read failed:
 * it is the list read before. `readTools` asks for the tools of a
 * connection that a field shows, once. `dag` names the saved DAG of the
 * editor, whose model steps read their model choices, while the server
 * reads them for the list's owner. `choicesRevision` changes when the list
 * or the saved DAG changes: choices read before it are stale.
 */
export type EditorConnections =
  | { state: 'unavailable' }
  | { state: 'loading' }
  | { state: 'failed'; refresh(): Promise<void> }
  | {
      state: 'ready';
      workspace: string;
      dag?: string;
      choicesRevision?: number;
      list: EditorConnectionHint[];
      readFailed?: boolean;
      refresh(): Promise<void>;
      readTools(name: string): void;
    };

/** The connections of an editor without a list. */
export const NO_CONNECTIONS: EditorConnections = { state: 'unavailable' };

const NO_HINTS: EditorConnectionHint[] = [];

/** The listed connections, and none until the list is read. */
export function listedConnections(
  connections: EditorConnections
): EditorConnectionHint[] {
  return connections.state === 'ready' ? connections.list : NO_HINTS;
}

/**
 * What a connection field gives the connection to: an mcp.call, a model
 * step or an `llm` block, or a field that sends the connection's token to
 * its bound hosts, such as http.request and mail.
 */
export type ConnectionUse = 'mcp' | 'model' | 'token';

/** The property of a config that names its connection. */
export const CONNECTION_PROPERTY = 'connection';

// The properties that tell the config of a connection field apart: the tool
// of an mcp.call, and the model of a model step or of an `llm` block.
const MCP_CALL_MARKER = 'tool';
const MODEL_MARKERS = ['model', 'api_key_name'];

/** The pattern of the connectionName definition of a DAG schema. */
export function connectionNamePattern(schema: JSONSchema): string | undefined {
  return schema.definitions?.connectionName?.pattern;
}

/**
 * The use of the connection field of an object schema, or null when it has
 * none. A connection field has pattern, the pattern of the connectionName
 * definition.
 */
export function connectionFieldUse(
  object: JSONSchema,
  pattern: string
): ConnectionUse | null {
  const properties = object.properties;
  if (properties?.[CONNECTION_PROPERTY]?.pattern !== pattern) {
    return null;
  }
  if (properties[MCP_CALL_MARKER]) {
    return 'mcp';
  }
  return MODEL_MARKERS.some((key) => properties[key]) ? 'model' : 'token';
}

// The providers of identity connections, which hold no token.
const IDENTITY_PROVIDERS: ReadonlySet<ConnectionProviderName> = new Set([
  ConnectionProviderName.aws,
  ConnectionProviderName.gcp,
  ConnectionProviderName.azure,
  ConnectionProviderName.vault,
  ConnectionProviderName.oidc,
]);

/**
 * Whether a field of use can name a connection of provider, as the server
 * admits it. A model connection holds a model key, which only model steps
 * use, and a model step takes no token. An mcp connection's token is
 * issued for its MCP server alone, so only mcp.call takes it. An identity
 * connection serves only the key `identity`, which is no such field.
 */
export function connectionFits(
  use: ConnectionUse,
  provider: ConnectionProviderName
): boolean {
  if (IDENTITY_PROVIDERS.has(provider)) {
    return false;
  }
  switch (use) {
    case 'model':
      return provider === ConnectionProviderName.model;
    case 'mcp':
      return provider !== ConnectionProviderName.model;
    case 'token':
      return (
        provider !== ConnectionProviderName.model &&
        provider !== ConnectionProviderName.mcp
      );
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * The servers of a tool listing that an mcp.call names in `server`: the
 * services of the connection. An mcp connection's one server has an empty
 * name and takes no `server`.
 */
export function namedServers(
  servers: ConnectionToolServer[]
): ConnectionToolServer[] {
  return servers.filter((server) => server.server !== '');
}

/** A listed tool and its server: empty for an mcp connection's one server. */
export interface ScopedTool {
  server: string;
  tool: ConnectionTool;
}

/**
 * The listed servers whose tools an mcp.call that names server can call:
 * the one that it names, an mcp connection's one server, or every server
 * while it names none, since a tool picked from them names its server.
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

/** The tools of the servers in scope of server, each with its server. */
export function toolsInScope(
  servers: ConnectionToolServer[],
  server: string
): ScopedTool[] {
  return serversInScope(servers, server).flatMap((listed) =>
    listed.tools.map((tool) => ({ server: listed.server, tool }))
  );
}

/**
 * The tool in scope of server that name names, when one server alone lists
 * it. A name that several servers list names no tool until the call names
 * its server.
 */
export function resolveTool(
  servers: ConnectionToolServer[],
  server: string,
  name: string
): ScopedTool | undefined {
  const found = toolsInScope(servers, server).filter(
    (listed) => listed.tool.name === name
  );
  return found.length === 1 ? found[0] : undefined;
}

/**
 * Completes the connection fields of schema, recognized by the pattern of
 * its connectionName definition: each field offers the names of the
 * connections it can use. An mcp.call also completes `server`, `tool`, and
 * the keys of `arguments` from the listed tools of the connection it names.
 * Examples and conditional properties complete values without restricting
 * them.
 */
export function applyConnectionCompletion(
  schema: JSONSchema,
  connections: EditorConnectionHint[]
): void {
  const pattern = connectionNamePattern(schema);
  if (!pattern || connections.length === 0) {
    return;
  }

  // A dereferenced schema shares an object at each use of a definition.
  const visited = new WeakSet<object>();
  const visit = (node: unknown): void => {
    if (typeof node !== 'object' || node === null || visited.has(node)) {
      return;
    }
    visited.add(node);
    if (Array.isArray(node)) {
      node.forEach(visit);
      return;
    }
    const record = node as JSONSchema;
    const use = connectionFieldUse(record, pattern);
    if (use) {
      const properties = record.properties!;
      properties[CONNECTION_PROPERTY] = {
        ...properties[CONNECTION_PROPERTY],
        examples: connections
          .filter((c) => connectionFits(use, c.provider))
          .map((c) => c.name),
      };
      const rules =
        use === 'mcp'
          ? connections.flatMap((c) => toolCompletionRules(c, properties))
          : [];
      if (rules.length > 0) {
        record.allOf = [...(record.allOf ?? []), ...rules];
      }
    }
    Object.values(record).forEach(visit);
  };
  visit(schema);
}

/**
 * The rules that complete an mcp.call through connection: its MCP services
 * in `server`, the tools in scope of each server, and of no server
 * (`toolsInScope`), in `tool`, and the input properties of each tool that
 * the scope resolves (`resolveTool`) as the keys of `arguments`. Each rule's
 * property extends the one in base, so a reader of the matched rule alone
 * still sees its description.
 */
function toolCompletionRules(
  connection: EditorConnectionHint,
  base: Record<string, JSONSchema>
): JSONSchema[] {
  const servers =
    connection.tools.state === 'ready' ? connection.tools.servers : [];
  const rules: JSONSchema[] = [];
  const services = namedServers(servers).map((s) => s.server);
  if (services.length > 0) {
    rules.push(
      rule(
        { connection: connection.name },
        { server: { ...base.server, examples: services } }
      )
    );
  }
  // The rules of a call without a server come last: a reader that skips
  // their `not`, as getSchemaAtPath does, takes the first rule that fits.
  for (const scope of [...services, '']) {
    const names = [
      ...new Set(toolsInScope(servers, scope).map((t) => t.tool.name)),
    ];
    if (names.length === 0) {
      continue;
    }
    const when: Record<string, string> = scope
      ? { connection: connection.name, server: scope }
      : { connection: connection.name };
    const without = scope ? undefined : 'server';
    rules.push(
      rule(when, { tool: { ...base.tool, examples: names } }, without)
    );
    for (const name of names) {
      const keys = argumentKeys(
        resolveTool(servers, scope, name)?.tool.inputSchema
      );
      if (Object.keys(keys).length > 0) {
        rules.push(
          rule(
            { ...when, tool: name },
            { arguments: { ...base.arguments, properties: keys } },
            without
          )
        );
      }
    }
  }
  return rules;
}

/**
 * A rule that adds then to an object whose fields equal when, and that
 * lacks the field without when one is given.
 */
function rule(
  when: Record<string, string>,
  then: Record<string, JSONSchema>,
  without?: string
): JSONSchema {
  return {
    if: {
      properties: Object.fromEntries(
        Object.entries(when).map(([key, value]) => [key, { const: value }])
      ),
      required: Object.keys(when),
      ...(without ? { not: { required: [without] } } : {}),
    },
    then: { properties: then },
  };
}

/**
 * The keys of a tool's input with their descriptions only. A value may be a
 * reference that resolves when the step runs, so no type is checked here.
 */
function argumentKeys(inputSchema: unknown): Record<string, JSONSchema> {
  const properties = isRecord(inputSchema) ? inputSchema.properties : null;
  if (!isRecord(properties)) {
    return {};
  }
  return Object.fromEntries(
    Object.entries(properties).map(([key, value]) => [
      key,
      isRecord(value) && typeof value.description === 'string'
        ? { description: value.description }
        : {},
    ])
  );
}
