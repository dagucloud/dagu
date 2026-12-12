// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen, within } from '@testing-library/react';
import { vi } from 'vitest';
import { ConnectionProviderName, ConnectionStatus } from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type {
  ConnectionTool,
  EditorConnectionTools,
} from '@/features/dags/components/dag-editor/connectionSchema';
import type {
  EditorConnectionHint,
  EditorConnections,
  JSONSchema,
} from '../../contracts';
import { buildUiSchema } from '../widgets';
import { renderInspectorForm } from './formHarness';

export const PATTERN = '^[a-z0-9][a-z0-9-]{0,62}$';

/** The with block of an mcp.call, as the form gets it. */
export const mcpCallSchema: JSONSchema = {
  type: 'object',
  required: ['tool'],
  properties: {
    url: { type: 'string' },
    tool: { type: 'string', description: 'Name of the MCP tool to call.' },
    connection: { type: 'string', pattern: PATTERN },
    server: { type: 'string', description: "The connection's service." },
    arguments: {
      oneOf: [{ type: 'object' }, { type: 'string' }],
      description: 'JSON arguments passed to the tool.',
    },
  },
};

export const createIssue: ConnectionTool = {
  name: 'create_issue',
  description: 'Create an issue in a project.',
  annotations: { destructiveHint: true },
  inputSchema: {
    $schema: 'https://json-schema.org/draft/2020-12/schema',
    type: 'object',
    required: ['title', 'priority'],
    properties: {
      title: { type: 'string', description: 'The title of the issue.' },
      priority: { type: 'string', enum: ['low', 'high'] },
      estimate: { type: 'integer', description: 'Points.' },
      urgent: { type: 'boolean' },
      labels: { type: 'array', items: { type: 'string' } },
      owner: { $ref: '#/$defs/Owner' },
      due: { anyOf: [{ type: 'string' }, { type: 'null' }] },
      filter: { oneOf: [{ type: 'string' }, { type: 'object' }] },
    },
    $defs: {
      Owner: {
        type: 'object',
        description: 'Who owns the issue.',
        properties: { team: { type: 'string' } },
      },
    },
  },
};

export const listIssues: ConnectionTool = {
  name: 'list_issues',
  description: 'List the open issues.',
  annotations: { readOnlyHint: true },
  inputSchema: {
    type: 'object',
    properties: {
      title: { type: 'string', description: 'Words of the title.' },
      limit: { type: 'integer' },
    },
  },
};

export const ping: ConnectionTool = {
  name: 'ping',
  inputSchema: { type: 'object' },
};

/** An mcp connection: one MCP server, which takes no `server`. */
export function tracker(
  tools: EditorConnectionTools = {
    state: 'ready',
    servers: [{ server: '', tools: [createIssue, listIssues, ping] }],
  }
): EditorConnectionHint {
  return connectionHint({
    name: 'tracker',
    provider: ConnectionProviderName.mcp,
    status: ConnectionStatus.connected,
    resource: 'https://mcp.example.com/mcp',
    tools,
  });
}

/** A google connection: a server for each of its services. */
export function work(
  tools: EditorConnectionTools = {
    state: 'ready',
    servers: [
      {
        server: 'gmail',
        tools: [
          {
            name: 'search_threads',
            description: 'Search the threads of the mailbox.',
            annotations: { readOnlyHint: true },
            inputSchema: {
              type: 'object',
              properties: { query: { type: 'string' } },
            },
          },
        ],
      },
      {
        server: 'calendar',
        tools: [
          {
            name: 'list_events',
            description: 'List the events of a calendar.',
            inputSchema: {
              type: 'object',
              properties: {
                query: { type: 'string' },
                days: { type: 'integer' },
              },
            },
          },
        ],
      },
      { server: 'drive', tools: [], error: 'Drive API is not enabled.' },
    ],
  }
): EditorConnectionHint {
  return connectionHint({
    name: 'work',
    provider: ConnectionProviderName.google,
    status: ConnectionStatus.connected,
    tools,
  });
}

/** An OAuth2 connection without MCP servers. */
export const github: EditorConnectionHint = connectionHint({
  name: 'github',
  provider: ConnectionProviderName.oauth2,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
});

export function ready(list: EditorConnectionHint[]): EditorConnections {
  return {
    state: 'ready',
    workspace: 'ops',
    list,
    refresh: vi.fn(async () => undefined),
    readTools: vi.fn(),
  };
}

/** Renders the mcp.call form with connections. */
export function renderMcpCall(
  formData: Record<string, unknown>,
  options: {
    connections?: EditorConnections;
    disabled?: boolean;
    strict?: boolean;
  } = {}
) {
  return renderInspectorForm(mcpCallSchema, formData, {
    uiSchema: buildUiSchema(mcpCallSchema, PATTERN),
    connections: options.connections ?? ready([tracker(), work(), github]),
    disabled: options.disabled,
    strict: options.strict,
  });
}

export const toolTrigger = () => screen.getByRole('button', { name: /^tool/ });
export const serverTrigger = () =>
  screen.getByRole('button', { name: /^server/ });

/** Opens the tool list and returns it. */
export function openTools() {
  fireEvent.click(toolTrigger());
  return screen.getByRole('listbox', { name: 'Tools' });
}

export function rowTexts(listbox: HTMLElement): string[] {
  return within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
}

/** The connections of a ready list, to check what the fields ask of it. */
export function readyOf(connections: EditorConnections) {
  if (connections.state !== 'ready') throw new Error('not ready');
  return connections;
}
