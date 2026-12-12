// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { EditorConnections } from '../../contracts';
import { github, ready, renderMcpCall, tracker, work } from './mcpFixtures';

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

const toolTrigger = () => screen.getByRole('button', { name: /^tool/ });
const serverTrigger = () => screen.getByRole('button', { name: /^server/ });

function openTools() {
  fireEvent.click(toolTrigger());
  return screen.getByRole('listbox', { name: 'Tools' });
}

function rowTexts(listbox: HTMLElement): string[] {
  return within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
}

const FIELD_IDS = ['url', 'connection', 'server', 'tool', 'arguments'].map(
  (name) => `#root_${name}`
);

/** The fields of the form, in the order that it shows them. */
function fieldOrder(): string[] {
  return Array.from(document.querySelectorAll(FIELD_IDS.join(', '))).map(
    (element) => element.id
  );
}

describe('McpToolField', () => {
  it('lists the tools of the connection, with what they do', () => {
    renderMcpCall({ connection: 'tracker' });

    expect(rowTexts(openTools())).toEqual([
      'create_issueDestructiveCreate an issue in a project.',
      'list_issuesRead onlyList the open issues.',
      'ping',
    ]);
  });

  it('sets the picked tool and shows what it does', () => {
    const { onChange } = renderMcpCall({ connection: 'tracker' });
    fireEvent.click(
      within(openTools()).getByRole('option', { name: /^list_issues/ })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'tracker',
      tool: 'list_issues',
    });
    expect(toolTrigger()).toHaveTextContent('list_issuesRead only');
    expect(toolTrigger()).toHaveFocus();
    expect(screen.getByText('List the open issues.')).toBeInTheDocument();
  });

  it('finds a tool by what it does', () => {
    renderMcpCall({ connection: 'tracker' });
    openTools();
    fireEvent.change(screen.getByRole('combobox', { name: 'Search tools' }), {
      target: { value: 'OPEN' },
    });

    expect(rowTexts(screen.getByRole('listbox'))).toEqual([
      'list_issuesRead onlyList the open issues.',
      'Use the name OPEN',
    ]);
  });

  it('is used from the keyboard', () => {
    const { onChange } = renderMcpCall({
      connection: 'tracker',
      tool: 'create_issue',
    });
    fireEvent.keyDown(toolTrigger(), { key: 'ArrowDown' });
    const search = screen.getByRole('combobox', { name: 'Search tools' });
    expect(search).toHaveFocus();
    // The list opens on the current tool.
    expect(
      screen.getByRole('option', { name: /^create_issue/, selected: true })
    ).toBeInTheDocument();

    fireEvent.keyDown(search, { key: 'ArrowDown' });
    fireEvent.keyDown(search, { key: 'Enter' });
    expect(onChange.mock.lastCall?.[0]).toMatchObject({ tool: 'list_issues' });
    expect(toolTrigger()).toHaveFocus();
  });

  it('keeps a tool that the connection does not list, marked', () => {
    const { onChange } = renderMcpCall({ connection: 'tracker', tool: 'gone' });

    expect(toolTrigger()).toHaveTextContent('goneUnknown tool');
    const listbox = openTools();
    expect(rowTexts(listbox)[0]).toBe('goneUnknown tool');
    // Picking the value as it is changes nothing.
    fireEvent.click(within(listbox).getAllByRole('option')[0]!);
    expect(onChange).not.toHaveBeenCalled();
    expect(toolTrigger()).toHaveTextContent('gone');
  });

  it('takes a tool name that the list lacks', () => {
    const { onChange } = renderMcpCall({ connection: 'tracker' });
    openTools();
    fireEvent.change(screen.getByRole('combobox', { name: 'Search tools' }), {
      target: { value: 'new_tool' },
    });
    fireEvent.click(
      screen.getByRole('option', { name: 'Use the name new_tool' })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'tracker',
      tool: 'new_tool',
    });
  });

  // A tool comes with its server: the list spans the servers while the
  // call names none, and the picked tool names its server.
  it('names the server of a tool picked before a server', () => {
    const { onChange } = renderMcpCall({ connection: 'work' });
    const listbox = openTools();
    expect(rowTexts(listbox)).toEqual([
      'search_threadsgmailRead onlySearch the threads of the mailbox.',
      'list_eventscalendarList the events of a calendar.',
    ]);

    fireEvent.click(
      within(listbox).getByRole('option', { name: /^list_events/ })
    );
    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'work',
      server: 'calendar',
      tool: 'list_events',
    });
    expect(serverTrigger()).toHaveTextContent('calendar');
  });

  it('lists the tools of the named server', () => {
    renderMcpCall({ connection: 'work', server: 'gmail' });

    expect(rowTexts(openTools())).toEqual([
      'search_threadsRead onlySearch the threads of the mailbox.',
    ]);
  });

  // A server that failed to list hides its tools: the field says why and
  // reads the list again on request, and does not call a tool unknown.
  it('tells why a server lists no tools and lists it again', () => {
    const connections = ready([work()]);
    renderMcpCall(
      { connection: 'work', server: 'drive', tool: 'search_files' },
      { connections }
    );

    expect(toolTrigger()).toHaveTextContent('search_files');
    expect(toolTrigger()).not.toHaveTextContent('Unknown tool');
    expect(
      screen.getByText(
        "Couldn't list the tools of drive: Drive API is not enabled."
      )
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      (connections as Extract<EditorConnections, { state: 'ready' }>).refresh
    ).toHaveBeenCalledTimes(1);
  });

  it('shows the value of a read-only form', () => {
    renderMcpCall(
      { connection: 'tracker', tool: 'create_issue' },
      { disabled: true }
    );

    expect(toolTrigger()).toBeDisabled();
    expect(toolTrigger()).toHaveTextContent('create_issue');
  });

  // Without a list of tools the field takes a name or a reference as text,
  // as it did before the picker.
  it.each<[string, Record<string, unknown>, EditorConnections]>([
    ['no connection', {}, ready([tracker()])],
    ['a connection that the list lacks', { connection: 'gone' }, ready([])],
    [
      'connections that are off',
      { connection: 'tracker' },
      { state: 'unavailable' },
    ],
    [
      'a list that failed',
      { connection: 'tracker' },
      { state: 'failed', refresh: vi.fn() },
    ],
    // The step check reports that mcp.call cannot use a static connection.
    [
      'a static connection',
      { connection: 'tracker' },
      ready([tracker({ state: 'unlisted' })]),
    ],
  ])('takes text with %s', (_, formData, connections) => {
    const { onChange } = renderMcpCall(
      { ...formData, tool: 'create_issue' },
      { connections }
    );
    const input = screen.getByRole('textbox', { name: 'tool' });
    expect(input).toHaveValue('create_issue');

    fireEvent.change(input, { target: { value: '${params.tool}' } });
    expect(onChange.mock.lastCall?.[0]).toMatchObject({
      tool: '${params.tool}',
    });
  });

  it('says that a connection without MCP servers lists no tools', () => {
    renderMcpCall(
      { connection: 'github', tool: 'x' },
      { connections: ready([github]) }
    );

    expect(screen.getByRole('textbox', { name: 'tool' })).toHaveValue('x');
    expect(
      screen.getByText('This connection has no MCP services.')
    ).toBeInTheDocument();
  });

  it('lists the tools again after their listing failed', () => {
    const connections = ready([tracker({ state: 'failed' })]);
    renderMcpCall({ connection: 'tracker' }, { connections });

    expect(
      screen.getByText("Couldn't list the tools of this connection.")
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(
      (connections as Extract<EditorConnections, { state: 'ready' }>).refresh
    ).toHaveBeenCalledTimes(1);
  });

  // A connection that a step names for the first time has its tools read:
  // the field waits for them.
  it.each(['unread', 'loading'] as const)(
    'waits while the tools are %s',
    (state) => {
      const view = renderMcpCall(
        { connection: 'tracker', tool: 'create_issue' },
        { connections: ready([tracker({ state })]) }
      );
      expect(toolTrigger()).toBeDisabled();
      expect(toolTrigger()).toHaveTextContent('create_issue');

      view.setConnections(ready([tracker()]));
      expect(toolTrigger()).toBeEnabled();
      expect(toolTrigger()).toHaveTextContent('create_issueDestructive');
    }
  );

  it('keeps the text box while it has the focus', () => {
    const view = renderMcpCall(
      { connection: 'tracker', tool: 'create' },
      { connections: ready([tracker({ state: 'failed' })]) }
    );
    const input = screen.getByRole('textbox', { name: 'tool' });
    fireEvent.focus(input);

    view.setConnections(ready([tracker()]));
    expect(screen.getByRole('textbox', { name: 'tool' })).toBe(input);

    fireEvent.blur(input);
    expect(screen.queryByRole('textbox', { name: 'tool' })).toBeNull();
    expect(toolTrigger()).toHaveTextContent('Unknown tool');
  });
});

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

  // An mcp connection calls its one MCP server, which takes no server.
  it('leaves out the server of an mcp connection', () => {
    renderMcpCall({ connection: 'tracker' });

    expect(screen.queryByRole('button', { name: /^server/ })).toBeNull();
    expect(screen.queryByText('server')).toBeNull();
  });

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
