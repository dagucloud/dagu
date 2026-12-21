// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { ConnectionGrant } from '@/api/v1/schema';
import type { ConnectionTool } from '@/features/dags/components/dag-editor/connectionSchema';
import type { EditorConnections } from '../../contracts';
import {
  github,
  openTools,
  ready,
  readyOf,
  renderMcpCall,
  rowTexts,
  serverTrigger,
  toolTrigger,
  tracker,
  work,
} from './mcpFixtures';

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

// A tool that two services of one connection list.
const search: ConnectionTool = {
  name: 'search',
  inputSchema: { type: 'object', properties: { q: { type: 'string' } } },
};

describe('McpToolField', () => {
  it('lists the tools of the connection, with what they do', () => {
    renderMcpCall({ connection: 'tracker' });

    expect(rowTexts(openTools())).toEqual([
      'create_issueDestructiveCreate an issue in a namespace.',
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
    expect(readyOf(connections).refresh).toHaveBeenCalledTimes(1);
  });

  // Each failed server gives its error in one announcement, with one way to
  // list them all again.
  it('announces the servers that failed to list', () => {
    const failed = (server: string) => ({ server, tools: [], error: 'off' });
    renderMcpCall(
      { connection: 'work' },
      {
        connections: ready([
          work({
            state: 'ready',
            servers: [
              { server: 'gmail', tools: [search] },
              failed('drive'),
              failed('sheets'),
            ],
          }),
        ]),
      }
    );

    expect(screen.getByRole('alert')).toHaveTextContent(
      "Couldn't list the tools of drive: offCouldn't list the tools of sheets: off"
    );
    expect(screen.getAllByRole('button', { name: 'Try again' })).toHaveLength(
      1
    );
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
      ready([{ ...tracker(), grant: ConnectionGrant.static }]),
    ],
    // The call goes to the url, whose tools the list does not hold.
    [
      'a url',
      { connection: 'work', url: 'https://mcp.example.com/mcp' },
      ready([work()]),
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

  // The button stays under the focus while the list is read again, and
  // hands the focus to the picker once the tools are listed.
  it('lists the tools again after their listing failed', () => {
    const connections = ready([tracker({ state: 'failed' })]);
    const view = renderMcpCall({ connection: 'tracker' }, { connections });

    expect(screen.getByRole('alert')).toHaveTextContent(
      "Couldn't list the tools of this connection."
    );
    const retry = screen.getByRole('button', { name: 'Try again' });
    act(() => retry.focus());
    fireEvent.click(retry);
    expect(readyOf(connections).refresh).toHaveBeenCalledTimes(1);

    view.setConnections(ready([tracker({ state: 'failed', retrying: true })]));
    expect(screen.getByRole('button', { name: 'Retrying...' })).toHaveFocus();

    view.setConnections(ready([tracker()]));
    expect(toolTrigger()).toHaveFocus();
  });

  // A tool that the text names through a quoted key or an alias is not in
  // the names that the editor scans: the field asks for its tools.
  it('asks for the tools of the connection that it shows', () => {
    const connections = ready([tracker({ state: 'unread' })]);
    renderMcpCall({ connection: 'tracker' }, { connections });

    expect(readyOf(connections).readTools).toHaveBeenCalledWith('tracker');
  });

  // A reference resolves when the step runs, so no list holds it.
  it('shows a tool that is a reference as text', () => {
    renderMcpCall({ connection: 'tracker', tool: '${params.tool}' });

    expect(screen.getByRole('textbox', { name: 'tool' })).toHaveValue(
      '${params.tool}'
    );
    expect(screen.queryByText('Unknown tool')).toBeNull();
  });

  // Without a server the call names a tool that one server alone lists.
  it('says that several servers list the tool', () => {
    const { onChange } = renderMcpCall(
      { connection: 'work', tool: 'search' },
      {
        connections: ready([
          work({
            state: 'ready',
            servers: [
              { server: 'gmail', tools: [search] },
              { server: 'calendar', tools: [search] },
            ],
          }),
        ]),
      }
    );

    expect(
      screen.getByText('Several servers list search. Choose a server.')
    ).toBeInTheDocument();
    expect(toolTrigger()).not.toHaveTextContent('Unknown tool');
    // The inputs of neither tool are taken for the call.
    expect(screen.queryByRole('button', { name: 'Fields' })).toBeNull();

    const rows = within(openTools()).getAllByRole('option');
    expect(rows.map((row) => row.textContent)).toEqual([
      'searchgmail',
      'searchcalendar',
    ]);
    fireEvent.click(rows[1]!);
    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'work',
      server: 'calendar',
      tool: 'search',
    });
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
    act(() => input.focus());

    view.setConnections(ready([tracker()]));
    expect(screen.getByRole('textbox', { name: 'tool' })).toBe(input);

    act(() => input.blur());
    expect(screen.queryByRole('textbox', { name: 'tool' })).toBeNull();
    expect(toolTrigger()).toHaveTextContent('Unknown tool');
  });
});
