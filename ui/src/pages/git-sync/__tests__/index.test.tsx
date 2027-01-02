// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ErrorCode,
  SyncConfigResponseSource,
  SyncItemKind,
  SyncNewFilesLimit,
  SyncStatus,
  SyncSummary,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import type { ReactNode } from 'react';
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom';
import { STATUS_POLL_MS } from '../sync-status';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  canWrite: true,
  get: vi.fn(),
  isAdmin: false,
  // The top folder of the DAG directory.
  files: { entries: [] as unknown[] },
  // The text of an open file.
  content: { content: 'echo one\n', hash: 'one', size: 9 },
  del: vi.fn(),
  mutate: vi.fn(),
  mutateConfig: vi.fn(),
  mutateStatus: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  showError: vi.fn(),
  showToast: vi.fn(),
  useQuery: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    GET: mocks.get,
    POST: mocks.post,
    PUT: mocks.put,
    DELETE: mocks.del,
  }),
  useQuery: mocks.useQuery,
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => mocks.canWrite,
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

vi.mock('swr', async (importOriginal) => ({
  ...(await importOriginal<typeof import('swr')>()),
  useSWRConfig: () => ({ mutate: mocks.mutate }),
}));

// Monaco does not run in jsdom; a text area takes its place.
vi.mock('@/features/files/FileTextEditor', () => ({
  default: ({
    value,
    label,
    onChange,
  }: {
    value: string;
    label: string;
    onChange: (value: string) => void;
  }) => (
    <textarea
      aria-label={label}
      value={value}
      onChange={(event) => onChange(event.target.value)}
    />
  ),
}));

import FilesPage from '..';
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

// The page at /, with links of the app around it, such as the menu. /dags
// stands for any other page of the app.
function page(
  search = '?type=file',
  namespaces = NO_NAMESPACES,
  links?: ReactNode
) {
  return (
    <MemoryRouter initialEntries={[`/${search}`]}>
      {links}
      <Routes>
        <Route
          path="/"
          element={
            <NamespaceContext.Provider value={namespaces}>
              <AppBarContext.Provider
                value={
                  { selectedRemoteNode: 'local', setTitle: vi.fn() } as never
                }
              >
                <FilesPage />
              </AppBarContext.Provider>
            </NamespaceContext.Provider>
          }
        />
        <Route path="/dags" element={<h1>DAGs</h1>} />
      </Routes>
    </MemoryRouter>
  );
}

// renderPage returns a function that renders the page again, as a status
// refresh does.
function renderPage(
  search?: string,
  namespaces?: NamespaceContextValue,
  links?: ReactNode
) {
  const { rerender } = render(page(search, namespaces, links));
  return () => rerender(page(search, namespaces, links));
}

// A window of a laptop, or narrower once the returned function says so.
function stubWide(): (wide: boolean) => void {
  let matches = true;
  const listeners = new Set<() => void>();
  vi.stubGlobal('matchMedia', (media: string) => ({
    media,
    get matches() {
      return matches;
    },
    addEventListener: (_: string, listener: () => void) =>
      listeners.add(listener),
    removeEventListener: (_: string, listener: () => void) =>
      listeners.delete(listener),
  }));
  return (wide) => {
    matches = wide;
    act(() => listeners.forEach((listener) => listener()));
  };
}

type Item = { itemId: string; status: SyncStatus };

// A status read that changes the items.
function readStatus(change: (items: Item[]) => Item[]) {
  const status = mocks.useQuery('/sync/status');
  status.data = { ...status.data, items: change(status.data.items) };
}

// holdStatus keeps the status reads on their way until the returned
// function answers them with the status that change makes. The page then
// renders it, as SWR does.
function holdStatus(refresh: () => void) {
  const waiting: ((data: unknown) => void)[] = [];
  mocks.mutateStatus.mockImplementation(
    () => new Promise((resolve) => waiting.push(resolve))
  );
  return async (change: (items: Item[]) => Item[]) => {
    readStatus(change);
    const { data } = mocks.useQuery('/sync/status');
    await act(async () =>
      waiting.splice(0).forEach((resolve) => resolve(data))
    );
    refresh();
  };
}

// The heading of the file that the panel of a wide window shows.
function shownFile() {
  return within(screen.getByRole('region', { name: 'File' })).getByRole(
    'heading',
    { level: 2 }
  );
}

