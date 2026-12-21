// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { parse } from 'yaml';
import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type { DagEditOp, EditorConnections } from '../../contracts';
import { parseDagDoc, parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
import { ParametersSection } from '../sections/Parameters';
import { ping, ready, readyOf, tracker } from './mcpFixtures';
import { realSchema } from './realSchema';

// The built-in CLIs are those of the test fixture.
vi.mock('@/hooks/useCliProviders', async () => {
  const { CLI_PROVIDERS } = await import('@/test/cliProviders');
  return { useCliProviders: () => CLI_PROVIDERS };
});
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

// The Model section of a step reads its model choices, which these tests
// leave unread.
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: () => ({ data: undefined, error: undefined, mutate: vi.fn() }),
}));

function mcpConnection(
  name: string,
  extra: Partial<Parameters<typeof connectionHint>[0]> = {}
) {
  return connectionHint({
    name,
    provider: ConnectionProviderName.mcp,
    grant: ConnectionGrant.static,
    status: ConnectionStatus.connected,
    tools: { state: 'unread' },
    ...extra,
  });
}

const docs = mcpConnection('docs');
const anthropic = connectionHint({
  name: 'anthropic-main',
  provider: ConnectionProviderName.model,
  grant: ConnectionGrant.api_key,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
});

/** The YAML of a DAG whose one step is action with the `with` block. */
function dagText(action: string, withBlock: Record<string, unknown>): string {
  const lines = Object.entries(withBlock).map(
    ([key, value]) => `      ${key}: ${JSON.stringify(value)}`
  );
  return [
    'steps:',
    '  - name: s',
    `    action: ${action}`,
    '    with:',
    ...lines,
    '',
  ].join('\n');
}

const chat = (servers?: unknown) =>
  dagText('chat.completion', {
    prompt: 'hi',
    ...(servers === undefined ? {} : { mcp_servers: servers }),
  });

/**
 * Renders the parameters of the first step of text as the editor does,
 * with connections: each edit goes through an edit session, and the step
 * is parsed back from the text.
 */
function setup(text: string, connections: EditorConnections) {
  const doc = { text, session: null as EditSession | null };
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    doc.session = session;
    const onEdit = useCallback((op: DagEditOp) => session.apply(op), [session]);
    return (
      <ParametersSection
        step={model.steps[0]!}
        readOnly={false}
        onEdit={onEdit}
        fieldIssues={{}}
        schema={realSchema!}
        customActions={[]}
        connections={connections}
        modelDefaults={model.modelDefaults}
        docText={shown}
        candidates={[]}
      />
    );
  }
  render(<Editor />, { wrapper: MemoryRouter });
  return {
    text: () => doc.text,
    undo: () => act(() => doc.session!.undo()),
    servers: () =>
      (
        parseDagDoc(doc.text).steps[0]?.value.with as
          | Record<string, unknown>
          | undefined
      )?.mcp_servers,
  };
}

const offerBox = (tool: string) => screen.getByRole('checkbox', { name: tool });
const unattendedSwitch = (tool: string) =>
  screen.getByRole('switch', { name: `Run without a person ${tool}` });
const addButton = () =>
  screen.queryByRole('button', { name: 'Add an MCP server' });

