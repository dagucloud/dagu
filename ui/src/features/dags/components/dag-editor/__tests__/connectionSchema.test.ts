// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionProviderName, ConnectionStatus } from '@/api/v1/schema';
import {
  rawSchema,
  realSchema,
} from '@/features/visual-editor/inspector/__tests__/realSchema';
import { getSchemaAtPath, type JSONSchema } from '@/lib/schema-utils';
import { describe, expect, it } from 'vitest';
import {
  connectionFieldUse,
  connectionNamePattern,
  resolveTool,
  type ConnectionTool,
  type ConnectionToolServer,
  type ConnectionUse,
} from '../connectionSchema';
import { buildAugmentedDAGSchema } from '../customActionSchema';
import { connectionHint } from './connectionHint';

const tracker = connectionHint({
  name: 'tracker',
  provider: ConnectionProviderName.mcp,
  status: ConnectionStatus.connected,
  tools: {
    state: 'ready',
    servers: [
      {
        server: '',
        tools: [
          {
            name: 'create_issue',
            inputSchema: {
              type: 'object',
              properties: {
                title: { type: 'string', description: 'Issue title' },
                labels: { type: 'array' },
              },
            },
          },
          { name: 'list_issues', inputSchema: { type: 'object' } },
        ],
      },
    ],
  },
});
const github = connectionHint({
  name: 'github',
  provider: ConnectionProviderName.oauth2,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
});
// A connection whose services are presets with MCP servers.
const notes = connectionHint({
  name: 'notes',
  provider: ConnectionProviderName.google,
  status: ConnectionStatus.needs_reconnect,
  tools: {
    state: 'ready',
    servers: [
      {
        server: 'drive',
        tools: [{ name: 'add_note', inputSchema: { type: 'object' } }],
      },
    ],
  },
});
const claude = connectionHint({
  name: 'claude',
  provider: ConnectionProviderName.model,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
});
const backup = connectionHint({
  name: 'backup',
  provider: ConnectionProviderName.aws,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
});

// Two services of one connection that list a tool of the same name.
const search = (description: string): ConnectionTool => ({
  name: 'search',
  inputSchema: {
    type: 'object',
    properties: { q: { type: 'string', description } },
  },
});
const mailServers: ConnectionToolServer[] = [
  {
    server: 'gmail',
    tools: [
      search('Mail query'),
      { name: 'send', inputSchema: { type: 'object', properties: { to: {} } } },
    ],
  },
  { server: 'drive', tools: [search('File query')] },
];

// The with block of an mcp.call step that names tracker.
const trackerCall = 'connection: tracker\ntool: create_issue\n';

