// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { BackfillStatus } from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { DAGBackfillChip } from '../DAGBackfillChip';
import { preloadStaticCatalogs } from '@/test/catalogs';

const post = vi.fn();
const showError = vi.fn();
const mutate = vi.fn();
vi.mock('@/hooks/api', () => ({
  useQuery: () => ({ data: undefined }),
  useClient: () => ({ POST: post }),
}));
vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError }),
}));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'ops',
}));
vi.mock('swr', async (importOriginal) => ({
  ...(await importOriginal<typeof import('swr')>()),
  useSWRConfig: () => ({ mutate }),
}));
const canExecute = vi.fn();
const refresh = vi.fn();
vi.mock('@/contexts/AuthContext', () => ({
  useCanExecuteForWorkspace: (workspace: string) => canExecute(workspace),
}));

preloadStaticCatalogs();

function renderChip(status: BackfillStatus, failed = 0) {
  return render(
    <MemoryRouter>
      <DAGBackfillChip
        workspace="ops"
        refresh={refresh}
        backfill={{ id: 'bf123456', status, slots: 28, done: 12, failed }}
      />
    </MemoryRouter>
  );
}

describe('DAGBackfillChip', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.clearAllMocks();
    canExecute.mockReturnValue(true);
  });

  it('links an open backfill with its progress', () => {
    renderChip(BackfillStatus.running, 1);

    expect(
      screen.getByRole('link', { name: 'Backfill 12/28, 1 failed' })
    ).toHaveAttribute('href', '/backfills/bf123456?remoteNode=local');
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
  });

  it('waits for confirmation before hiding the chip and refreshing', async () => {
    post.mockResolvedValueOnce({ response: { status: 204 } });
    renderChip(BackfillStatus.failed, 3);
    const button = screen.getByRole('button', { name: 'Dismiss' });
    fireEvent.click(button);
    expect(button).toBeDisabled();
    expect(post).toHaveBeenCalledWith('/backfills/{backfillId}/dismissal', {
      params: {
        path: { backfillId: 'bf123456' },
        query: { remoteNode: 'local' },
      },
    });
    await waitFor(() => expect(screen.queryByRole('link')).toBeNull());
    expect(refresh).toHaveBeenCalledOnce();
  });

  it('keeps the chip and shows an error when dismissal fails', async () => {
    post.mockResolvedValueOnce({ error: { message: 'still open' } });
    renderChip(BackfillStatus.failed, 3);
    const button = screen.getByRole('button', { name: 'Dismiss' });
    fireEvent.click(button);
    await waitFor(() => expect(button).toBeEnabled());
    expect(screen.getByRole('link')).toHaveTextContent(
      'Backfill failed: 3 slots'
    );
    expect(showError).toHaveBeenCalledWith('still open', expect.any(String));
    expect(refresh).not.toHaveBeenCalled();
  });

  it('omits Dismiss without execute permission in this workspace', () => {
    canExecute.mockReturnValue(false);
    renderChip(BackfillStatus.failed, 3);
    expect(canExecute).toHaveBeenCalledWith('ops');
    expect(screen.getByRole('link')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
  });

  it('tells the progress and the failure in French', () => {
    localStorage.setItem('user_preferences', JSON.stringify({ locale: 'fr' }));
    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter>
            <DAGBackfillChip
              backfill={{
                id: 'bf123456',
                status: BackfillStatus.running,
                slots: 28,
                done: 12,
                failed: 1,
              }}
            />
            <DAGBackfillChip
              backfill={{
                id: 'bf654321',
                status: BackfillStatus.failed,
                slots: 28,
                done: 28,
                failed: 1,
              }}
            />
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getAllByRole('link').map((link) => link.textContent)).toEqual(
      [
        'Rattrapage 12/28, 1 en échec',
        'Échec du rattrapage – créneaux en échec\u00a0: 1',
      ]
    );
  });
});
