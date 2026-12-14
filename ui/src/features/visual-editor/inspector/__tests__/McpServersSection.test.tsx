// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type { DagEditOp, EditorConnections } from '../../contracts';
import { parseDagDoc, parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession } from '../../useEditSession';
import { ParametersSection } from '../sections/Parameters';
import { ready, readyOf, tracker } from './mcpFixtures';
import { realSchema } from './realSchema';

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

const docs = connectionHint({
  name: 'docs',
  provider: ConnectionProviderName.mcp,
  grant: ConnectionGrant.static,
  status: ConnectionStatus.connected,
  tools: { state: 'unread' },
});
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

/**
 * Renders the parameters of the first step of text as the editor does,
 * with connections: each edit goes through an edit session, and the step
 * is parsed back from the text.
 */
function setup(text: string, connections: EditorConnections) {
  const doc = { text };
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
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
        candidates={[]}
      />
    );
  }
  render(<Editor />, { wrapper: MemoryRouter });
  return {
    servers: () =>
      (
        parseDagDoc(doc.text).steps[0]?.value.with as
          | Record<string, unknown>
          | undefined
      )?.mcp_servers,
  };
}

const chat = (servers?: unknown) =>
  dagText('chat.completion', {
    prompt: 'hi',
    ...(servers === undefined ? {} : { mcp_servers: servers }),
  });

const unattendedSwitch = (tool: string) =>
  screen.getByRole('switch', { name: `Run without a person ${tool}` });

describe.skipIf(!realSchema)('MCP servers section', () => {
  it("adds a pick of the project's mcp connections", () => {
    const { servers } = setup(chat(), ready([tracker(), docs, anthropic]));

    fireEvent.click(screen.getByRole('button', { name: 'Add an MCP server' }));
    const options = screen.getAllByRole('option');
    expect(options.map((option) => option.textContent)).toEqual([
      'tracker',
      'docs',
    ]);
    fireEvent.click(options[1]!);

    expect(servers()).toEqual(['docs']);
  });

  it('asks for the catalog of a named connection', () => {
    const connections = ready([docs]);
    setup(chat(['docs']), connections);

    expect(readyOf(connections).readTools).toHaveBeenCalledWith('docs');
    expect(screen.getByText('Loading tools…')).toBeVisible();
  });

  it("writes the allow-list from the catalog's tools", () => {
    const { servers } = setup(chat(['tracker']), ready([tracker()]));

    const boxes = screen.getAllByRole('checkbox');
    expect(boxes.map((box) => box.getAttribute('aria-checked'))).toEqual([
      'true',
      'true',
      'true',
    ]);
    fireEvent.click(screen.getByRole('checkbox', { name: 'ping' }));

    expect(servers()).toEqual([
      { connection: 'tracker', tools: ['create_issue', 'list_issues'] },
    ]);
  });

  it('writes unattended with the toggle of an offered tool', () => {
    const { servers } = setup(
      chat([{ connection: 'tracker', tools: ['create_issue', 'list_issues'] }]),
      ready([tracker()])
    );

    expect(unattendedSwitch('ping')).toBeDisabled();
    fireEvent.click(unattendedSwitch('create_issue'));
    expect(servers()).toEqual([
      {
        connection: 'tracker',
        tools: ['create_issue', 'list_issues'],
        unattended: ['create_issue'],
      },
    ]);

    // A tool that the step stops offering stops running without a person.
    fireEvent.click(screen.getByRole('checkbox', { name: 'create_issue' }));
    expect(servers()).toEqual([
      { connection: 'tracker', tools: ['list_issues'] },
    ]);
  });

  it('removes a tool that the catalog lacks', () => {
    const { servers } = setup(
      chat([{ connection: 'tracker', tools: ['ping', 'gone'] }]),
      ready([tracker()])
    );

    expect(screen.getByText('Unknown tool')).toBeVisible();
    fireEvent.click(screen.getByRole('checkbox', { name: 'gone' }));

    expect(servers()).toEqual([{ connection: 'tracker', tools: ['ping'] }]);
  });

  it.each(['agent.run', 'harness.run'])(
    'says why a %s step offers no pick',
    (action) => {
      setup(
        dagText(action, { provider: 'claude', prompt: 'hi' }),
        ready([tracker()])
      );

      expect(
        screen.getByText(
          `${action} steps cannot use MCP servers in this version of Dagu.`
        )
      ).toBeVisible();
      expect(
        screen.queryByRole('button', { name: 'Add an MCP server' })
      ).toBeNull();
    }
  );
});
