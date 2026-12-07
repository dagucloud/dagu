// Copyright (C) 2026 Yota Hamada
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
  onDismiss = vi.fn()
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
        <GettingStartedChecklist steps={steps} onDismiss={onDismiss} />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
  return { onDismiss };
}

function stepItem(title: string): HTMLElement {
  return screen.getByText(title).closest('li')!;
}

describe('GettingStartedChecklist', () => {
  it('links the account step to the workspace connections', () => {
    renderChecklist([{ id: 'account', done: false, workspace: 'ops' }]);

    expect(
      within(stepItem('Connect an account')).getByRole('link', {
        name: 'Open Connections',
      })
    ).toHaveAttribute('href', '/connections?workspace=ops');
  });

  it('offers an action for each step left', () => {
    renderChecklist();

    const checklist = screen.getByRole('region', { name: 'Getting started' });
    expect(checklist).toHaveTextContent('0 of 5 done');
    expect(within(checklist).getAllByRole('listitem')).toHaveLength(5);
    expect(
      within(stepItem('Run a workflow')).getByRole('link', {
        name: 'Open the sample',
      })
    ).toHaveAttribute('href', '/dags/example-06-retry-on-failure');
    expect(
      within(stepItem('Create your own workflow')).getByRole('button', {
        name: 'Create new DAG',
      })
    ).toBeVisible();
    expect(
      within(stepItem('Put a workflow on a schedule')).getByRole('link', {
        name: 'Scheduling guide',
      })
    ).toHaveAttribute(
      'href',
      'https://docs.dagu.sh/writing-workflows/scheduling'
    );
    const alertItem = stepItem('Get alerted when something fails');
    // Each action says what it gives, so the two are told apart.
    expect(alertItem).toHaveTextContent(
      'Dagu Cloud: alerts you when a workflow fails or this server goes down.'
    );
    expect(alertItem).toHaveTextContent(
      'Notification channel: this server sends failures to Slack'
    );
    const alert = within(alertItem);
    expect(
      alert.getByRole('link', { name: 'Connect to Dagu Cloud' })
    ).toHaveAttribute('href', '/settings#monitoring');
    expect(
      alert.getByRole('link', { name: 'Add a notification channel' })
    ).toHaveAttribute('href', '/notification-channels');
    const ai = within(stepItem('Connect an MCP client'));
    expect(
      ai.getByRole('link', { name: 'Remote MCP through Dagu Cloud' })
    ).toHaveAttribute('href', '/settings#remote-access');
    expect(
      ai.getByRole('link', { name: 'Local MCP with an API key' })
    ).toHaveAttribute('href', '/api-keys');
  });

  it('points at the Workflows page without the sample', () => {
    renderChecklist([{ id: 'run', done: false }]);

    expect(
      screen.getByRole('link', { name: 'Open Workflows' })
    ).toHaveAttribute('href', '/dags');
  });

  it('shrinks a done step to its title', () => {
    renderChecklist([
      { id: 'run', done: true, exampleFile: 'example-06-retry-on-failure' },
      { id: 'create', done: false },
    ]);

    expect(screen.getByText('1 of 2 done')).toBeVisible();
    const done = stepItem('Run a workflow');
    expect(done).toHaveTextContent('Run a workflow (Done)');
    expect(within(done).queryByRole('link')).not.toBeInTheDocument();
  });

  it('offers only the alert actions the user may take', () => {
    renderChecklist([
      { id: 'alert', done: false, canConnect: false, canAddChannel: true },
    ]);

    expect(
      screen.queryByRole('link', { name: 'Connect to Dagu Cloud' })
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole('link', { name: 'Add a notification channel' })
    ).toBeVisible();
    expect(stepItem('Get alerted when something fails')).not.toHaveTextContent(
      'Dagu Cloud:'
    );
  });

  it('dismisses', () => {
    const { onDismiss } = renderChecklist();

    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));

    expect(onDismiss).toHaveBeenCalledOnce();
  });
});
