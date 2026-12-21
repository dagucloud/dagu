// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  SyncAuthConfigType,
  SyncConfigResponseSource,
  SyncGitHubAccountStatus,
  type components,
} from '@/api/v1/schema';
import { SyncSettingsDialog } from '../SyncSettingsDialog';

type SyncConfig = components['schemas']['SyncConfigResponse'];

const client = vi.hoisted(() => ({ PUT: vi.fn(), POST: vi.fn() }));
// The answer of each query by its path; an absent one is still loading.
const queries = vi.hoisted(
  () => ({}) as Record<string, { data?: unknown; error?: unknown }>
);

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
  useQuery: (path: string, init: unknown) =>
    init === null ? {} : { mutate: vi.fn(), ...queries[path] },
}));

const ACCOUNTS_PATH = '/sync/github-accounts';
const REPOSITORIES_PATH = '/sync/github-accounts/{accountId}/repositories';
const CONSOLE_URL = 'https://console.dagu.sh/settings/github';
const CONFIGURE_URL = 'https://github.com/settings/installations/7';
const INSTALL_URL = 'https://console.dagu.sh/settings/github/install?ws=w-1';

const ACME = {
  accountId: '42',
  login: 'acme',
  status: SyncGitHubAccountStatus.connected,
};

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

// Settings of a namespace never set up.
const UNSET: SyncConfig = {
  enabled: false,
  branch: '',
  source: SyncConfigResponseSource.settings,
};

function renderDialog(config: SyncConfig = STORED) {
  const onSaved = vi.fn();
  const onClose = vi.fn();
  const dialog = () => (
    <SyncSettingsDialog
      open
      config={config}
      configError={undefined}
      onRetry={vi.fn()}
      remoteNode="local"
      namespaceName="Weather"
      onClose={onClose}
      onSaved={onSaved}
    />
  );
  const { rerender } = render(dialog());
  // Renders the dialog again, with the queries' answers as they are now.
  const refresh = () => rerender(dialog());
  return { onSaved, onClose, refresh };
}

function sentBody() {
  return client.PUT.mock.calls[0]![1].body;
}

beforeEach(() => {
  vi.clearAllMocks();
  client.PUT.mockResolvedValue({ data: STORED });
  for (const path of Object.keys(queries)) delete queries[path];
  // Without Dagu Cloud, the form keeps to its token and SSH settings.
  queries[ACCOUNTS_PATH] = { data: { cloudConnected: false, accounts: [] } };
});

