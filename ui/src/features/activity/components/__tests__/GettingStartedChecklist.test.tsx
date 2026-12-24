// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { WorkspaceKind } from '@/lib/workspace';
import type { GettingStartedStep } from '../../hooks/useGettingStarted';
import { GettingStartedChecklist } from '../GettingStartedChecklist';

vi.mock('@/contexts/AuthContext', () => ({ useCanWrite: () => true }));
vi.mock('@/hooks/api', () => ({ useClient: () => ({ POST: vi.fn() }) }));

const freshSteps: GettingStartedStep[] = [
  { id: 'run', done: false, exampleFile: 'example-06-retry-on-failure' },
  { id: 'create', done: false },
  { id: 'schedule', done: false },
  { id: 'alert', done: false, canConnect: true, canAddChannel: true },
  { id: 'ai', done: false, canUseCloud: true, canCreateKey: true },
];

function renderChecklist(
  steps: GettingStartedStep[] = freshSteps,
  onDismiss = vi.fn(),
  onConnectAgent = vi.fn()
) {
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={
          {
            selectedRemoteNode: 'local',
            workspaceSelection: { kind: WorkspaceKind.all },
          } as never
        }
      >
        <GettingStartedChecklist
          steps={steps}
          onDismiss={onDismiss}
          onConnectAgent={onConnectAgent}
        />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
  return { onDismiss, onConnectAgent };
}

// An option card as shown: name, price, what it does, action, and the page
// its link opens, or null for a button.
type ShownOption = [
  name: string,
  price: string,
  detail: string,
  action: string,
  href: string | null,
];

// Picks a step in the list, and returns the panel that shows it.
function pick(title: string): HTMLElement {
  fireEvent.click(screen.getByRole('button', { name: title }));
  return screen.getByRole('region', { name: title });
}

describe('GettingStartedChecklist', () => {
  it('opens on the first step left', () => {
    renderChecklist([
      { id: 'run', done: true, exampleFile: 'example-06-retry-on-failure' },
      { id: 'create', done: false },
      { id: 'schedule', done: false },
    ]);

    const checklist = screen.getByRole('region', { name: 'Getting started' });
    expect(checklist).toHaveTextContent('1 of 3 done');
    expect(
      screen.getByRole('button', { name: 'Run a workflow (Done)' })
    ).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Create your own workflow' })
    ).toHaveAttribute('aria-current', 'step');
    expect(
      within(
        screen.getByRole('region', { name: 'Create your own workflow' })
      ).getByRole('button', { name: 'Create a workflow' })
    ).toBeVisible();
  });

  it('shows the action of the step picked', () => {
    renderChecklist();

    expect(
      within(pick('Run a workflow')).getByRole('link', {
        name: 'Open the sample',
      })
    ).toHaveAttribute('href', '/dags/example-06-retry-on-failure');
    const schedule = pick('Put a workflow on a schedule');
    expect(schedule).toHaveTextContent('schedule: "0 9 * * *"');
    expect(
      within(schedule).getByRole('link', { name: 'Scheduling guide' })
    ).toHaveAttribute(
      'href',
      'https://docs.dagu.sh/writing-workflows/scheduling'
    );
  });

  // Each option keeps what it does and what it costs beside its action, so
  // the two are told apart without reading line order. Dagu Cloud's option
  // comes first in every step.
  it.each<[string, ShownOption[]]>([
    [
      'Get alerted when something fails',
      [
        [
          'Dagu Cloud',
          'Free for up to 3 servers',
          'from outside',
          'Connect to Dagu Cloud',
          '/settings#monitoring',
        ],
        [
          'Notification channel',
          'Free',
          'This server posts failures',
          'Add channel',
          '/notification-channels',
        ],
      ],
    ],
    [
      'Connect an AI agent',
      [
        [
          'Remote MCP',
          'Paid plan or trial',
          'No open port or public IP',
          'Set up remote MCP',
          '/settings#remote-access',
        ],
        [
          'Local MCP',
          'Free',
          'with a key of their own',
          'Connect an agent',
          null,
        ],
      ],
    ],
  ])('offers the options of %s, Dagu Cloud first', (title, options) => {
    renderChecklist();

    const panel = pick(title);
    expect(
      within(panel)
        .getAllByRole('heading', { level: 4 })
        .map((heading) => heading.textContent)
    ).toEqual(options.map(([name]) => name));
    for (const [name, price, detail, action, href] of options) {
      const option = within(panel).getByRole('group', { name });
      expect(option).toHaveTextContent(price);
      expect(option).toHaveTextContent(detail);
      if (href === null) {
        expect(
          within(option).getByRole('button', { name: action })
        ).toBeVisible();
      } else {
        expect(
          within(option).getByRole('link', { name: action })
        ).toHaveAttribute('href', href);
      }
    }
  });

  // The caller keeps the dialog, which outlives the checklist once the
  // key it makes completes the last step.
  it('asks to connect an agent', () => {
    const { onConnectAgent } = renderChecklist();

    fireEvent.click(
      within(pick('Connect an AI agent')).getByRole('button', {
        name: 'Connect an agent',
      })
    );

    expect(onConnectAgent).toHaveBeenCalledWith(true);
  });

  it('offers only the options the user may take', () => {
    renderChecklist([
      { id: 'alert', done: false, canConnect: false, canAddChannel: true },
    ]);

    const panel = screen.getByRole('region', {
      name: 'Get alerted when something fails',
    });
    expect(
      within(panel).queryByRole('group', { name: 'Dagu Cloud' })
    ).not.toBeInTheDocument();
    expect(
      within(panel).getByRole('group', { name: 'Notification channel' })
    ).toBeVisible();
  });

  it('links the account step to the workspace connections', () => {
    renderChecklist([{ id: 'account', done: false, workspace: 'ops' }]);

    expect(
      screen.getByRole('link', { name: 'Open Connections' })
    ).toHaveAttribute('href', '/connections?workspace=ops');
  });

  it('links the git sync step to its page', () => {
    renderChecklist([{ id: 'git', done: false }]);

    expect(
      screen.getByRole('link', { name: 'Set up Git sync' })
    ).toHaveAttribute('href', '/git-sync');
  });

  it('points at the Workflows page without the sample', () => {
    renderChecklist([{ id: 'run', done: false }]);

    expect(
      screen.getByRole('link', { name: 'Open Workflows' })
    ).toHaveAttribute('href', '/dags');
  });

  it('dismisses', () => {
    const { onDismiss } = renderChecklist();

    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));

    expect(onDismiss).toHaveBeenCalledOnce();
  });
});
