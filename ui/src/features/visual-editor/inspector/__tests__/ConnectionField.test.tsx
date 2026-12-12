// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConnectionProviderName, ConnectionStatus } from '@/api/v1/schema';
import type {
  EditorConnectionHint,
  EditorConnections,
  JSONSchema,
} from '../../contracts';
import { buildUiSchema } from '../widgets';
import { renderInspectorForm } from './formHarness';

const PATTERN = '^[a-z0-9][a-z0-9-]{0,62}$';

// Whether the user manages the connections, as a manager does.
const access = vi.hoisted(() => ({ manages: true }));
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: access.manages }),
}));

beforeEach(() => {
  access.manages = true;
});

const connectionProperty: JSONSchema = {
  type: 'string',
  pattern: PATTERN,
  description: 'Name of the connection whose token the request carries.',
};

// The with blocks of an http.request and of an mcp.call, as the form gets
// them: the tool of an mcp.call tells the two apart.
const httpSchema: JSONSchema = {
  type: 'object',
  properties: { url: { type: 'string' }, connection: connectionProperty },
};
const mcpSchema: JSONSchema = {
  type: 'object',
  properties: { tool: { type: 'string' }, connection: connectionProperty },
};

const github: EditorConnectionHint = {
  name: 'github',
  provider: ConnectionProviderName.oauth2,
  status: ConnectionStatus.connected,
  account: 'octocat',
  tools: { state: 'none' },
};
const drive: EditorConnectionHint = {
  name: 'drive',
  provider: ConnectionProviderName.google,
  status: ConnectionStatus.needs_reconnect,
  account: 'ops@example.com',
  tools: { state: 'unread' },
};
const tracker: EditorConnectionHint = {
  name: 'tracker',
  provider: ConnectionProviderName.mcp,
  status: ConnectionStatus.connected,
  tools: { state: 'unread' },
};
const claude: EditorConnectionHint = {
  name: 'claude',
  provider: ConnectionProviderName.model,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
};

function ready(list: EditorConnectionHint[]): EditorConnections {
  return {
    state: 'ready',
    workspace: 'ops',
    list,
    refresh: vi.fn(),
    readTools: vi.fn(),
  };
}

function renderField(
  formData: Record<string, unknown>,
  options: {
    schema?: JSONSchema;
    connections?: EditorConnections;
    disabled?: boolean;
    project?: string;
  } = {}
) {
  const schema = options.schema ?? httpSchema;
  return renderInspectorForm(schema, formData, {
    uiSchema: buildUiSchema(schema, PATTERN),
    connections: options.connections ?? ready([github, drive, tracker, claude]),
    disabled: options.disabled,
    project: options.project,
  });
}

function trigger() {
  return screen.getByRole('button', { name: /^connection/ });
}

function openList() {
  fireEvent.click(trigger());
  return screen.getByRole('listbox');
}

function optionNames(listbox: HTMLElement): string[] {
  return within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
}