describe('SyncSettingsDialog', () => {
  it('keeps a stored token unless a new one is entered', async () => {
    const user = userEvent.setup();
    const { onSaved } = renderDialog();

    expect(screen.getByLabelText('Repository URL')).toHaveValue(
      STORED.repository
    );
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

  // A sync turned off keeps its settings, and the dialog opens on it only to
  // set the sync up again, so saving it turns the sync back on.
  it('turns a sync that is off back on', async () => {
    const user = userEvent.setup();
    const { onSaved } = renderDialog({ ...STORED, enabled: false });

    expect(
      screen.getByRole('switch', { name: 'Sync with a Git repository' })
    ).toBeChecked();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(sentBody()).toMatchObject({
      enabled: true,
      repository: STORED.repository,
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

  // A first setup folds the options most syncs leave alone, and a problem
  // in one of them unfolds them again on connect.
  it('unfolds the options to show a problem in one', async () => {
    const user = userEvent.setup();
    renderDialog(UNSET);

    const more = screen.getByRole('button', { name: 'More options' });
    expect(more).toHaveAttribute('aria-expanded', 'false');
    await user.click(more);
    await user.click(
      screen.getByRole('switch', {
        name: 'Pull from the repository on a schedule',
      })
    );
    await user.clear(screen.getByLabelText('Interval in seconds'));
    await user.click(more);
    await user.type(
      screen.getByLabelText('Repository URL'),
      'https://example.com/acme/dags.git'
    );
    await user.type(screen.getByLabelText('Token'), 'ghp_new');
    await user.click(screen.getByRole('button', { name: 'Connect' }));

    expect(
      await screen.findByText(
        'Enter a whole number of seconds from 1 to 31536000, which is one year.'
      )
    ).toBeVisible();
    await waitFor(() =>
      expect(screen.getByLabelText('Interval in seconds')).toHaveFocus()
    );
    expect(client.PUT).not.toHaveBeenCalled();
  });

  // A longer interval overflows the server's timer.
  it.each([
    [
      'status',
      { data: { success: true } },
      'The saved settings reach the repository.',
    ],
    [
      'alert',
      { data: { success: false, error: 'authentication required' } },
      'authentication required',
    ],
  ] as const)(
    'tests the saved settings and shows the answer as %s',
    async (role, answer, shown) => {
      client.POST.mockResolvedValue(answer);
      const user = userEvent.setup();
      renderDialog();

      await user.click(screen.getByRole('button', { name: 'Test connection' }));

      expect(client.POST).toHaveBeenCalledWith('/sync/test-connection', {
        params: { query: { remoteNode: 'local' } },
      });
      expect(await screen.findByRole(role)).toHaveTextContent(shown);
    }
  );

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
      error: { message: 'path weather is already synced by namespace ops' },
    });
    const user = userEvent.setup();
    const { onSaved, onClose } = renderDialog();

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'path weather is already synced by namespace ops'
    );
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByLabelText('Repository URL')).toHaveValue(
      STORED.repository
    );
  });

  // A first setup on a server connected to Dagu Cloud starts from GitHub
  // and publishes edits: the admin picks a repository of the account, the
  // branch follows it, and connecting adds the account to the namespace, able
  // to push, before saving the sync.
  it('sets up a sync with a GitHub account of Dagu Cloud', async () => {
    queries[ACCOUNTS_PATH] = {
      data: { cloudConnected: true, consoleUrl: CONSOLE_URL, accounts: [ACME] },
    };
    queries[REPOSITORIES_PATH] = {
      data: {
        repositories: [
          {
            fullName: 'acme/dags',
            url: 'https://github.com/acme/dags.git',
            defaultBranch: 'trunk',
            private: true,
          },
          {
            fullName: 'acme/tools',
            url: 'https://github.com/acme/tools.git',
            defaultBranch: 'main',
            private: false,
          },
        ],
      },
    };
    client.POST.mockResolvedValue({ data: { connection: 'github-acme' } });
    const user = userEvent.setup();
    const { onSaved } = renderDialog(UNSET);

    expect(
      screen.getByRole('button', { name: 'GitHub', pressed: true })
    ).toBeVisible();
    expect(
      screen.getByRole('switch', {
        name: 'Publish edits made in Dagu to the repository',
      })
    ).toBeChecked();
    await user.click(screen.getByRole('button', { name: 'Connect' }));
    expect(screen.getByText('Choose a repository.')).toBeVisible();

    await user.type(screen.getByLabelText('Repository'), 'dag');
    expect(screen.queryByText('acme/tools')).not.toBeInTheDocument();
    await user.click(screen.getByRole('radio', { name: /acme\/dags/ }));
    expect(screen.getByLabelText('Repository')).toHaveValue('acme/dags');
    expect(screen.getByText('acme/tools')).toBeVisible();
    expect(screen.getByLabelText('Branch')).toHaveValue('trunk');
    await user.click(screen.getByRole('button', { name: 'Connect' }));

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(client.POST).toHaveBeenCalledWith(
      '/sync/github-accounts/{accountId}/connection',
      {
        params: { path: { accountId: '42' }, query: { remoteNode: 'local' } },
        body: { write: true },
      }
    );
    expect(sentBody()).toMatchObject({
      repository: 'https://github.com/acme/dags.git',
      branch: 'trunk',
      pushEnabled: true,
      auth: { type: 'connection', connection: 'github-acme' },
    });
  });

  // With no GitHub account in the workspace, the form links one and saves
  // nothing. It asks for no choice, as there is none.
  it('links a GitHub account when the workspace has none', async () => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        installUrl: INSTALL_URL,
        accounts: [],
      },
    };
    const user = userEvent.setup();
    renderDialog(UNSET);

    expect(
      screen.getByRole('link', { name: 'Link a GitHub account' })
    ).toHaveAttribute('href', INSTALL_URL);
    await user.click(screen.getByRole('button', { name: 'Connect' }));
    expect(
      screen.getByText(/No GitHub account is linked to this workspace yet/)
    ).toBeVisible();
    expect(
      screen.queryByText('Choose a GitHub account.')
    ).not.toBeInTheDocument();
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PUT).not.toHaveBeenCalled();
  });

  it('links another GitHub account beside those of the workspace', () => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        installUrl: INSTALL_URL,
        accounts: [ACME],
      },
    };
    renderDialog(UNSET);

    expect(
      screen.getByRole('link', { name: 'Link another GitHub account' })
    ).toHaveAttribute('href', INSTALL_URL);
  });

  // Choosing the source shown again, or GitHub and then the Git URL, keeps
  // the Git URL's authentication.
  it('keeps the Git URL authentication across source changes', async () => {
    queries[ACCOUNTS_PATH] = {
      data: { cloudConnected: true, consoleUrl: CONSOLE_URL, accounts: [ACME] },
    };
    const user = userEvent.setup();
    renderDialog(UNSET);

    await user.click(screen.getByRole('button', { name: 'Git URL' }));
    await user.click(screen.getByRole('combobox', { name: 'Authentication' }));
    await user.click(screen.getByRole('option', { name: 'SSH key' }));
    await user.click(screen.getByRole('button', { name: 'Git URL' }));
    expect(screen.getByLabelText('SSH private key')).toBeVisible();

    await user.click(screen.getByRole('button', { name: 'GitHub' }));
    await user.click(screen.getByRole('button', { name: 'Git URL' }));
    expect(screen.getByLabelText('SSH private key')).toBeVisible();
  });

  // The repositories the GitHub App reaches change where the account's
  // owner chooses them: GitHub's settings of the app, when Dagu Cloud names
  // them, or else Dagu Console.
  it.each([
    ['GitHub', CONFIGURE_URL, 'Choose repositories on GitHub', CONFIGURE_URL],
    [
      'Dagu Console',
      undefined,
      'Choose repositories in Dagu Console',
      CONSOLE_URL,
    ],
  ])(
    'links to where the repositories are chosen: %s',
    (_, configureUrl, name, href) => {
      queries[ACCOUNTS_PATH] = {
        data: {
          cloudConnected: true,
          consoleUrl: CONSOLE_URL,
          accounts: [{ ...ACME, configureUrl }],
        },
      };
      queries[REPOSITORIES_PATH] = { data: { repositories: [] } };
      renderDialog(UNSET);

      expect(screen.getByRole('link', { name })).toHaveAttribute('href', href);
    }
  );

  // A save that keeps the saved connection, with no more access than it
  // has, or that turns the sync off, needs no answer from Dagu Cloud. A
  // sync turned off whose account has no connection keeps the stored one.
  it.each([
    ['keeps its connection', true, 'github-acme'],
    ['turns the sync off', false, 'github-acme'],
    ['turns off a sync whose connection is gone', false, undefined],
  ])('asks Dagu Cloud nothing for a save that %s', async (_, enabled, held) => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        accounts: [{ ...ACME, connection: held }],
      },
    };
    queries[REPOSITORIES_PATH] = {
      data: {
        repositories: [
          {
            fullName: 'acme/dags',
            url: 'https://github.com/acme/dags.git',
            defaultBranch: 'main',
            private: false,
          },
        ],
      },
    };
    const user = userEvent.setup();
    const { onSaved } = renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    if (!enabled) {
      await user.click(
        screen.getByRole('switch', { name: 'Sync with a Git repository' })
      );
    }
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(client.POST).not.toHaveBeenCalled();
    expect(sentBody()).toMatchObject({ enabled, auth: { type: 'connection' } });
    expect(sentBody().auth.connection).toBe(held);
  });

  // Another account reaches other repositories, so picking one drops the
  // repository of the account before it.
  it('asks for a repository of the account picked', async () => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        accounts: [
          { ...ACME, connection: 'github-acme' },
          {
            accountId: '7',
            login: 'globex',
            status: SyncGitHubAccountStatus.connected,
          },
        ],
      },
    };
    queries[REPOSITORIES_PATH] = { data: { repositories: [] } };
    const user = userEvent.setup();
    renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    await user.click(screen.getByRole('combobox', { name: 'GitHub account' }));
    await user.click(screen.getByRole('option', { name: 'globex' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(screen.getByText('Choose a repository.')).toBeVisible();
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PUT).not.toHaveBeenCalled();
  });

  it('keeps the authentication in use when the accounts arrive', async () => {
    delete queries[ACCOUNTS_PATH];
    const user = userEvent.setup();
    const { refresh } = renderDialog(UNSET);

    await user.type(
      screen.getByLabelText('Repository URL'),
      'https://example.com/acme/dags.git'
    );
    queries[ACCOUNTS_PATH] = {
      data: { cloudConnected: true, consoleUrl: CONSOLE_URL, accounts: [ACME] },
    };
    refresh();

    expect(screen.getByLabelText('Repository URL')).toHaveValue(
      'https://example.com/acme/dags.git'
    );
    expect(screen.getByLabelText('Token')).toBeVisible();
  });

  it('asks again for an account picked that is gone', async () => {
    const globex = {
      accountId: '7',
      login: 'globex',
      status: SyncGitHubAccountStatus.connected,
    };
    const acme = { ...ACME, connection: 'github-acme' };
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        accounts: [acme, globex],
      },
    };
    queries[REPOSITORIES_PATH] = { data: { repositories: [] } };
    const user = userEvent.setup();
    const { refresh } = renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    await user.click(screen.getByRole('combobox', { name: 'GitHub account' }));
    await user.click(screen.getByRole('option', { name: 'globex' }));
    queries[ACCOUNTS_PATH] = {
      data: { cloudConnected: true, consoleUrl: CONSOLE_URL, accounts: [acme] },
    };
    refresh();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(screen.getByText('Choose a GitHub account.')).toBeVisible();
    expect(client.PUT).not.toHaveBeenCalled();
  });

  // Dagu Cloud's accounts are needed only to pick another account or to
  // push where the saved sync did not.
  it('saves a sync that keeps its connection without the accounts', async () => {
    queries[ACCOUNTS_PATH] = {
      error: { status: 502, message: 'Dagu Cloud did not answer' },
    };
    const user = userEvent.setup();
    renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    await user.click(screen.getByRole('button', { name: 'Try again' }));
    expect(client.PUT).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(client.PUT).toHaveBeenCalled());
    expect(client.POST).not.toHaveBeenCalled();
    expect(sentBody().auth).toEqual({
      type: 'connection',
      connection: 'github-acme',
    });
  });

  // The repository box names the repository the sync uses, also when the
  // admin filters the list and picks that same repository again.
  it('names the picked repository in the repository box', async () => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        accounts: [{ ...ACME, connection: 'github-acme' }],
      },
    };
    queries[REPOSITORIES_PATH] = {
      data: {
        repositories: [
          {
            fullName: 'acme/dags',
            url: 'https://github.com/acme/dags.git',
            defaultBranch: 'main',
            private: false,
          },
          {
            fullName: 'acme/tools',
            url: 'https://github.com/acme/tools.git',
            defaultBranch: 'main',
            private: false,
          },
        ],
      },
    };
    const user = userEvent.setup();
    renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    const box = screen.getByLabelText('Repository');
    expect(box).toHaveValue('acme/dags');
    await user.clear(box);
    await user.type(box, 'dag');
    expect(screen.queryByText('acme/tools')).not.toBeInTheDocument();
    await user.click(screen.getByRole('radio', { name: /acme\/dags/ }));
    expect(box).toHaveValue('acme/dags');
    expect(screen.getByText('acme/tools')).toBeVisible();
  });

  // A sync that leaves its GitHub account for a token stops naming the
  // namespace's connection.
  it('drops the connection of a sync that moves to a token', async () => {
    queries[ACCOUNTS_PATH] = {
      data: {
        cloudConnected: true,
        consoleUrl: CONSOLE_URL,
        accounts: [{ ...ACME, connection: 'github-acme' }],
      },
    };
    queries[REPOSITORIES_PATH] = {
      data: {
        repositories: [
          {
            fullName: 'acme/dags',
            url: 'https://github.com/acme/dags.git',
            defaultBranch: 'main',
            private: false,
          },
        ],
      },
    };
    const user = userEvent.setup();
    renderDialog({
      ...STORED,
      auth: { type: SyncAuthConfigType.connection, connection: 'github-acme' },
    });

    expect(screen.getByRole('radio', { name: /acme\/dags/ })).toBeChecked();
    await user.click(screen.getByRole('button', { name: 'Git URL' }));
    await user.type(screen.getByLabelText('Token'), 'ghp_new');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(client.PUT).toHaveBeenCalled());
    expect(client.POST).not.toHaveBeenCalled();
    expect(sentBody().auth).toEqual({
      type: 'token',
      connection: '',
      token: 'ghp_new',
    });
  });
});