// Deletes the item of the open file from the repository, as its panel
// offers, and waits for the status read that follows.
async function deleteFromRepository(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'More actions' }));
  await user.click(
    screen.getByRole('menuitem', { name: 'Delete from the repository' })
  );
  const dialog = await screen.findByRole('dialog', {
    name: 'Delete sync item',
  });
  await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
  await waitFor(() => expect(dialog).not.toBeInTheDocument());
  expect(mocks.mutateStatus).toHaveBeenCalled();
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
      : path === '/files'
        ? { data: mocks.files, mutate: vi.fn() }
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
  item: components['schemas']['SyncItem'],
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
    if (path === '/files') return { data: mocks.files, mutate: vi.fn() };
    return config;
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  // An answer queued for a request that a failed test never sent must not
  // reach the next test.
  mocks.get.mockReset();
  mocks.put.mockReset();
  mocks.del.mockReset();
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
  mocks.files = { entries: [] };
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/sync/status'
      ? statusQuery
      : path === '/files'
        ? { data: mocks.files, mutate: vi.fn() }
        : path === '/files/content'
          ? { data: mocks.content, mutate: vi.fn() }
          : configQuery
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('FilesPage', () => {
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

  it('shows only every file while Git sync is off', () => {
    withoutSync();
    mocks.files = {
      entries: [
        { name: 'scripts', type: 'dir', ignored: false },
        { name: 'etl.yaml', type: 'file', size: 9, ignored: false, dag: 'etl' },
        { name: 'out.csv', type: 'file', size: 3, ignored: true },
      ],
    };
    renderPage('', WEATHER);

    const tree = screen.getByRole('tree', { name: 'Files' });
    expect(
      within(tree).getByRole('treeitem', { name: 'scripts' })
    ).toHaveAttribute('aria-expanded', 'false');
    expect(
      within(tree).getByRole('treeitem', { name: 'out.csv, Ignored' })
    ).toBeVisible();
    expect(screen.getByRole('button', { name: 'Add file' })).toBeVisible();
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument();
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /Publish/ })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Pull' })
    ).not.toBeInTheDocument();
  });

  it('stops reading the status once it says Git sync is off', () => {
    withoutSync();
    renderPage('', WEATHER);

    const [, , options] = mocks.useQuery.mock.calls.find(
      ([path]) => path === '/sync/status'
    )!;
    expect(options.refreshInterval({ enabled: false })).toBe(0);
    expect(options.refreshInterval({ enabled: true })).toBe(STATUS_POLL_MS);
    expect(options.refreshInterval(undefined)).toBe(STATUS_POLL_MS);
  });

  it('shows what else Git sync syncs under All', async () => {
    const user = userEvent.setup();
    mocks.files = {
      entries: [{ name: 'scripts', type: 'dir', ignored: false }],
    };
    renderPage('');

    expect(screen.getByRole('tab', { name: /^Changes/ })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    await user.click(screen.getByRole('tab', { name: 'All' }));
    const tree = screen.getByRole('tree', { name: 'Files' });
    await user.click(within(tree).getByText('calendars'));

    expect(
      within(tree).getByRole('treeitem', { name: 'jp.yaml' })
    ).toBeVisible();
  });

  // Git sync takes every YAML file for a DAG; the server knows better.
  it.each([
    ['scripts/config.yaml', undefined, true],
    ['etl.yaml', 'etl', false],
  ])('edits %s here unless Dagu loads it as a DAG', (filePath, dag, edited) => {
    const itemId = filePath.replace(/\.yaml$/, '');
    mocks.useQuery('/sync/status').data.items.push({
      itemId,
      filePath,
      displayName: filePath,
      status: SyncStatus.modified,
      kind: SyncItemKind.dag,
    });
    const others = mocks.useQuery.getMockImplementation()!;
    mocks.useQuery.mockImplementation((path: string) =>
      path === '/files/content'
        ? { data: { ...mocks.content, dag }, mutate: vi.fn() }
        : others(path)
    );
    renderPage(`?item=${encodeURIComponent(itemId)}`);

    const panel = screen.getByRole('dialog', { name: itemId });
    expect(within(panel).queryByRole('button', { name: 'Edit' }) !== null).toBe(
      edited
    );
    const link = within(panel).queryByRole('link', { name: 'Open the DAG' });
    if (edited) expect(link).not.toBeInTheDocument();
    else expect(link).toHaveAttribute('href', '/dags/etl');
    // Its folder, which may hold every DAG, is not read.
    expect(
      mocks.useQuery.mock.calls.filter(
        ([path, init]) => path === '/files' && init
      )
    ).toEqual([]);
  });

  it.each([
    [
      'missing',
      (items: Item[]) =>
        items.map((item) =>
          item.itemId === itemID
            ? { ...item, status: SyncStatus.missing }
            : item
        ),
    ],
    [
      'gone from it',
      (items: Item[]) => items.filter((item) => item.itemId !== itemID),
    ],
  ])(
    'keeps an open editor when the status says its file is %s',
    async (_, change) => {
      const user = userEvent.setup();
      const search = `?tab=all&path=${encodeURIComponent(itemID)}`;
      const refresh = renderPage(search);
      await user.type(
        await screen.findByRole('textbox', { name: itemID }),
        'echo mine'
      );

      readStatus(change);
      refresh();

      expect(screen.getByRole('textbox', { name: itemID })).toHaveValue(
        'echo one\necho mine'
      );
    }
  );

  // Git sync lists a file that Add file made from the next status on.
  it('keeps the editor of a file that Add file made when its row comes', async () => {
    const user = userEvent.setup();
    const path = 'scripts/new.sh';
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'new', created: true },
      response: { status: 201 },
    });
    const refresh = renderPage('?tab=all');
    await user.click(screen.getByRole('button', { name: 'Add file' }));
    const adding = screen.getByRole('dialog', { name: 'Add file' });
    await user.type(
      within(adding).getByRole('textbox', { name: 'Path' }),
      path
    );
    await user.click(within(adding).getByRole('button', { name: 'Add' }));
    await user.type(
      await screen.findByRole('textbox', { name: path }),
      'echo mine'
    );

    readStatus((items) => [
      ...items,
      {
        itemId: path,
        filePath: path,
        displayName: path,
        status: SyncStatus.untracked,
        kind: SyncItemKind.file,
      } as Item,
    ]);
    refresh();

    expect(screen.getByRole('textbox', { name: path })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it('keeps the file that the reader opens while the status after Add file is read', async () => {
    const user = userEvent.setup();
    stubWide();
    mocks.files = {
      entries: [{ name: 'b.sh', type: 'file', size: 9, ignored: false }],
    };
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'new', created: true },
      response: { status: 201 },
    });
    const answer = holdStatus(renderPage('?tab=all'));
    await user.click(screen.getByRole('button', { name: 'Add file' }));
    const adding = screen.getByRole('dialog', { name: 'Add file' });
    await user.type(
      within(adding).getByRole('textbox', { name: 'Path' }),
      'new.sh'
    );
    await user.click(within(adding).getByRole('button', { name: 'Add' }));
    await waitFor(() => expect(adding).not.toBeInTheDocument());

    await user.click(screen.getByText('b.sh'));
    await user.type(
      await screen.findByRole('textbox', { name: 'b.sh' }),
      'echo mine'
    );
    await answer((items) => items);

    expect(
      screen.queryByRole('dialog', { name: 'Leave without saving?' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'b.sh' })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it('asks nothing when the other tab shows the same file', async () => {
    const user = userEvent.setup();
    stubWide();
    readStatus((items) => [
      ...items,
      {
        itemId: 'scripts/c.sh',
        filePath: 'scripts/c.sh',
        displayName: 'scripts/c.sh',
        status: SyncStatus.modified,
        kind: SyncItemKind.file,
      } as Item,
    ]);
    const open = encodeURIComponent(itemID);
    renderPage(`?tab=all&path=${open}&item=${open}`);
    await user.type(
      await screen.findByRole('textbox', { name: itemID }),
      'echo mine'
    );

    await user.click(screen.getByRole('tab', { name: /^Changes/ }));

    expect(
      screen.queryByRole('dialog', { name: 'Leave without saving?' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: itemID })).toHaveValue(
      'echo one\necho mine'
    );
    // Another file still asks first.
    await user.click(screen.getByText('c.sh'));
    expect(
      await screen.findByRole('dialog', { name: 'Leave without saving?' })
    ).toBeVisible();
  });

  // Each closes the open file once done.
  it.each([
    ['Move or rename', 'Move Item'],
    ['Delete from the repository', 'Delete sync item'],
  ])(
    'asks about a draft before %s, also after it was called off',
    async (action, title) => {
      const user = userEvent.setup();
      stubWide();
      renderPage(`?item=${encodeURIComponent(itemID)}`);
      await user.click(screen.getByRole('button', { name: 'Edit' }));
      await user.type(
        await screen.findByRole('textbox', { name: itemID }),
        'echo mine'
      );
      const choose = async () => {
        await user.click(screen.getByRole('button', { name: 'More actions' }));
        await user.click(screen.getByRole('menuitem', { name: action }));
      };

      await choose();
      const question = await screen.findByRole('dialog', {
        name: 'Leave without saving?',
      });
      await user.click(within(question).getByRole('button', { name: 'Leave' }));
      const dialog = await screen.findByRole('dialog', { name: title });
      await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

      // The draft is still there, so the question is too.
      await choose();
      expect(
        await screen.findByRole('dialog', { name: 'Leave without saving?' })
      ).toBeVisible();
    }
  );

  // An ignored file leaves Changes, which then closes it.
  it('asks about a draft before Ignore closes the file under Changes', async () => {
    const user = userEvent.setup();
    stubWide();
    const path = 'scripts/tmp.sh';
    addItem(path, SyncStatus.untracked);
    renderPage(`?item=${encodeURIComponent(path)}`);
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    await user.type(
      await screen.findByRole('textbox', { name: path }),
      'echo mine'
    );
    const ignore = async (answer: string) => {
      await user.click(screen.getByRole('button', { name: 'Ignore' }));
      const question = await screen.findByRole('dialog', {
        name: 'Leave without saving?',
      });
      await user.click(within(question).getByRole('button', { name: answer }));
    };

    await ignore('Cancel');
    expect(mocks.get).not.toHaveBeenCalled();
    expect(screen.getByRole('textbox', { name: path })).toHaveValue(
      'echo one\necho mine'
    );

    listed('tmp.sh', 'file', false);
    mocks.get.mockResolvedValueOnce({
      error: { code: ErrorCode.not_found, message: 'no such file' },
      response: { status: 404 },
    });
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'ours', created: true },
      response: { status: 201 },
    });
    await ignore('Leave');

    await waitFor(() =>
      expect(mocks.showToast).toHaveBeenCalledWith(
        'Added /scripts/tmp.sh to .gitignore'
      )
    );
  });

  // Until a status without the file is in, the status before lists it,
  // which a wide window would open again.
  it('closes the file that Ignore took out once a status without it is in', async () => {
    const user = userEvent.setup();
    stubWide();
    const path = 'scripts/tmp.sh';
    // The new file is the first change.
    readStatus((items) => [
      ...items.map((item) => ({ ...item, status: SyncStatus.synced })),
      {
        itemId: path,
        filePath: path,
        displayName: path,
        status: SyncStatus.untracked,
        kind: SyncItemKind.file,
      } as Item,
    ]);
    const answer = holdStatus(renderPage(''));
    listed('tmp.sh', 'file', false);
    mocks.get.mockResolvedValueOnce({
      error: { code: ErrorCode.not_found, message: 'no such file' },
      response: { status: 404 },
    });
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'ours', created: true },
      response: { status: 201 },
    });

    await user.click(await screen.findByRole('button', { name: 'Ignore' }));
    await waitFor(() => expect(mocks.mutateStatus).toHaveBeenCalled());
    // A read that fails keeps the status before.
    await answer((items) => items);
    expect(shownFile()).toHaveTextContent(path);
    // The next read, such as a poll, works.
    await answer((items) => items.filter((item) => item.itemId !== path));

    await waitFor(() => expect(shownFile()).not.toHaveTextContent(path));
    expect(
      screen.queryByRole('button', { name: 'Ignore' })
    ).not.toBeInTheDocument();
  });

  it('closes the file that Delete took out once the new status is in', async () => {
    const user = userEvent.setup();
    stubWide();
    mocks.post.mockResolvedValue({ data: {} });
    const answer = holdStatus(renderPage(''));

    await deleteFromRepository(user);
    await answer((items) => items.filter((item) => item.itemId !== itemID));

    await waitFor(() => expect(shownFile()).not.toHaveTextContent(itemID));
  });

  // The reader moved on, so the end of the action changes nothing.
  it('keeps the file that the reader opens while the status after Delete is read', async () => {
    const user = userEvent.setup();
    stubWide();
    // The first change once the deleted one is gone.
    addItem('scripts/b.sh', SyncStatus.modified);
    addItem('scripts/c.sh', SyncStatus.modified);
    mocks.post.mockResolvedValue({ data: {} });
    const answer = holdStatus(renderPage(''));
    await deleteFromRepository(user);

    await user.click(screen.getByText('c.sh'));
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    await user.type(
      await screen.findByRole('textbox', { name: 'scripts/c.sh' }),
      'echo mine'
    );
    await answer((items) => items.filter((item) => item.itemId !== itemID));

    expect(shownFile()).toHaveTextContent('scripts/c.sh');
    expect(screen.getByRole('textbox', { name: 'scripts/c.sh' })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it('stays on the page that the reader left for while the status is read', async () => {
    const user = userEvent.setup();
    stubWide();
    mocks.post.mockResolvedValue({ data: {} });
    const answer = holdStatus(
      renderPage('', NO_NAMESPACES, <Link to="/dags">DAGs</Link>)
    );
    await deleteFromRepository(user);

    await user.click(screen.getByRole('link', { name: 'DAGs' }));
    await answer((items) => items.filter((item) => item.itemId !== itemID));

    expect(screen.getByRole('heading', { name: 'DAGs' })).toBeVisible();
  });

  it('asks about text typed into the file that Ignore closes', async () => {
    const user = userEvent.setup();
    stubWide();
    const path = 'scripts/tmp.sh';
    addItem(path, SyncStatus.untracked);
    const answer = holdStatus(renderPage(`?item=${encodeURIComponent(path)}`));
    listed('tmp.sh', 'file', false);
    mocks.get.mockResolvedValueOnce({
      error: { code: ErrorCode.not_found, message: 'no such file' },
      response: { status: 404 },
    });
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'ours', created: true },
      response: { status: 201 },
    });
    await user.click(await screen.findByRole('button', { name: 'Edit' }));
    await user.click(screen.getByRole('button', { name: 'Ignore' }));
    await waitFor(() => expect(mocks.mutateStatus).toHaveBeenCalled());

    await user.type(
      await screen.findByRole('textbox', { name: path }),
      'echo mine'
    );
    await answer((items) => items.filter((item) => item.itemId !== path));

    const dialog = await screen.findByRole('dialog', {
      name: 'Leave without saving?',
    });
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('textbox', { name: path })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it('keeps the file that the reader went back to while the editor deletes another', async () => {
    const user = userEvent.setup();
    stubWide();
    let reply!: (answer: unknown) => void;
    mocks.del.mockReturnValueOnce(new Promise((resolve) => (reply = resolve)));
    render(
      page(
        '?tab=all&path=b.sh',
        NO_NAMESPACES,
        <Link to="/?tab=all&path=a.sh">a</Link>
      )
    );
    await user.click(await screen.findByRole('button', { name: 'Delete' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete b.sh?' });
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));

    // As with the Back button of the browser, which the dialog leaves free.
    fireEvent.click(screen.getByRole('link', { name: 'a', hidden: true }));
    await act(async () => reply({ response: { status: 204, ok: true } }));

    expect(
      await screen.findByRole('textbox', { name: 'a.sh' })
    ).toBeInTheDocument();
  });

  it('stays on the page that the reader left for while the editor deletes a file', async () => {
    const user = userEvent.setup();
    stubWide();
    let reply!: (answer: unknown) => void;
    mocks.del.mockReturnValueOnce(new Promise((resolve) => (reply = resolve)));
    render(
      page('?tab=all&path=b.sh', NO_NAMESPACES, <Link to="/dags">DAGs</Link>)
    );
    await user.click(await screen.findByRole('button', { name: 'Delete' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete b.sh?' });
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));

    // The reader leaves while the dialog is open, as with the Back button
    // of the browser.
    fireEvent.click(screen.getByRole('link', { name: 'DAGs', hidden: true }));
    await act(async () => reply({ response: { status: 204, ok: true } }));

    expect(screen.getByRole('heading', { name: 'DAGs' })).toBeVisible();
  });

  // Ignore writes the .gitignore as a save does. A draft of it stays on the
  // version that it was typed on, so its save meets the new version.
  it('keeps a draft of the .gitignore that Ignore writes', async () => {
    const user = userEvent.setup();
    addItem('.gitignore', SyncStatus.untracked);
    let content = mocks.content;
    const others = mocks.useQuery.getMockImplementation()!;
    mocks.useQuery.mockImplementation((path: string) =>
      path === '/files/content'
        ? { data: content, mutate: vi.fn() }
        : others(path)
    );
    const refresh = renderPage('?tab=all&path=.gitignore');
    await user.type(
      await screen.findByRole('textbox', { name: '.gitignore' }),
      'out.csv'
    );
    listed('.gitignore', 'file', false);
    mocks.get.mockResolvedValueOnce({
      data: content,
      response: { status: 200 },
    });
    mocks.put.mockResolvedValueOnce({
      data: { hash: 'two', created: false },
      response: { status: 200 },
    });

    await user.click(screen.getByRole('button', { name: 'Ignore' }));

    // The folders and the file are read again, and the file stays open.
    await waitFor(() => expect(mocks.mutate).toHaveBeenCalled());
    const [read] = mocks.mutate.mock.calls[0]!;
    expect(read(['', '/files', {}])).toBe(true);
    expect(read(['', '/files/content', {}])).toBe(true);
    expect(
      screen.queryByRole('dialog', { name: 'Leave without saving?' })
    ).not.toBeInTheDocument();
    content = { content: 'echo one\n/.gitignore\n', hash: 'two', size: 21 };
    readStatus((items) => items.filter((item) => item.itemId !== '.gitignore'));
    refresh();
    // Git sync no longer lists the file, so nothing offers to publish it.
    expect(
      screen.queryByRole('button', { name: 'Ignore' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '.gitignore' })).toHaveValue(
      'echo one\nout.csv'
    );

    mocks.put.mockResolvedValueOnce({
      error: { code: ErrorCode.conflict, message: 'the file changed' },
      response: { status: 409 },
    });
    mocks.get.mockResolvedValueOnce({
      data: content,
      response: { status: 200 },
    });
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByRole('dialog', {
        name: '.gitignore changed on the server',
      })
    ).toBeVisible();
    expect(mocks.put).toHaveBeenLastCalledWith('/files/content', {
      params: { query: { remoteNode: 'local', path: '.gitignore' } },
      body: { content: 'echo one\nout.csv', hash: 'one' },
    });
  });

  it('names the namespace in the link to a skill', () => {
    const skill = 'skills/review/SKILL.md';
    readStatus((items) => [
      ...items,
      {
        itemId: skill,
        filePath: skill,
        displayName: skill,
        status: SyncStatus.modified,
        kind: SyncItemKind.skill,
      } as Item,
    ]);
    renderPage(`?item=${encodeURIComponent(skill)}`, WEATHER);

    expect(
      screen.getByRole('link', { name: 'Open the skill' })
    ).toHaveAttribute('href', '/skills/review?namespace=weather');
  });

  it('saves nothing on Ctrl+S while Diff hides the editor', async () => {
    const user = userEvent.setup();
    stubWide();
    renderPage(`?item=${encodeURIComponent(itemID)}`);
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    await user.type(
      await screen.findByRole('textbox', { name: itemID }),
      'echo mine'
    );

    await user.click(screen.getByRole('button', { name: 'Diff' }));
    await user.keyboard('{Control>}s{/Control}');

    expect(mocks.put).not.toHaveBeenCalled();
  });

  it('opens the moved file under All', async () => {
    const user = userEvent.setup();
    stubWide();
    const moved = 'scripts/b.sh';
    mocks.post.mockResolvedValue({ data: {} });
    mocks.mutateStatus.mockImplementation(async () => {
      readStatus((items) =>
        items.map((item) =>
          item.itemId === itemID
            ? ({
                ...item,
                itemId: moved,
                filePath: moved,
                displayName: moved,
              } as Item)
            : item
        )
      );
      return mocks.useQuery('/sync/status').data;
    });
    renderPage(`?tab=all&path=${encodeURIComponent(itemID)}`);

    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Move or rename' }));
    const dialog = await screen.findByRole('dialog', { name: 'Move Item' });
    await user.type(
      within(dialog).getByRole('textbox', { name: 'New Item ID' }),
      moved
    );
    await user.click(within(dialog).getByRole('button', { name: 'Move' }));

    await waitFor(() =>
      expect(
        within(screen.getByRole('region', { name: 'File' })).getByRole(
          'heading',
          { level: 2 }
        )
      ).toHaveTextContent(moved)
    );
  });

  it('keeps the file that the reader opens while the status after Move is read', async () => {
    const user = userEvent.setup();
    stubWide();
    addItem('a.sh', SyncStatus.modified);
    mocks.files = {
      entries: [
        { name: 'a.sh', type: 'file', size: 9, ignored: false },
        { name: 'b.sh', type: 'file', size: 9, ignored: false },
      ],
    };
    mocks.post.mockResolvedValue({ data: {} });
    const answer = holdStatus(renderPage('?tab=all&path=a.sh'));
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Move or rename' }));
    const dialog = await screen.findByRole('dialog', { name: 'Move Item' });
    await user.type(
      within(dialog).getByRole('textbox', { name: 'New Item ID' }),
      'c.sh'
    );
    await user.click(within(dialog).getByRole('button', { name: 'Move' }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());

    await user.click(screen.getByText('b.sh'));
    await user.type(
      await screen.findByRole('textbox', { name: 'b.sh' }),
      'echo mine'
    );
    await answer((items) =>
      items.map((item) =>
        item.itemId === 'a.sh'
          ? ({
              ...item,
              itemId: 'c.sh',
              filePath: 'c.sh',
              displayName: 'c.sh',
            } as Item)
          : item
      )
    );

    expect(screen.getByRole('textbox', { name: 'b.sh' })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it.each([
    ['All', 'tab=all&path=', '/files/content', 'path', 'textbox'],
    ['Changes', 'item=', '/sync/items/{itemId}/diff', 'itemId', 'heading'],
  ])(
    'shows the file before until the next one is read, under %s',
    async (_tab, search, request, param, role) => {
      const user = userEvent.setup();
      stubWide();
      addItem('first.sh', SyncStatus.modified);
      addItem('next.sh', SyncStatus.modified);
      const answer = mocks.useQuery.getMockImplementation()!;
      let read = false;
      mocks.useQuery.mockImplementation((path, init, ...rest) => {
        const { query, path: inPath } = init?.params ?? {};
        const asked = { ...query, ...inPath }[param];
        if (path !== request) return answer(path, init, ...rest);
        if (asked === 'next.sh' && !read) return { mutate: vi.fn() };
        // The text of the file, or its difference.
        const data = { ...mocks.content, itemId: asked, binary: true };
        return { data, mutate: vi.fn() };
      });
      const refresh = renderPage(
        `?${search}first.sh`,
        NO_NAMESPACES,
        <Link to={`/?${search}next.sh`}>Next</Link>
      );
      const pane = within(screen.getByRole('region', { name: 'File' }));
      await pane.findByRole(role, { name: 'first.sh' });

      await user.click(screen.getByRole('link', { name: 'Next' }));
      expect(shownFile()).toHaveTextContent('first.sh');
      expect(pane.queryByText(/Loading/)).not.toBeInTheDocument();
      expect(pane.queryByLabelText(/Loading/)).not.toBeInTheDocument();

      read = true;
      refresh();
      expect(shownFile()).toHaveTextContent('next.sh');
    }
  );

  it('asks before a link to the page opens another file', async () => {
    const user = userEvent.setup();
    stubWide();
    render(
      page('?tab=all&path=b.sh', NO_NAMESPACES, <Link to="/">Files</Link>)
    );
    await user.type(
      await screen.findByRole('textbox', { name: 'b.sh' }),
      'echo mine'
    );

    await user.click(screen.getByRole('link', { name: 'Files' }));

    const question = await screen.findByRole('dialog', {
      name: 'Leave without saving?',
    });
    await user.click(within(question).getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('textbox', { name: 'b.sh' })).toHaveValue(
      'echo one\necho mine'
    );
  });

  it('keeps the file that Changes shows when the status reorders', () => {
    const setWide = stubWide();
    const refresh = renderPage('');
    const shown = () =>
      within(screen.getByRole('region', { name: 'File' })).getByRole(
        'heading',
        { level: 2 }
      );
    expect(shown()).toHaveTextContent(itemID);

    // A conflict comes first in the list now.
    readStatus((items) => [
      ...items,
      {
        itemId: 'etl',
        filePath: 'etl.yaml',
        displayName: 'etl.yaml',
        status: SyncStatus.conflict,
        kind: SyncItemKind.dag,
      } as Item,
    ]);
    refresh();
    expect(shown()).toHaveTextContent(itemID);

    setWide(false);
    expect(screen.getByRole('dialog', { name: itemID })).toBeVisible();
  });

  it('asks about a draft when a new file opens, not before Add file', async () => {
    const user = userEvent.setup();
    stubWide();
    withoutSync();
    mocks.files = {
      entries: [
        { name: 'a.sh', type: 'file', size: 9, ignored: false },
        { name: 'b.sh', type: 'file', size: 9, ignored: false },
      ],
    };
    const withoutContent = mocks.useQuery.getMockImplementation()!;
    mocks.useQuery.mockImplementation((path: string) =>
      path === '/files/content'
        ? { data: mocks.content, mutate: vi.fn() }
        : withoutContent(path)
    );
    renderPage('?path=a.sh', WEATHER);
    await user.type(
      await screen.findByRole('textbox', { name: 'a.sh' }),
      'echo mine'
    );

    await user.click(screen.getByRole('button', { name: 'Add file' }));
    const adding = screen.getByRole('dialog', { name: 'Add file' });
    await user.click(within(adding).getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByText('b.sh'));

    expect(
      await screen.findByRole('dialog', { name: 'Leave without saving?' })
    ).toBeVisible();
  });

  it.each([
    [
      'a pull',
      '',
      async (user: ReturnType<typeof userEvent.setup>) =>
        user.click(screen.getByRole('button', { name: 'Pull' })),
    ],
    [
      'a discard',
      `?item=${encodeURIComponent(itemID)}`,
      async (user: ReturnType<typeof userEvent.setup>) => {
        await user.click(
          screen.getByRole('button', { name: 'Discard changes' })
        );
        await user.click(screen.getByRole('button', { name: 'Discard' }));
      },
    ],
    // It changes which files the folders grey out.
    [
      'a save of a .gitignore',
      '?tab=all&path=.gitignore',
      async (user: ReturnType<typeof userEvent.setup>) => {
        mocks.put.mockResolvedValue({
          data: { hash: 'two' },
          response: new Response(null, { status: 200 }),
        });
        await user.type(
          await screen.findByRole('textbox', { name: '.gitignore' }),
          'out.csv'
        );
        await user.click(screen.getByRole('button', { name: 'Save' }));
      },
    ],
  ])(
    'reads the open folders and file again after %s',
    async (_, search, run) => {
      const user = userEvent.setup();
      renderPage(search);

      await run(user);

      await waitFor(() => expect(mocks.mutate).toHaveBeenCalled());
      const [read] = mocks.mutate.mock.calls[0]!;
      expect(read(['', '/files', {}])).toBe(true);
      expect(read(['', '/files/content', {}])).toBe(true);
    }
  );

  it('reads no folder to show a supporting file under Changes', () => {
    renderPage(`?item=${encodeURIComponent(itemID)}`);

    expect(screen.getByRole('dialog', { name: itemID })).toBeVisible();
    expect(
      mocks.useQuery.mock.calls.filter(
        ([path, init]) => path === '/files' && init
      )
    ).toEqual([]);
  });

  it('adds no file where the files are read-only', async () => {
    const user = userEvent.setup();
    mocks.useQuery('/sync/config').data.pushEnabled = false;
    renderPage('');

    await user.click(screen.getByRole('tab', { name: 'All' }));

    expect(screen.getByRole('tree', { name: 'Files' })).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Add file' })
    ).not.toBeInTheDocument();
  });

  it('lets admins set up the git sync of a namespace without one', async () => {
    mocks.isAdmin = true;
    withoutSync();
    const user = userEvent.setup();
    renderPage('', WEATHER);

    expect(screen.getByText('Git sync is off for Weather')).toBeVisible();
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

    expect(screen.getByText('Git sync is off for Default')).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Set up Git sync' })
    ).toBeVisible();
  });

  it('lets admins set up git sync on a node that lists no namespaces', async () => {
    mocks.isAdmin = true;
    withoutSync();
    const user = userEvent.setup();
    renderPage('');

    expect(screen.getByText('Git sync is off for default')).toBeVisible();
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
