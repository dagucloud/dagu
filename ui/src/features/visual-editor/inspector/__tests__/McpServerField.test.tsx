// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import {
  renderMcpCall,
  rowTexts,
  serverTrigger,
  toolTrigger,
} from './mcpFixtures';

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

const FIELD_IDS = ['url', 'connection', 'server', 'tool', 'arguments'].map(
  (name) => `#root_${name}`
);

/** The fields of the form, in the order that it shows them. */
function fieldOrder(): string[] {
  return Array.from(document.querySelectorAll(FIELD_IDS.join(', '))).map(
    (element) => element.id
  );
}

const serverLabel = () => screen.getByText('server').parentElement;

describe('McpServerField', () => {
  it('lists the servers of the connection', () => {
    const { onChange } = renderMcpCall({ connection: 'work' });
    fireEvent.click(serverTrigger());

    expect(rowTexts(screen.getByRole('listbox', { name: 'Servers' }))).toEqual([
      'gmail',
      'calendar',
      'driveTools not listed',
    ]);
    fireEvent.click(screen.getByRole('option', { name: 'gmail' }));
    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'work',
      server: 'gmail',
    });
  });

  it('clears the server', () => {
    const { onChange } = renderMcpCall({ connection: 'work', server: 'gmail' });
    fireEvent.click(screen.getByRole('button', { name: 'Clear the server' }));

    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'work' });
    expect(serverTrigger()).toHaveTextContent('Choose a server');
  });

  it('keeps a server that the connection lacks, marked', () => {
    renderMcpCall({ connection: 'work', server: 'sheets' });

    expect(serverTrigger()).toHaveTextContent('sheetsUnknown server');
  });

  // A connection with services runs a call on the server that it names,
  // unless the call names a url.
  it('marks the server that the connection needs', () => {
    renderMcpCall({ connection: 'work', tool: 'list_events' });

    expect(serverLabel()).toHaveTextContent(/^server \*$/);
    expect(
      screen.getByText('This connection needs a server.')
    ).toBeInTheDocument();
  });

  it('needs no server for a call with a url', () => {
    renderMcpCall({
      connection: 'work',
      url: 'https://gmail.example.com/mcp',
      tool: 'list_events',
    });

    expect(serverLabel()).toHaveTextContent(/^server$/);
    expect(screen.queryByText('This connection needs a server.')).toBeNull();
  });

  // An mcp connection calls its one MCP server, which takes no server.
  it('leaves out the server of an mcp connection', () => {
    renderMcpCall({ connection: 'tracker' });

    expect(screen.queryByRole('button', { name: /^server/ })).toBeNull();
    expect(screen.queryByText('server')).toBeNull();
  });

  // The field goes with the server: the focus moves on to the tool.
  it('shows a server that an mcp connection does not use, to clear it', () => {
    const { onChange } = renderMcpCall({
      connection: 'tracker',
      server: 'gmail',
    });

    expect(serverTrigger()).toHaveTextContent(
      'gmailNot used by this connection'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Clear the server' }));
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'tracker' });
    expect(screen.queryByRole('button', { name: /^server/ })).toBeNull();
    expect(toolTrigger()).toHaveFocus();
  });

  it('takes text without a list of tools', () => {
    const { onChange } = renderMcpCall(
      { connection: 'work', server: 'gmail' },
      { connections: { state: 'unavailable' } }
    );
    const input = screen.getByRole('textbox', { name: 'server' });
    fireEvent.change(input, { target: { value: '' } });

    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'work' });
  });

  // The fields follow the connection in the order they are chosen.
  it('puts the server, the tool, and the arguments after the connection', () => {
    renderMcpCall({ connection: 'work', arguments: '${params.args}' });

    expect(fieldOrder()).toEqual([
      'root_url',
      'root_connection',
      'root_server',
      'root_tool',
      'root_arguments',
    ]);
  });
});
