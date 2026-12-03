// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { JSONSchema } from '@/lib/schema-utils';
import { ConnectionProviderName, type components } from '@/api/v1/schema';

type ConnectionToolServer = components['schemas']['ConnectionToolServer'];

/** A connection of the DAG's workspace, as the editor completes it. */
export interface EditorConnectionHint {
  name: string;
  provider: ConnectionProviderName;
  /** The connection's MCP servers and their tools, once listed. */
  servers?: ConnectionToolServer[];
}

// The property that tells the mcp.call config apart from the other objects
// with a connection field.
const MCP_CALL_MARKER = 'tool';

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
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
  const pattern = schema.definitions?.connectionName?.pattern;
  if (!pattern || connections.length === 0) {
    return;
  }
  const allNames = connections.map((c) => c.name);
  // An mcp connection's token is issued for its MCP server alone, so only
  // mcp.call takes it. Every other field sends the token to bound hosts.
  const tokenNames = connections
    .filter((c) => c.provider !== ConnectionProviderName.mcp)
    .map((c) => c.name);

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
    const field = record.properties?.connection;
    if (field?.pattern === pattern) {
      const properties = record.properties!;
      const isMCPCall = !!properties[MCP_CALL_MARKER];
      properties.connection = {
        ...field,
        examples: isMCPCall ? allNames : tokenNames,
      };
      const rules = isMCPCall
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
 * in `server`, their tools in `tool`, and each tool's input properties as
 * the keys of `arguments`. Each rule's property extends the one in base, so
 * a reader of the matched rule alone still sees its description. An mcp
 * connection's one server has an empty name and takes no `server`.
 */
function toolCompletionRules(
  connection: EditorConnectionHint,
  base: Record<string, JSONSchema>
): JSONSchema[] {
  const servers = connection.servers ?? [];
  const rules: JSONSchema[] = [];
  const services = servers.map((s) => s.server).filter(Boolean);
  if (services.length > 0) {
    rules.push(
      rule(
        { connection: connection.name },
        { server: { ...base.server, examples: services } }
      )
    );
  }
  for (const server of servers) {
    if (server.tools.length === 0) {
      continue;
    }
    const when: Record<string, string> = server.server
      ? { connection: connection.name, server: server.server }
      : { connection: connection.name };
    rules.push(
      rule(when, {
        tool: { ...base.tool, examples: server.tools.map((t) => t.name) },
      })
    );
    for (const tool of server.tools) {
      const keys = argumentKeys(tool.inputSchema);
      if (Object.keys(keys).length > 0) {
        rules.push(
          rule(
            { ...when, tool: tool.name },
            { arguments: { ...base.arguments, properties: keys } }
          )
        );
      }
    }
  }
  return rules;
}

/** A rule that adds then to an object whose fields equal when. */
function rule(
  when: Record<string, string>,
  then: Record<string, JSONSchema>
): JSONSchema {
  return {
    if: {
      properties: Object.fromEntries(
        Object.entries(when).map(([key, value]) => [key, { const: value }])
      ),
      required: Object.keys(when),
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
