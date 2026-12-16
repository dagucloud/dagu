// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  SyncAuthConfigType,
  SyncConfigResponseSource,
  type components,
} from '@/api/v1/schema';
import { SyncSettingsDialog } from '../SyncSettingsDialog';

type SyncConfig = components['schemas']['SyncConfigResponse'];

const client = vi.hoisted(() => ({ PUT: vi.fn() }));

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
}));

const STORED: SyncConfig = {
  enabled: true,
  repository: 'https://github.com/acme/dags.git',
  branch: 'main',
  path: 'weather',
  pushEnabled: true,
  auth: { type: SyncAuthConfigType.token, tokenSet: true },
  autoSync: { enabled: true, onStartup: false, interval: 600 },
  commit: { authorName: 'Ops', authorEmail: 'ops@example.com' },
  inventoryPath: '',
  source: SyncConfigResponseSource.settings,
};

function renderDialog(config: SyncConfig = STORED) {
  const onSaved = vi.fn();
  const onClose = vi.fn();
  render(
    <SyncSettingsDialog
      open
      config={config}
      configError={undefined}
      onRetry={vi.fn()}
      remoteNode="local"
      projectName="Weather"
      onClose={onClose}
      onSaved={onSaved}
    />
  );
  return { onSaved, onClose };
}

function sentBody() {
  return client.PUT.mock.calls[0]![1].body;
}

beforeEach(() => {
  vi.clearAllMocks();
  client.PUT.mockResolvedValue({ data: STORED });
});

describe('SyncSettingsDialog', () => {
  it('keeps a stored token unless a new one is entered', async () => {
    const user = userEvent.setup();
    const { onSaved } = renderDialog();

    expect(screen.getByLabelText('Repository')).toHaveValue(STORED.repository);
    expect(screen.getByLabelText('Token')).toHaveValue('');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(STORED));
    expect(sentBody()).toMatchObject({
      enabled: true,
      repository: STORED.repository,
      branch: 'main',
      path: 'weather',
      autoSync: { enabled: true, onStartup: false, interval: 600 },
      commit: { authorName: 'Ops', authorEmail: 'ops@example.com' },
    });
    expect(sentBody().auth).toEqual({ type: 'token' });

    client.PUT.mockClear();
    await user.type(screen.getByLabelText('Token'), 'ghp_new');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(client.PUT).toHaveBeenCalled());
    expect(sentBody().auth).toEqual({ type: 'token', token: 'ghp_new' });
  });

  // A removed token leaves an enabled sync with no credential, so the save
  // waits until the admin enters one or turns the sync off.
  it('removes a stored token only when the sync can do without it', async () => {
    const user = userEvent.setup();
    renderDialog();

    await user.click(
      screen.getByRole('button', { name: 'Remove the stored Token' })
    );
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(screen.getByText('Enter a token to sync.')).toBeVisible();
    expect(screen.getByLabelText('Token')).toHaveFocus();
    expect(client.PUT).not.toHaveBeenCalled();

    await user.click(
      screen.getByRole('switch', { name: 'Sync with a Git repository' })
    );
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(client.PUT).toHaveBeenCalled());
    expect(sentBody()).toMatchObject({
      enabled: false,
      auth: { type: 'token', token: '' },
    });
  });

  // Auto-sync with no interval pulls only when the server starts; a save of
  // another setting must not start pulls on a schedule.
  it('keeps a sync that pulls only at startup off a schedule', async () => {
    const user = userEvent.setup();
    const { onSaved } = renderDialog({
      ...STORED,
      autoSync: { enabled: true, onStartup: true, interval: 0 },
    });

    expect(
      screen.getByRole('switch', {
        name: 'Pull from the repository on a schedule',
      })
    ).not.toBeChecked();
    expect(
      screen.getByRole('switch', { name: 'Pull when the server starts' })
    ).toBeChecked();
    await user.clear(screen.getByLabelText('Commit author name'));
    await user.type(screen.getByLabelText('Commit author name'), 'Data');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(sentBody().autoSync).toEqual({
      enabled: false,
      onStartup: true,
      interval: 0,
    });
  });

  // A longer interval overflows the server's timer.
  it('refuses an interval longer than a year', async () => {
    const user = userEvent.setup();
    renderDialog();

    await user.clear(screen.getByLabelText('Interval in seconds'));
    await user.type(screen.getByLabelText('Interval in seconds'), '31536001');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      screen.getByText(
        'Enter a whole number of seconds from 1 to 31536000, which is one year.'
      )
    ).toBeVisible();
    expect(client.PUT).not.toHaveBeenCalled();
  });

  it("keeps the dialog open with the server's reason", async () => {
    client.PUT.mockResolvedValue({
      error: { message: 'path weather is already synced by project ops' },
    });
    const user = userEvent.setup();
    const { onSaved, onClose } = renderDialog();

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'path weather is already synced by project ops'
    );
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByLabelText('Repository')).toHaveValue(STORED.repository);
  });
});
