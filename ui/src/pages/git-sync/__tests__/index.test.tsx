// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncItemKind, SyncStatus, SyncSummary } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  isAdmin: false,
  mutateConfig: vi.fn(),
  mutateStatus: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  showError: vi.fn(),
  showToast: vi.fn(),
  useQuery: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ GET: vi.fn(), POST: mocks.post, PUT: mocks.put }),
  useQuery: mocks.useQuery,
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWriteGitSync: () => true,
  useIsAdmin: () => mocks.isAdmin,
}));

vi.mock('@/contexts/UserPreference', () => ({
  useUserPreferences: () => ({ preferences: { theme: 'light' } }),
  useResolvedTheme: () => 'light',
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: mocks.showError }),
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: mocks.showToast }),
}));

import GitSyncPage from '..';

const itemID = 'scripts/a,b.sh';

// A node that lists no projects for the user.
const NO_PROJECTS: ProjectContextValue = {
  projects: [],
  loaded: true,
  error: null,
  project: '',
  selectProject: vi.fn(),
  refresh: vi.fn(),
};

const WEATHER: ProjectContextValue = {
  ...NO_PROJECTS,
  projects: [
    { name: 'default', displayName: 'Default' },
    { name: 'weather', displayName: 'Weather' },
  ] as ProjectContextValue['projects'],
  project: 'weather',
};

function renderPage(search = '?type=file', projects = NO_PROJECTS) {
  render(
    <MemoryRouter initialEntries={[`/${search}`]}>
      <ProjectContext.Provider value={projects}>
        <AppBarContext.Provider
          value={{ selectedRemoteNode: 'local', setTitle: vi.fn() } as never}
        >
          <GitSyncPage />
        </AppBarContext.Provider>
      </ProjectContext.Provider>
    </MemoryRouter>
  );
}

// The settings of a project that never saved any, as the server returns
// them: the auth type is empty.
function withoutSync() {
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/sync/status'
      ? { data: { enabled: false }, mutate: mocks.mutateStatus }
      : {
          data: { enabled: false, branch: '', auth: { type: '' } },
          mutate: mocks.mutateConfig,
        }
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.isAdmin = false;
  mocks.post.mockResolvedValue({ data: { synced: [itemID] } });
  const statusQuery = {
    data: {
      enabled: true,
      repository: 'repo',
      branch: 'main',
      summary: SyncSummary.pending,
      items: [
        {
          itemId: itemID,
          filePath: itemID,
          displayName: itemID,
          status: SyncStatus.modified,
          kind: SyncItemKind.file,
        },
        {
          itemId: 'calendars/jp',
          filePath: 'calendars/jp.yaml',
          displayName: 'calendars/jp.yaml',
          status: SyncStatus.synced,
          kind: SyncItemKind.calendar,
        },
      ],
      counts: {
        synced: 0,
        modified: 1,
        untracked: 0,
        conflict: 0,
        missing: 0,
      },
    },
    mutate: mocks.mutateStatus,
  };
  const configQuery = {
    data: {
      enabled: true,
      pushEnabled: true,
    },
    mutate: mocks.mutateConfig,
  };
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/sync/status' ? statusQuery : configQuery
  );
});

describe('GitSyncPage', () => {
  it('hides connection testing from non-admin users', async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByTitle('Configuration'));

    expect(
      screen.queryByRole('button', { name: 'Test connection' })
    ).not.toBeInTheDocument();
  });

  it('lists calendars under their own filter', () => {
    renderPage('?type=calendar');

    expect(screen.getByText('calendars/jp.yaml')).toBeInTheDocument();
    expect(screen.getByText('calendar')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Calendars (1)' })).toBeVisible();
    expect(screen.queryByText(itemID)).not.toBeInTheDocument();
  });

  it('batch publishes comma-containing item IDs unchanged', async () => {
    const user = userEvent.setup();
    renderPage();

    const checkbox = screen.getByRole('checkbox', {
      name: `Select ${itemID}`,
    });
    await waitFor(() => expect(checkbox).toBeChecked());

    await user.click(screen.getByTitle('Publish 1 selected'));
    await user.click(screen.getByRole('button', { name: 'Publish' }));

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/publish-all', {
        params: { query: { remoteNode: 'local' } },
        body: { message: 'Batch update', itemIds: [itemID] },
      })
    );
  });

  it('lets admins set up the git sync of a project without one', async () => {
    mocks.isAdmin = true;
    withoutSync();
    const user = userEvent.setup();
    renderPage('', WEATHER);

    expect(
      screen.getByRole('heading', { name: 'Git sync is off for Weather' })
    ).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Set up Git sync' }));

    expect(
      screen.getByRole('dialog', { name: 'Git sync settings' })
    ).toBeVisible();
    expect(screen.getByLabelText('Repository')).toHaveValue('');
    expect(
      screen.getByRole('switch', { name: 'Sync with a Git repository' })
    ).toBeChecked();

    await user.type(
      screen.getByLabelText('Repository'),
      'https://github.com/acme/dags.git'
    );
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(screen.getByText('Enter a token to sync.')).toBeVisible();

    const saved = {
      enabled: true,
      repository: 'https://github.com/acme/dags.git',
    };
    mocks.put.mockResolvedValue({ data: saved });
    await user.type(screen.getByLabelText('Token'), 'ghp_new');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith('Git sync settings saved')
    );
    expect(mocks.put.mock.calls[0]![1].body.auth).toEqual({
      type: 'token',
      token: 'ghp_new',
    });
    // A dialog opened at once starts from the saved settings.
    expect(mocks.mutateConfig).toHaveBeenCalledWith(saved);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('tells other users that an admin sets up the git sync', () => {
    mocks.isAdmin = false;
    withoutSync();
    renderPage('', WEATHER);

    expect(
      screen.getByText(/An admin can sync the DAGs and Wiki pages/)
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Set up Git sync' })
    ).not.toBeInTheDocument();
  });

  // The default project's git sync is git_sync of the server
  // configuration, which the page does not change.
  it('keeps the default project on the server configuration', () => {
    mocks.isAdmin = true;
    withoutSync();
    renderPage('', { ...WEATHER, project: 'default' });

    expect(
      screen.getByRole('heading', { name: 'Git sync is not configured' })
    ).toBeVisible();
    expect(
      screen.getByText(/to sync the DAGs and Wiki pages/)
    ).toHaveTextContent(
      'Set git_sync in the server’s config.yaml to sync the DAGs and Wiki pages of the default project with a Git repository.'
    );
    expect(
      screen.queryByRole('button', { name: 'Set up Git sync' })
    ).not.toBeInTheDocument();
  });
});
