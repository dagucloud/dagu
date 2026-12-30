// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ErrorCode,
  SyncConfigResponseSource,
  SyncItemKind,
  SyncNewFilesLimit,
  SyncStatus,
  SyncSummary,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  canWrite: true,
  get: vi.fn(),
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
  useClient: () => ({ GET: mocks.get, POST: mocks.post, PUT: mocks.put }),
  useQuery: mocks.useQuery,
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWriteGitSync: () => mocks.canWrite,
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
import { SyncSettingsDialog } from '../SyncSettingsDialog';

const itemID = 'scripts/a,b.sh';

// A node that lists no namespaces for the user.
const NO_NAMESPACES: NamespaceContextValue = {
  namespaces: [],
  loaded: true,
  error: null,
  namespace: '',
  selectNamespace: vi.fn(),
  refresh: vi.fn(),
};

const WEATHER: NamespaceContextValue = {
  ...NO_NAMESPACES,
  namespaces: [
    { name: 'default', displayName: 'Default' },
    { name: 'weather', displayName: 'Weather' },
  ] as NamespaceContextValue['namespaces'],
  namespace: 'weather',
};

// renderPage returns a function that renders the page again, as a status
// refresh does.
function renderPage(search = '?type=file', namespaces = NO_NAMESPACES) {
  const page = () => (
    <MemoryRouter initialEntries={[`/${search}`]}>
      <NamespaceContext.Provider value={namespaces}>
        <AppBarContext.Provider
          value={{ selectedRemoteNode: 'local', setTitle: vi.fn() } as never}
        >
          <GitSyncPage />
        </AppBarContext.Provider>
      </NamespaceContext.Provider>
    </MemoryRouter>
  );
  const { rerender } = render(page());
  return () => rerender(page());
}

// The settings of a namespace that never saved any, as the server returns
// them: the auth type is empty. With source config, git_sync in
// config.yaml sets them and turns the sync off.
// withoutSync serves git sync turned off, with settings from source, or
// with none named, as a remote node older than source answers, when null.
function withoutSync(
  source: SyncConfigResponseSource | null = SyncConfigResponseSource.settings
) {
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/sync/status'
      ? { data: { enabled: false }, mutate: mocks.mutateStatus }
      : {
          data: {
            enabled: false,
            branch: '',
            auth: { type: '' },
            ...(source && { source }),
          },
          mutate: mocks.mutateConfig,
        }
  );
}

// addItem adds a supporting file of the status to the sync status.
function addItem(path: string, status: SyncStatus) {
  mocks.useQuery('/sync/status').data.items.push({
    itemId: path,
    filePath: path,
    displayName: path,
    status,
    kind: SyncItemKind.file,
  });
}

// listed answers the next list of a folder with one entry, which a
// .gitignore ignores or not.
function listed(name: string, type: 'file' | 'dir', ignored: boolean) {
  mocks.get.mockResolvedValueOnce({
    data: { entries: [{ name, type, ignored }] },
    response: { status: 200 },
  });
}

// withBaseConfig adds a synced base config, whose content reads as diff.
function withBaseConfig(diff: { data?: unknown; error?: unknown }) {
  withItem(
    {
      itemId: 'base',
      filePath: 'base.yaml',
      displayName: 'base.yaml',
      status: SyncStatus.synced,
      kind: SyncItemKind.base_config,
    },
    diff
  );
}

// withItem adds item, whose content reads as diff.
function withItem(
  item: {
    itemId: string;
    filePath: string;
    displayName: string;
    status: SyncStatus;
    kind: SyncItemKind;
  },
  diff: { data?: unknown; error?: unknown }
) {
  const status = mocks.useQuery('/sync/status');
  const config = mocks.useQuery('/sync/config');
  status.data.items.push(item);
  mocks.useQuery.mockImplementation((path: string) => {
    if (path === '/sync/status') return status;
    if (path === '/sync/items/{itemId}/diff') {
      return { ...diff, mutate: vi.fn() };
    }
    return config;
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  // An answer queued for a request that a failed test never sent must not
  // reach the next test.
  mocks.get.mockReset();
  mocks.put.mockReset();
  mocks.canWrite = true;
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
      repository: 'repo',
      branch: 'main',
      pushEnabled: true,
    },
    mutate: mocks.mutateConfig,
  };
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/sync/status' ? statusQuery : configQuery
  );
});