describe('ConnectionField', () => {
  // An http.request sends the token to bound hosts: an mcp connection's
  // token is for its MCP server alone, and a model connection holds a key.
  it('lists the connections that the field can use', () => {
    renderField({});
    const listbox = openList();

    expect(optionNames(listbox)).toEqual([
      'githubOAuth2 · octocatConnected',
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
    ]);
  });

  it('lists the mcp connections in an mcp.call', () => {
    renderField({}, { schema: mcpSchema });

    expect(optionNames(openList())).toEqual([
      'githubOAuth2 · octocatConnected',
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
      'trackerMCP serverConnected',
    ]);
  });

  it('sets the picked connection', () => {
    const { onChange } = renderField({ url: 'https://api.github.com' });
    fireEvent.click(
      within(openList()).getByRole('option', { name: /^github/ })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({
      url: 'https://api.github.com',
      connection: 'github',
    });
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveTextContent('github');
    expect(trigger()).toHaveFocus();
  });

  it('finds a connection by its account', () => {
    renderField({});
    openList();
    fireEvent.change(
      screen.getByRole('combobox', { name: 'Search connections' }),
      { target: { value: 'OPS@' } }
    );

    expect(optionNames(screen.getByRole('listbox'))).toEqual([
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
    ]);
  });

  it('is used from the keyboard', () => {
    const { onChange } = renderField({ connection: 'github' });
    fireEvent.keyDown(trigger(), { key: 'ArrowDown' });
    const search = screen.getByRole('combobox', { name: 'Search connections' });
    expect(search).toHaveFocus();
    // The list opens on the current connection.
    expect(
      screen.getByRole('option', { name: /^github/, selected: true })
    ).toBeInTheDocument();

    fireEvent.keyDown(search, { key: 'ArrowDown' });
    fireEvent.keyDown(search, { key: 'Enter' });
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'drive' });

    fireEvent.keyDown(trigger(), { key: 'ArrowDown' });
    fireEvent.keyDown(
      screen.getByRole('combobox', { name: 'Search connections' }),
      { key: 'Escape' }
    );
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveFocus();
  });

  it('shows the status of a connection that needs a reconnect', () => {
    renderField({ connection: 'drive' });

    expect(trigger()).toHaveTextContent('Needs reconnect');
    expect(
      screen.getByRole('link', { name: 'Open the connection to fix it' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops');
  });

  // The link belongs to the picker: a press on it while the list is open
  // keeps the focus, so the list stays and the link does not move under the
  // click.
  it('keeps the fix link above the open list and its click', () => {
    renderField({ connection: 'drive' });
    openList();
    const link = screen.getByRole('link', {
      name: 'Open the connection to fix it',
    });
    const search = screen.getByRole('combobox', { name: 'Search connections' });

    expect(fireEvent.mouseDown(link)).toBe(false);
    expect(search).toHaveFocus();
    expect(
      link.compareDocumentPosition(search) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });

  // A new tab takes the project that the link names, not the one that
  // another tab selected last.
  it("links to the connection pages of the editor's project", () => {
    renderField({ connection: 'drive' }, { project: 'alpha' });
    expect(
      screen.getByRole('link', { name: 'Open the connection to fix it' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops&project=alpha');
  });

  it("links the empty list to the Connections page of the editor's project", () => {
    renderField(
      {},
      { connections: ready([tracker, claude]), project: 'alpha' }
    );
    openList();
    expect(
      screen.getByRole('link', { name: 'Open Connections' })
    ).toHaveAttribute('href', '/connections?workspace=ops&project=alpha');
  });

  // Connecting needs a manager: a developer reads the list but cannot fix
  // a connection or add one.
  it('offers no fix to a user who cannot manage connections', () => {
    access.manages = false;
    const view = renderField({ connection: 'drive' });
    expect(trigger()).toHaveTextContent('Needs reconnect');
    expect(
      screen.queryByRole('link', { name: 'Open the connection to fix it' })
    ).toBeNull();

    view.unmount();
    renderField({}, { connections: ready([tracker, claude]) });
    openList();
    expect(
      screen.getByText('No connection that this field can use yet.')
    ).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Open Connections' })).toBeNull();
  });

  it('cuts a long name short and shows it whole on hover', () => {
    const name = `${'very-long-name-'.repeat(4)}api`;
    renderField(
      { connection: name },
      { connections: ready([{ ...github, name }]) }
    );

    expect(within(trigger()).getByTitle(name)).toHaveTextContent(name);
  });

  it.each([
    ['a name that the list lacks', 'gone', 'Unknown connection'],
    ['a connection of another provider', 'tracker', 'Not for this field'],
  ])('keeps %s, marked', (_, name, mark) => {
    const { onChange } = renderField({ connection: name });

    expect(trigger()).toHaveTextContent(name);
    expect(trigger()).toHaveTextContent(mark);
    const listbox = openList();
    expect(optionNames(listbox)[0]).toContain(mark);
    // Picking the value as it is changes nothing.
    fireEvent.click(within(listbox).getAllByRole('option')[0]!);
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent(name);
  });

  it('takes a valid name that the list lacks', () => {
    const { onChange } = renderField({});
    openList();
    const search = screen.getByRole('combobox', { name: 'Search connections' });
    fireEvent.change(search, { target: { value: 'Not Valid' } });
    expect(screen.queryByRole('option')).toBeNull();
    expect(screen.getByText('No matching connections')).toBeInTheDocument();

    fireEvent.change(search, { target: { value: 'new-api' } });
    fireEvent.click(
      screen.getByRole('option', { name: 'Use the name new-api' })
    );
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'new-api' });
  });

  it('clears the value', () => {
    const { onChange } = renderField({ url: 'x', connection: 'github' });
    fireEvent.click(
      screen.getByRole('button', { name: 'Clear the connection' })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({ url: 'x' });
    expect(trigger()).toHaveTextContent('Choose a connection');
    expect(trigger()).toHaveFocus();
  });

  it('says when no connection fits and links to the Connections page', () => {
    renderField({}, { connections: ready([tracker, claude]) });
    openList();

    expect(
      screen.getByText(/No connection that this field can use yet\./)
    ).toBeInTheDocument();
    expect(
      screen.getByRole('link', { name: 'Open Connections' })
    ).toHaveAttribute('href', '/connections?workspace=ops');
  });

  it('shows the value of a read-only form', () => {
    renderField({ connection: 'github' }, { disabled: true });

    expect(trigger()).toBeDisabled();
    expect(trigger()).toHaveTextContent('github');
    expect(
      screen.queryByRole('button', { name: 'Clear the connection' })
    ).toBeNull();
  });

  // Without the list, the field takes any name as text, as before.
  it.each<EditorConnections>([
    { state: 'unavailable' },
    { state: 'failed', refresh: vi.fn() },
  ])('takes text while the list is $state', (connections) => {
    const { onChange } = renderField({ connection: 'github' }, { connections });
    const input = screen.getByRole('textbox', { name: 'connection' });
    expect(input).toHaveValue('github');

    fireEvent.change(input, { target: { value: 'other' } });
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'other' });
    fireEvent.change(input, { target: { value: '' } });
    expect(onChange.mock.lastCall?.[0]).toEqual({});
  });

  it('shows the text of a read-only form without the list', () => {
    renderField(
      { connection: 'github' },
      { connections: { state: 'unavailable' }, disabled: true }
    );

    expect(screen.getByRole('textbox', { name: 'connection' })).toBeDisabled();
  });

  // A loading list ends ready or failed: a text box in the meantime would
  // be replaced under the cursor.
  it('waits while the list loads', () => {
    const view = renderField(
      { connection: 'github' },
      { connections: { state: 'loading' } }
    );
    expect(trigger()).toBeDisabled();
    expect(trigger()).toHaveTextContent('github');
    expect(screen.queryByRole('textbox', { name: 'connection' })).toBeNull();

    view.setConnections(ready([github]));
    expect(trigger()).toBeEnabled();
    expect(trigger()).toHaveTextContent('Connected');
  });

  it('keeps the text box while it has the focus', () => {
    const view = renderField(
      { connection: 'git' },
      { connections: { state: 'failed', refresh: vi.fn() } }
    );
    const input = screen.getByRole('textbox', { name: 'connection' });
    fireEvent.focus(input);

    view.setConnections(ready([github]));
    expect(screen.getByRole('textbox', { name: 'connection' })).toBe(input);

    fireEvent.blur(input);
    expect(screen.queryByRole('textbox', { name: 'connection' })).toBeNull();
    expect(trigger()).toHaveTextContent('Unknown connection');
  });
});