describe.skipIf(!realSchema)('MCP servers section', () => {
  it("adds a pick of the namespace's mcp connections", () => {
    const { servers } = setup(chat(), ready([tracker(), docs, anthropic]));

    fireEvent.click(addButton()!);
    const options = screen.getAllByRole('option');
    expect(options).toHaveLength(2);
    expect(options[0]).toHaveTextContent(/^tracker/);
    expect(options[1]).toHaveTextContent(/^docs/);
    fireEvent.click(options[1]!);

    expect(servers()).toEqual(['docs']);
  });

  it('shows the status of a connection and locks its tools until it is connected', () => {
    const stale = { ...tracker(), status: ConnectionStatus.needs_reconnect };
    setup(chat(['tracker']), ready([stale]));

    expect(screen.getByText('Needs reconnect')).toBeVisible();
    expect(offerBox('ping')).toBeDisabled();
    expect(unattendedSwitch('ping')).toBeDisabled();
  });

  it('asks for the catalog of a named connection', () => {
    const connections = ready([docs]);
    setup(chat(['docs']), connections);

    expect(readyOf(connections).readTools).toHaveBeenCalledWith('docs');
    expect(screen.getByText('Loading tools…')).toBeVisible();
  });

  it("writes the allow-list from the catalog's tools", () => {
    const { servers } = setup(chat(['tracker']), ready([tracker()]));

    const boxes = ['create_issue', 'list_issues', 'ping'].map(offerBox);
    expect(boxes.map((box) => box.getAttribute('aria-checked'))).toEqual([
      'true',
      'true',
      'true',
    ]);
    fireEvent.click(offerBox('ping'));

    expect(servers()).toEqual([
      { connection: 'tracker', tools: ['create_issue', 'list_issues'] },
    ]);
  });

  it('leaves an empty allow-list when the last tool goes', () => {
    const { servers } = setup(
      chat([{ connection: 'tracker', tools: ['ping'] }]),
      ready([tracker()])
    );

    fireEvent.click(offerBox('ping'));

    expect(servers()).toEqual([{ connection: 'tracker', tools: [] }]);
  });

  // The Go loader reads a plain 0b10 or 0x10 as a number, and refuses a
  // tool name with a reference.
  it('writes names that the server reads as strings', () => {
    const odd = mcpConnection('0b10', {
      tools: {
        state: 'ready',
        servers: [
          {
            server: '',
            tools: [
              { ...ping, name: '0x10' },
              { ...ping, name: 'run_$TOOL' },
            ],
          },
        ],
      },
    });
    const { text } = setup(chat(), ready([odd]));

    fireEvent.click(addButton()!);
    fireEvent.click(screen.getByRole('option'));
    expect(screen.queryByRole('checkbox', { name: 'run_$TOOL' })).toBeNull();
    fireEvent.click(unattendedSwitch('0x10'));

    expect(parse(text(), { version: '1.1' }).steps[0].with.mcp_servers).toEqual(
      [{ connection: '0b10', unattended: ['0x10'] }]
    );
  });

  it('writes unattended with the toggle of an offered tool', async () => {
    const { servers, undo } = setup(
      chat([{ connection: 'tracker', tools: ['create_issue', 'list_issues'] }]),
      ready([tracker()])
    );

    expect(unattendedSwitch('ping')).toBeDisabled();
    fireEvent.click(unattendedSwitch('create_issue'));
    const both = [
      {
        connection: 'tracker',
        tools: ['create_issue', 'list_issues'],
        unattended: ['create_issue'],
      },
    ];
    expect(servers()).toEqual(both);
    // Edits in one task make one undo step.
    await act(() => new Promise((done) => setTimeout(done, 0)));

    // A tool that the step stops offering stops running without a person,
    // in one edit, which one undo takes back.
    fireEvent.click(offerBox('create_issue'));
    expect(servers()).toEqual([
      { connection: 'tracker', tools: ['list_issues'] },
    ]);
    undo();
    expect(servers()).toEqual(both);
  });

  it('clears the permission of a tool that is not offered', () => {
    const { servers } = setup(
      chat([{ connection: 'tracker', tools: ['ping'], unattended: ['gone'] }]),
      ready([tracker()])
    );

    // The catalog lacks gone, so the step cannot start offering it.
    expect(offerBox('gone')).toBeDisabled();
    const gone = unattendedSwitch('gone');
    expect(gone).toBeEnabled();
    fireEvent.click(gone);

    expect(servers()).toEqual([{ connection: 'tracker', tools: ['ping'] }]);
  });

  it('removes a tool that the catalog lacks', () => {
    const { servers } = setup(
      chat([{ connection: 'tracker', tools: ['ping', 'gone'] }]),
      ready([tracker()])
    );

    expect(screen.getByText('Unknown tool')).toBeVisible();
    expect(unattendedSwitch('gone')).toBeDisabled();
    fireEvent.click(offerBox('gone'));

    expect(servers()).toEqual([{ connection: 'tracker', tools: ['ping'] }]);
  });

  it('keeps the comments and quotes of the items that stay', () => {
    const input = [
      'steps:',
      '  - name: s',
      '    action: chat.completion',
      '    with:',
      '      prompt: hi # greeting',
      '      mcp_servers:',
      '        - connection: tracker # the tracker',
      '          tools:',
      "            - 'create_issue' # files issues",
      '            - ping',
      '        - docs # static',
      '',
    ].join('\n');
    const { text } = setup(input, ready([tracker(), docs]));

    fireEvent.click(offerBox('ping'));
    expect(text()).toBe(input.replace('            - ping\n', ''));

    fireEvent.click(screen.getByRole('button', { name: 'Remove tracker' }));
    expect(text()).toBe(
      [
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      prompt: hi # greeting',
        '      mcp_servers:',
        '        - docs # static',
        '',
      ].join('\n')
    );
  });

  it.each([
    ['an alias', '      mcp_servers: *servers'],
    // A pick would override the list that the merge gives.
    ['a merge key', '      <<: *base'],
  ])(
    'leaves MCP servers that share YAML through %s to the YAML editor',
    (_, line) => {
      const input = [
        'x-servers: &servers [tracker]',
        'x-base: &base',
        '  mcp_servers: [{connection: tracker, tools: [ping]}]',
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      prompt: hi',
        line,
        '',
      ].join('\n');
      setup(input, ready([tracker()]));

      expect(
        screen.getByText(
          'These MCP servers share YAML through an anchor or alias. Edit them in YAML.'
        )
      ).toBeVisible();
      expect(screen.queryByRole('checkbox', { name: 'ping' })).toBeNull();
      expect(addButton()).toBeNull();
    }
  );

  // An inline entry can hold a credential in its url or headers.
  it('names an entry that the form leaves to the YAML by its place', () => {
    setup(
      chat([
        'tracker',
        { url: 'https://user:secret@mcp.example.com', name: 'inline' },
      ]),
      ready([tracker()])
    );

    expect(screen.getByText('Entry 2')).toBeVisible();
    expect(screen.queryByText(/secret/)).toBeNull();
  });

  // The loader trims the provider.
  it.each(['tooled', ' tooled '])(
    'offers a pick on an agent.run step of %j',
    (provider) => {
      setup(
        dagText('agent.run', { provider, prompt: 'hi' }),
        ready([tracker()])
      );

      expect(addButton()).toBeVisible();
    }
  );

  it.each([
    ['agent.run', 'paired', 'This agent CLI cannot use MCP servers.'],
    [
      'harness.run',
      'tooled',
      'harness.run steps cannot use MCP servers in this version of Dagu.',
    ],
  ])('says why a %s step of %s offers no pick', (action, provider, reason) => {
    setup(dagText(action, { provider, prompt: 'hi' }), ready([tracker()]));

    expect(screen.getByText(reason)).toBeVisible();
    expect(addButton()).toBeNull();
  });
});