describe('GitSyncPage', () => {
  it('opens the settings from the header', async () => {
    mocks.isAdmin = true;
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('button', { name: 'Git sync settings' }));

    expect(
      screen.getByRole('dialog', { name: 'Git sync settings' })
    ).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Test connection' })
    ).toBeEnabled();
  });

  it('keeps the settings from users who are not admins', () => {
    renderPage();

    expect(
      screen.queryByRole('button', { name: 'Git sync settings' })
    ).not.toBeInTheDocument();
  });

  it('names the DAGs that a pull suspended', async () => {
    mocks.post.mockResolvedValue({
      data: { synced: ['nightly'], deleted: ['etl'], suspended: ['nightly'] },
    });
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'Pull' }));

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith(
        'Suspended, as renames of a suspended DAG: nightly',
        { variant: 'info' }
      )
    );
  });

  it('names what a pull could not give to renamed DAGs', async () => {
    mocks.post.mockResolvedValue({
      data: {
        synced: ['nightly'],
        deleted: ['etl'],
        notSuspended: ['team/report'],
        leftWebhooks: [{ from: 'etl', to: 'nightly' }],
      },
    });
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'Pull' }));

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith(
        'Webhooks still point to the old names of renamed DAGs: etl → nightly. Create new ones and give senders their URLs.',
        expect.objectContaining({ variant: 'info' })
      )
    );
    expect(mocks.showToast).toHaveBeenCalledWith(
      'Not suspended, since another DAG has the new name of a suspended DAG: team/report',
      expect.objectContaining({ variant: 'info' })
    );
  });

  it('lists calendars under their own filter', () => {
    renderPage('?type=calendar');

    expect(
      screen.getByRole('combobox', { name: 'File type' })
    ).toHaveTextContent('Calendars');
    expect(
      screen.getByRole('checkbox', { name: 'Select calendars/jp' })
    ).toBeVisible();
    expect(
      screen.queryByRole('checkbox', { name: `Select ${itemID}` })
    ).not.toBeInTheDocument();
  });

  // Without matchMedia the page lays out for a narrow window, where the
  // file a link names opens in a dialog.
  it('opens the file a link names', () => {
    renderPage(`?item=${encodeURIComponent(itemID)}`);

    expect(screen.getByRole('dialog', { name: itemID })).toBeVisible();
  });

  it('says that the reader may not see the base config', () => {
    mocks.canWrite = false;
    withBaseConfig({
      error: { code: ErrorCode.forbidden, message: 'Insufficient permissions' },
    });
    renderPage('?item=base');

    expect(
      screen.getByText('You do not have permission to read the base config.')
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Try again' })
    ).not.toBeInTheDocument();
  });

  it.each([SyncStatus.untracked, SyncStatus.conflict])(
    'says that the reader may not see a new file that is %s',
    (status) => {
      mocks.canWrite = false;
      withItem(
        {
          itemId: 'scripts/load.sh',
          filePath: 'scripts/load.sh',
          displayName: 'scripts/load.sh',
          status,
          kind: SyncItemKind.file,
        },
        {
          error: {
            code: ErrorCode.forbidden,
            message: 'Insufficient permissions',
          },
        }
      );
      renderPage(`?item=${encodeURIComponent('scripts/load.sh')}`);

      expect(
        screen.getByText(
          'A new file can be read before it is published only by those who may edit DAGs.'
        )
      ).toBeVisible();
    }
  );

  it('shows the refusal to read a file that was synced as the server says it', () => {
    mocks.canWrite = false;
    withItem(
      {
        itemId: 'scripts/load.sh',
        filePath: 'scripts/load.sh',
        displayName: 'scripts/load.sh',
        status: SyncStatus.conflict,
        kind: SyncItemKind.file,
        lastSyncedAt: '2026-12-01T00:00:00Z',
      },
      {
        error: {
          code: ErrorCode.forbidden,
          message: 'Insufficient permissions',
        },
      }
    );
    renderPage(`?item=${encodeURIComponent('scripts/load.sh')}`);

    expect(screen.getByRole('alert')).toHaveTextContent(
      'Insufficient permissions'
    );
  });

  it('names the new files that the list leaves out', () => {
    mocks.useQuery('/sync/status').data.newFiles = {
      limit: SyncNewFilesLimit.folders,
      sameName: [['scripts/deploy', 'scripts/deploy.yaml']],
      unreadable: ['lost+found/'],
    };
    renderPage();

    const notice = screen
      .getByText(/stopped looking after too many folders/)
      .closest('[role="status"]');
    expect(notice).toHaveTextContent(
      'scripts/deploy, scripts/deploy.yaml have one name in Git sync'
    );
    expect(notice).toHaveTextContent(
      'Not listed, since Git sync cannot read them: lost+found/'
    );
  });

  it('offers no other name for the base config', async () => {
    withBaseConfig({});
    const user = userEvent.setup();
    renderPage('?item=base');

    await user.click(screen.getByRole('button', { name: 'More actions' }));

    expect(
      screen.getByRole('menuitem', { name: 'Delete from the repository' })
    ).toBeVisible();
    expect(
      screen.queryByRole('menuitem', { name: 'Move or rename' })
    ).not.toBeInTheDocument();
  });

  // Replacing the repository's version is agreed to when the dialog opens,
  // not read from a status that a refresh changes while it is open.
  it('never forces a publish whose conflict appears later', async () => {
    const user = userEvent.setup();
    renderPage(`?item=${encodeURIComponent(itemID)}`);

    await user.click(screen.getByRole('button', { name: 'Publish' }));
    mocks.useQuery('/sync/status').data.items[0].status = SyncStatus.conflict;
    await user.type(
      screen.getByRole('textbox', { name: 'Commit message' }),
      'Tweak{Enter}'
    );

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/items/{itemId}/publish', {
        params: { path: { itemId: itemID }, query: { remoteNode: 'local' } },
        body: { message: 'Tweak', force: false },
      })
    );
  });

  // A file deleted here that the repository changed since stays missing on
  // the server, which refuses its delete without force.
  it('forces the delete of a deletion in conflict', async () => {
    const user = userEvent.setup();
    Object.assign(mocks.useQuery('/sync/status').data.items[0], {
      status: SyncStatus.missing,
      previousStatus: SyncStatus.conflict,
    });
    renderPage(`?item=${encodeURIComponent(itemID)}`);

    expect(
      screen.queryByRole('button', { name: 'Publish mine' })
    ).not.toBeInTheDocument();
    await user.click(
      screen.getByRole('button', { name: 'Delete from the repository' })
    );
    await user.click(screen.getByRole('button', { name: 'Delete' }));

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/items/{itemId}/delete', {
        params: { path: { itemId: itemID }, query: { remoteNode: 'local' } },
        body: { message: `Delete ${itemID}`, force: true },
      })
    );
  });

  // A pull keeps a file deleted here deleted, so a discard brings it back.
  it('restores a missing file from the repository', async () => {
    const user = userEvent.setup();
    mocks.useQuery('/sync/status').data.items[0].status = SyncStatus.missing;
    renderPage(`?item=${encodeURIComponent(itemID)}`);

    await user.click(
      screen.getByRole('button', { name: 'Use the repository version' })
    );
    await user.click(screen.getByRole('button', { name: 'Discard' }));

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/items/{itemId}/discard', {
        params: { path: { itemId: itemID }, query: { remoteNode: 'local' } },
      })
    );
  });

  it('batch publishes comma-containing item IDs unchanged', async () => {
    const user = userEvent.setup();
    renderPage();

    const checkbox = screen.getByRole('checkbox', {
      name: `Select ${itemID}`,
    });
    await waitFor(() => expect(checkbox).toBeChecked());

    await user.click(
      screen.getByRole('button', { name: /^Publish 1 file to main/ })
    );

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/publish-all', {
        params: { query: { remoteNode: 'local' } },
        body: { message: `Update ${itemID}`, itemIds: [itemID] },
      })
    );
  });

  // A disk that is not mounted looks as if its files were deleted, so a
  // deletion waits for a tick, and the publish that it joins names it.
  it('publishes a deletion only when ticked', async () => {
    const user = userEvent.setup();
    const deleted = 'scripts/old.sh';
    addItem(deleted, SyncStatus.missing);
    renderPage();

    await waitFor(() =>
      expect(
        screen.getByRole('checkbox', { name: `Select ${itemID}` })
      ).toBeChecked()
    );
    const deletion = screen.getByRole('checkbox', {
      name: `Select ${deleted}`,
    });
    expect(deletion).not.toBeChecked();
    await user.click(deletion);
    const publish = screen.getByRole('button', {
      name: /^Publish 2 files to main/,
    });
    expect(publish).toHaveAccessibleDescription(`Deletes ${deleted} from main`);
    await user.click(publish);

    await waitFor(() =>
      expect(mocks.post).toHaveBeenCalledWith('/sync/publish-all', {
        params: { query: { remoteNode: 'local' } },
        body: {
          message: `Update ${itemID}, ${deleted}`,
          itemIds: [itemID],
          deleteItemIds: [deleted],
        },
      })
    );
  });

  // A file ticked for its edit that goes missing is not deleted: a
  // deletion needs a tick of its own.
  it('unticks a ticked file that goes missing', async () => {
    const user = userEvent.setup();
    const other = 'scripts/other.sh';
    addItem(other, SyncStatus.modified);
    const refresh = renderPage();
    const ticked = screen.getByRole('checkbox', { name: `Select ${itemID}` });
    await waitFor(() => expect(ticked).toBeChecked());
    await user.click(screen.getByRole('checkbox', { name: `Select ${other}` }));

    const status = mocks.useQuery('/sync/status');
    status.data = {
      ...status.data,
      items: status.data.items.map((item: { itemId: string }) =>
        item.itemId === itemID ? { ...item, status: SyncStatus.missing } : item
      ),
    };
    refresh();

    await waitFor(() =>
      expect(
        screen.getByRole('checkbox', { name: `Select ${itemID}` })
      ).not.toBeChecked()
    );
  });

  // Ignore saves with the hash of the text that it read. A save of someone
  // else that came first, here one that created the file, is read again
  // and kept with its line endings.
  it('adds a new file to a .gitignore that someone else changed', async () => {
    const user = userEvent.setup();
    const newFile = 'scripts/a*b c.sh';
    const line = '/scripts/a\\*b c.sh';
    addItem(newFile, SyncStatus.untracked);
    listed('a*b c.sh', 'file', false);
    mocks.get
      .mockResolvedValueOnce({
        error: { code: ErrorCode.not_found, message: 'no such file' },
        response: { status: 404 },
      })
      .mockResolvedValueOnce({
        data: { content: 'node_modules/\r\n', hash: 'theirs', size: 15 },
        response: { status: 200 },
      });
    mocks.put
      .mockResolvedValueOnce({
        error: { code: ErrorCode.conflict, message: 'the file exists' },
        response: { status: 409 },
      })
      .mockResolvedValueOnce({
        data: { hash: 'ours', created: false },
        response: { status: 200 },
      });
    renderPage(`?item=${encodeURIComponent(newFile)}`);

    await user.click(screen.getByRole('button', { name: 'Ignore' }));

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith(
        `Added ${line} to .gitignore`
      )
    );
    const params = { query: { remoteNode: 'local', path: '.gitignore' } };
    expect(mocks.put.mock.calls).toEqual([
      ['/files/content', { params, body: { content: `${line}\n` } }],
      [
        '/files/content',
        {
          params,
          body: { content: `node_modules/\r\n${line}\r\n`, hash: 'theirs' },
        },
      ],
    ]);
    expect(mocks.mutateStatus).toHaveBeenCalled();
  });

  // The server tells, by the rules of Git, whether a .gitignore ignores the
  // file. The list does not change then, so a note says why, unlike a
  // success.
  it('notes a file that is ignored already', async () => {
    const user = userEvent.setup();
    addItem('out.csv', SyncStatus.untracked);
    listed('out.csv', 'file', true);
    renderPage('?item=out.csv');

    await user.click(screen.getByRole('button', { name: 'Ignore' }));

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith(
        'out.csv is ignored already',
        { variant: 'info' }
      )
    );
    expect(mocks.get.mock.calls).toEqual([
      ['/files', { params: { query: { remoteNode: 'local', path: '' } } }],
    ]);
    expect(mocks.put).not.toHaveBeenCalled();
  });

  it('ignores the folder of a new file', async () => {
    const user = userEvent.setup();
    addItem('scripts/tmp/out.csv', SyncStatus.untracked);
    listed('tmp', 'dir', false);
    mocks.get.mockResolvedValueOnce({
      data: { content: '', hash: 'empty', size: 0 },
      response: { status: 200 },
    });
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'ours', created: false },
      response: { status: 200 },
    });
    renderPage(`?item=${encodeURIComponent('scripts/tmp/out.csv')}`);

    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(
      screen.getByRole('menuitem', { name: 'Ignore the folder scripts/tmp/' })
    );

    await waitFor(() =>
      expect(mocks.put).toHaveBeenCalledWith('/files/content', {
        params: { query: { remoteNode: 'local', path: '.gitignore' } },
        body: { content: '/scripts/tmp/\n', hash: 'empty' },
      })
    );
    expect(mocks.get).toHaveBeenCalledWith('/files', {
      params: { query: { remoteNode: 'local', path: 'scripts' } },
    });
  });

  it('lets admins set up the git sync of a namespace without one', async () => {
    mocks.isAdmin = true;
    withoutSync();
    const user = userEvent.setup();
    renderPage('', WEATHER);

    expect(
      screen.getByRole('heading', { name: 'Git sync is off for Weather' })
    ).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Set up Git sync' }));

    expect(
      screen.getByRole('dialog', { name: 'Set up Git sync' })
    ).toBeVisible();
    expect(screen.getByLabelText('Repository URL')).toHaveValue('');

    await user.type(
      screen.getByLabelText('Repository URL'),
      'https://github.com/acme/dags.git'
    );
    await user.click(screen.getByRole('button', { name: 'Connect' }));
    expect(screen.getByText('Enter a token to sync.')).toBeVisible();

    const saved = {
      enabled: true,
      repository: 'https://github.com/acme/dags.git',
    };
    mocks.put.mockResolvedValue({ data: saved });
    await user.type(screen.getByLabelText('Token'), 'ghp_new');
    await user.click(screen.getByRole('button', { name: 'Connect' }));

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
      screen.getByText(/An admin can sync DAGs and Wiki pages/)
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Set up Git sync' })
    ).not.toBeInTheDocument();
  });

  it('lets admins set up the git sync of the default namespace', () => {
    mocks.isAdmin = true;
    withoutSync();
    renderPage('', { ...WEATHER, namespace: 'default' });

    expect(
      screen.getByRole('heading', { name: 'Git sync is off for Default' })
    ).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Set up Git sync' })
    ).toBeVisible();
  });

  it('lets admins set up git sync on a node that lists no namespaces', async () => {
    mocks.isAdmin = true;
    withoutSync();
    const user = userEvent.setup();
    renderPage('');

    expect(
      screen.getByRole('heading', { name: 'Git sync is off for default' })
    ).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Set up Git sync' }));

    expect(
      screen.getByText(
        'Syncs the DAGs and Wiki pages of default with a Git repository. A save takes effect at once, and credentials are stored encrypted.'
      )
    ).toBeVisible();
  });

  it('names config.yaml when it turns the default namespace’s sync off', () => {
    mocks.isAdmin = true;
    withoutSync(SyncConfigResponseSource.config);
    renderPage('', { ...WEATHER, namespace: 'default' });

    expect(screen.getByText(/turn Git sync off/)).toHaveTextContent(
      'git_sync in the server’s config.yaml or the DAGU_GITSYNC_* environment variables turn Git sync off. Turn it on there, or remove them to set it up here.'
    );
    expect(
      screen.queryByRole('button', { name: 'Set up Git sync' })
    ).not.toBeInTheDocument();
  });

  // A remote node older than source keeps a change of the default
  // namespace's settings only until it restarts; another namespace's it keeps.
  it.each([
    ['default', false],
    ['weather', true],
  ])(
    'offers setup of %s on a remote node without source: %s',
    (namespace, offered) => {
      mocks.isAdmin = true;
      withoutSync(null);
      renderPage('', { ...WEATHER, namespace });

      expect(
        screen.queryByRole('button', { name: 'Set up Git sync' }) !== null
      ).toBe(offered);
    }
  );

  it('shows settings that config.yaml sets without letting them change', () => {
    render(
      <SyncSettingsDialog
        open
        config={{
          enabled: true,
          repository: 'https://github.com/acme/dags.git',
          branch: 'main',
          source: SyncConfigResponseSource.config,
        }}
        configError={null}
        onRetry={vi.fn()}
        remoteNode="local"
        namespaceName="Default"
        onClose={vi.fn()}
        onSaved={vi.fn()}
      />
    );

    expect(screen.getByRole('note')).toHaveTextContent(
      'git_sync in the server’s config.yaml or the DAGU_GITSYNC_* environment variables set these settings.'
    );
    expect(screen.getByLabelText('Repository URL')).toHaveValue(
      'https://github.com/acme/dags.git'
    );
    expect(screen.getByLabelText('Repository URL')).toBeDisabled();
    expect(
      screen.queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Close' })).toBeEnabled();
    expect(
      screen.getByRole('button', { name: 'Test connection' })
    ).toBeEnabled();
  });
});