describe.skipIf(!realSchema)('connection completion', () => {
  const schema = buildAugmentedDAGSchema(
    realSchema!,
    [],
    [],
    [],
    [],
    [tracker, github, notes, claude, backup]
  );
  const definitions = schema.definitions!;
  // The schema of a field of the config named definition, for its YAML.
  const at = (definition: string, field: string, yaml = '') =>
    getSchemaAtPath(definitions[definition] as JSONSchema, [field], yaml);

  // An mcp connection's token is only for its MCP server, so a field that
  // sends the token to bound hosts does not offer it. A model connection
  // holds a model key, which only model steps take. An identity connection
  // has no token, so no field offers it.
  it('offers each field the connections it can use', () => {
    expect(at('mcpCallActionConfig', 'connection')?.examples).toEqual([
      'tracker',
      'github',
      'notes',
    ]);
    expect(at('httpExecutorConfig', 'connection')?.examples).toEqual([
      'github',
      'notes',
    ]);
    expect(at('mailAccount', 'connection')?.examples).toEqual([
      'github',
      'notes',
    ]);
    expect(getSchemaAtPath(schema, ['smtp', 'connection'])?.examples).toEqual([
      'github',
      'notes',
    ]);
  });

  it('offers a model field only the model connections', () => {
    for (const definition of [
      'chatCompletionActionConfig',
      'agentRunActionConfig',
      'llmConfig',
    ]) {
      expect(at(definition, 'connection')?.examples).toEqual(['claude']);
    }
    // A model of the fallback list names its own connection.
    const models = definitions.llmConfig!.properties!.model!.oneOf![1]!;
    const items = models.items as JSONSchema;
    expect(items.properties!.connection!.examples).toEqual(['claude']);
  });

  it('offers the tools and argument keys of the named connection', () => {
    const tool = at('mcpCallActionConfig', 'tool', trackerCall);
    expect(tool?.examples).toEqual(['create_issue', 'list_issues']);
    expect(tool?.description).toBe('Name of the MCP tool to call.');
    expect(
      at('mcpCallActionConfig', 'arguments', trackerCall)?.properties
    ).toEqual({ title: { description: 'Issue title' }, labels: {} });
  });

  it('offers the tools of the service that server names', () => {
    const notesCall = 'connection: notes\nserver: drive\ntool: add_note\n';
    expect(at('mcpCallActionConfig', 'server', notesCall)?.examples).toEqual([
      'drive',
    ]);
    expect(at('mcpCallActionConfig', 'tool', notesCall)?.examples).toEqual([
      'add_note',
    ]);
  });

  // A call without a server can name the tool of any service, and takes
  // the argument keys of a tool that one service alone lists.
  it('offers the tools of every service while server is unset', () => {
    const mail = { ...notes, name: 'mail' };
    mail.tools = { state: 'ready', servers: mailServers };
    const config = buildAugmentedDAGSchema(realSchema!, [], [], [], [], [mail])
      .definitions!.mcpCallActionConfig as JSONSchema;
    const field = (name: string, yaml: string) =>
      getSchemaAtPath(config, [name], yaml);

    expect(field('tool', 'connection: mail\n')?.examples).toEqual([
      'search',
      'send',
    ]);
    expect(
      field('arguments', 'connection: mail\ntool: send\n')?.properties
    ).toEqual({ to: {} });
    expect(
      field('arguments', 'connection: mail\nserver: drive\ntool: search\n')
        ?.properties
    ).toEqual({ q: { description: 'File query' } });
  });
});

describe('resolveTool', () => {
  it('names a tool that one server in scope lists', () => {
    expect(resolveTool(mailServers, '', 'send')?.server).toBe('gmail');
    expect(resolveTool(mailServers, 'drive', 'search')?.server).toBe('drive');
  });

  // Several services list search: the call must name its server.
  it('names no tool that several servers in scope list', () => {
    expect(resolveTool(mailServers, '', 'search')).toBeUndefined();
  });
});

// Each object of the DAG schema with a connection property, by the
// definition that holds it and its path there ('#' for the root), with the
// use of its field: null for a connection that the editor does not
// complete, as one that is not a connection name or one of mcp_servers. A
// new one fails here until its use is decided, since the use comes from the
// names of its sibling properties.
const CONNECTION_FIELDS: Record<string, ConnectionUse | null> = {
  '#.properties.smtp': 'token',
  httpExecutorConfig: 'token',
  mailAccount: 'token',
  mcpCallActionConfig: 'mcp',
  llmConfig: 'model',
  'llmConfig.properties.model.oneOf.1.items': 'model',
  chatCompletionActionConfig: 'model',
  agentRunActionConfig: 'model',
  'agentRunActionConfig.properties.fallback.items': 'model',
  harnessProviderConfig: null,
  harnessExecutorConfig: null,
  'mcpServers.items.oneOf.1': null,
};

describe.skipIf(!rawSchema || !realSchema)('connection fields', () => {
  it('gives every connection field of the DAG schema its use', () => {
    const pattern = connectionNamePattern(realSchema!)!;
    const found: Record<string, ConnectionUse | null> = {};
    // The schema as written holds each field once; the dereferenced one,
    // walked beside it, holds the field as the editor reads it.
    const walk = (raw: unknown, resolved: unknown, path: string[]) => {
      if (typeof raw !== 'object' || raw === null) {
        return;
      }
      const node = raw as JSONSchema;
      if (node.properties?.connection) {
        found[path.join('.')] = connectionFieldUse(
          resolved as JSONSchema,
          pattern
        );
      }
      for (const [key, child] of Object.entries(raw)) {
        const next = (resolved as Record<string, unknown> | undefined)?.[key];
        walk(child, next, [...path, key]);
      }
    };
    const { definitions, ...root } = rawSchema!;
    walk(root, realSchema, ['#']);
    for (const [name, definition] of Object.entries(definitions ?? {})) {
      walk(definition, realSchema!.definitions![name], [name]);
    }

    expect(found).toEqual(CONNECTION_FIELDS);
  });
});
