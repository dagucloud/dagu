// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';
import { NotificationEventType } from '@/api/v1/schema';
import { hasUnsavedEdits } from '@/lib/unsavedEdits';

vi.hoisted(() => {
  vi.stubGlobal('getConfig', () => ({
    apiURL: '/api/v1',
    authMode: 'builtin',
  }));
});

const mocks = vi.hoisted(() => ({
  canManageCommandChannels: true,
  commandChannelsEnabled: true,
  connectionsEnabled: false,
  isAdmin: false,
  namespacesEnabled: false,
  useQuery: vi.fn(),
  client: {
    PUT: vi.fn(),
    POST: vi.fn(),
    DELETE: vi.fn(),
  },
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => mocks.client,
  useQuery: mocks.useQuery,
}));

vi.mock('@/contexts/AuthContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/contexts/AuthContext')>()),
  useCanManageCommandChannels: () => mocks.canManageCommandChannels,
  useCanChangeNotificationChannels: () =>
    !mocks.namespacesEnabled || mocks.isAdmin,
  useCommandChannelsEnabled: () => mocks.commandChannelsEnabled,
  useIsAdmin: () => mocks.isAdmin,
}));

vi.mock('@/hooks/useConnectionAttention', () => ({
  useConnectionAttention: () => ({
    needsReconnect: 0,
    refreshTokenExpiring: 0,
    workspaces: [],
  }),
}));

vi.mock('@/components/CloudAlerts', () => ({
  CloudAlerts: () => <p>Dagu Cloud alerts</p>,
}));

import NotificationsPage, {
  NotificationChannelsPage,
  NotificationRulesPage,
} from '..';

Object.defineProperty(HTMLElement.prototype, 'hasPointerCapture', {
  configurable: true,
  value: () => false,
});

// Wraps node in the config that the pages read.
function withConfig(node: React.ReactNode) {
  return (
    <ConfigContext.Provider
      value={{ connectionsEnabled: mocks.connectionsEnabled } as Config}
    >
      {node}
    </ConfigContext.Provider>
  );
}

function renderPage() {
  const setTitle = vi.fn();

  render(
    <MemoryRouter>
      <AppBarContext.Provider value={{ setTitle } as never}>
        <NotificationsPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );

  return { setTitle };
}

function renderChannelsPage(
  settings: object,
  channels: object[] = [],
  remoteNode = 'local',
  // Answers the other paths, such as the notification connection's.
  extra: Record<string, object> = {}
) {
  const settingsQuery = {
    data: settings,
    error: undefined,
    isLoading: false,
    mutate: vi.fn(),
  };
  const channelsQuery = {
    data: { channels },
    error: undefined,
    isLoading: false,
    mutate: vi.fn(),
  };
  mocks.useQuery.mockImplementation((path: string) =>
    path === '/notification-settings'
      ? settingsQuery
      : (extra[path] ?? channelsQuery)
  );

  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={
          {
            setTitle: vi.fn(),
            selectedRemoteNode: remoteNode,
          } as never
        }
      >
        {withConfig(<NotificationChannelsPage />)}
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

function renderRulesPage(
  extraChannels: object[] = [],
  events = [
    NotificationEventType.dag_run_aborted,
    NotificationEventType.dag_run_rejected,
  ],
  workspaceName?: string
) {
  const queries: Record<string, object> = {
    '/notification-channels': {
      channels: [
        { id: 'slack', name: 'slack-test', type: 'slack', enabled: true },
        ...extraChannels,
      ],
    },
    '/notification-routes/workspaces/{workspaceName}': {
      enabled: true,
      inheritGlobal: true,
      routes: [],
    },
    '/notification-routes/global': {
      enabled: true,
      inheritGlobal: true,
      routes: [
        {
          id: 'route',
          channelId: 'slack',
          enabled: true,
          events,
        },
      ],
    },
  };
  const savedQueries = new Map<string, object>();
  mocks.useQuery.mockImplementation((path: string, init: object) => {
    const key = JSON.stringify([path, init]);
    return {
      data: savedQueries.get(key) ?? queries[path],
      isLoading: false,
      mutate: vi.fn((data: object) => savedQueries.set(key, data)),
    };
  });

  const page = (workspaceName?: string, remoteNode = 'local') => (
    <MemoryRouter>
      <ConfigContext.Provider
        value={{ connectionsEnabled: mocks.connectionsEnabled } as Config}
      >
        <AppBarContext.Provider
          value={
            {
              setTitle: vi.fn(),
              selectedRemoteNode: remoteNode,
              workspaceSelection: workspaceName
                ? { kind: 'workspace', workspace: workspaceName }
                : { kind: 'all' },
            } as never
          }
        >
          <NamespaceContext.Provider value={namespaceContext()}>
            <NotificationRulesPage />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
  const view = render(page(workspaceName));
  return {
    changeScope: (workspaceName?: string, remoteNode = 'local') =>
      view.rerender(page(workspaceName, remoteNode)),
  };
}

// The namespace state of the selected node: namespaces on, with payments
// selected, when mocks.namespacesEnabled is set.
function namespaceContext(): NamespaceContextValue {
  return {
    enabled: mocks.namespacesEnabled,
    namespaces: [{ name: 'payments', displayName: 'Payments' } as Namespace],
    loaded: true,
    error: null,
    namespace: mocks.namespacesEnabled ? 'payments' : '',
    selectNamespace: () => undefined,
    refresh: () => undefined,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.canManageCommandChannels = true;
  mocks.commandChannelsEnabled = true;
  mocks.connectionsEnabled = false;
  mocks.namespacesEnabled = false;
  mocks.client.PUT.mockImplementation(
    async (_path: string, { body }: { body: object }) => ({ data: body })
  );
});

describe('NotificationsPage', () => {
  it('renders notification links by section', () => {
    const { setTitle } = renderPage();

    expect(
      screen.getByRole('heading', { name: /^notifications$/i })
    ).toBeVisible();
    const rulesLink = screen.getByRole('link', { name: /^rules/i });
    const channelsLink = screen.getByRole('link', { name: /^channels/i });
    expect(rulesLink).toHaveAttribute('href', '/notification-rules');
    expect(channelsLink).toHaveAttribute('href', '/notification-channels');
    expect(
      rulesLink.compareDocumentPosition(channelsLink) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(
      screen.getByText('Set Global defaults and workspace overrides.')
    ).toBeVisible();
    expect(
      screen.getByText(
        'Manage Slack, email, webhook, Telegram, and local command destinations.'
      )
    ).toBeVisible();
    expect(setTitle).toHaveBeenCalledWith('Notifications');
  });
});

describe('NotificationChannelsPage', () => {
  const slackChannel = {
    id: 'slack',
    name: 'slack-test',
    type: 'slack',
    enabled: true,
    slack: {
      webhookUrlConfigured: true,
      webhookUrlPreview: 'https://hooks.slack.com/services/***',
    },
  };

  it('keeps a pending channel save on its original remote node', async () => {
    const user = userEvent.setup();
    let completeSave!: (response: object) => void;
    mocks.client.POST.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          completeSave = resolve;
        })
    );
    const settingsQuery = { data: {}, isLoading: false, mutate: vi.fn() };
    const channelsQuery = {
      data: { channels: [] },
      isLoading: false,
      mutate: vi.fn(),
    };
    mocks.useQuery.mockImplementation((path: string) =>
      path === '/notification-settings' ? settingsQuery : channelsQuery
    );
    const page = (remoteNode: string) => (
      <MemoryRouter>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: remoteNode } as never}
        >
          {withConfig(<NotificationChannelsPage />)}
        </AppBarContext.Provider>
      </MemoryRouter>
    );
    const view = render(page('local'));
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    const editor = screen.getByRole('dialog');
    await user.click(within(editor).getByLabelText('Channel name'));
    await user.paste('Local alerts');
    await user.click(within(editor).getByLabelText('Slack webhook URL'));
    await user.paste('https://hooks.slack.com/services/test');
    await user.click(
      within(editor).getByRole('button', { name: 'Create channel' })
    );
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-channels',
      expect.objectContaining({
        params: { query: { remoteNode: 'local' } },
      })
    );

    view.rerender(page('remote'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await act(async () => {
      completeSave({ data: { ...slackChannel, name: 'Local alerts' } });
    });
    expect(
      screen.queryByRole('listitem', { name: 'Local alerts' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Add channel' })).toBeEnabled();
  });

  it('searches saved channels by name and provider', async () => {
    const user = userEvent.setup();
    renderChannelsPage({}, [
      slackChannel,
      {
        id: 'email',
        name: 'Ops email',
        type: 'email',
        enabled: false,
        email: { to: ['ops@example.com'] },
      },
    ]);
    const search = screen.getByRole('searchbox', { name: 'Search channels' });
    await user.type(search, 'SLACK');
    expect(screen.getByRole('listitem', { name: 'slack-test' })).toBeVisible();
    expect(
      screen.queryByRole('listitem', { name: 'Ops email' })
    ).not.toBeInTheDocument();
    await user.clear(search);
    await user.type(search, 'unknown');
    expect(screen.getByText('No matching channels')).toBeVisible();
    await user.clear(search);
    expect(screen.getByRole('listitem', { name: 'Ops email' })).toBeVisible();
  });

  it('edits one channel and preserves its saved secret', async () => {
    const user = userEvent.setup();
    mocks.client.PUT.mockResolvedValue({
      data: { ...slackChannel, name: 'Production alerts' },
    });
    renderChannelsPage({}, [slackChannel]);
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    const dialog = within(screen.getByRole('dialog'));
    await user.clear(dialog.getByLabelText('Channel name'));
    await user.type(dialog.getByLabelText('Channel name'), 'Production alerts');
    await user.click(dialog.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenCalledWith(
      '/notification-channels/{channelId}',
      expect.objectContaining({
        params: {
          path: { channelId: 'slack' },
          query: { remoteNode: 'local' },
        },
        body: expect.objectContaining({
          name: 'Production alerts',
          slack: expect.objectContaining({ webhookUrl: undefined }),
        }),
      })
    );
    expect(
      await screen.findByRole('listitem', { name: 'Production alerts' })
    ).toBeVisible();
  });

  it('cancels channel edits and creation without saving', async () => {
    const user = userEvent.setup();
    renderChannelsPage({}, [slackChannel]);
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    await user.clear(screen.getByLabelText('Channel name'));
    await user.type(screen.getByLabelText('Channel name'), 'Unsaved name');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    expect(screen.getByLabelText('Channel name')).toHaveValue('slack-test');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getAllByRole('listitem')).toHaveLength(1);
    expect(mocks.client.PUT).not.toHaveBeenCalled();
    expect(mocks.client.POST).not.toHaveBeenCalled();
  });

  it('creates a local command channel', async () => {
    const user = userEvent.setup();
    const command =
      'notify-send "Dagu" "DAG $DAG_NAME finished with status $STATUS"';
    mocks.client.POST.mockResolvedValue({
      data: {
        id: 'command',
        name: 'Desktop',
        type: 'command',
        enabled: true,
        command: { command },
      },
    });
    renderChannelsPage({});
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByLabelText('Provider'));
    await user.click(screen.getByRole('option', { name: 'Local command' }));
    const editor = within(screen.getByRole('dialog'));
    await user.clear(editor.getByLabelText('Channel name'));
    await user.paste('Desktop');
    await user.click(editor.getByLabelText('Command'));
    await user.paste(command);
    await user.click(editor.getByRole('button', { name: 'Create channel' }));
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-channels',
      expect.objectContaining({
        body: expect.objectContaining({
          type: 'command',
          name: 'Desktop',
          command: { command },
        }),
      })
    );
    expect(
      await screen.findByRole('listitem', { name: 'Desktop' })
    ).toBeVisible();
  });

  it('hides the command provider without permission', async () => {
    const user = userEvent.setup();
    mocks.canManageCommandChannels = false;
    renderChannelsPage({});
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByLabelText('Provider'));
    expect(screen.getByRole('option', { name: 'Slack' })).toBeVisible();
    expect(screen.queryByRole('option', { name: 'Local command' })).toBeNull();
  });

  // A remote node checks its own permissions, so this server's settings do
  // not hide the provider there.
  it('offers the command provider on a remote node', async () => {
    const user = userEvent.setup();
    mocks.canManageCommandChannels = false;
    mocks.commandChannelsEnabled = false;
    renderChannelsPage({}, [], 'edge');
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByLabelText('Provider'));
    expect(screen.getByRole('option', { name: 'Local command' })).toBeVisible();
  });

  it('needs a command before creating a local command channel', async () => {
    const user = userEvent.setup();
    renderChannelsPage({});
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByLabelText('Provider'));
    await user.click(screen.getByRole('option', { name: 'Local command' }));
    const editor = within(screen.getByRole('dialog'));
    expect(editor.getByLabelText('Channel name')).toHaveValue('Local command');
    const create = editor.getByRole('button', { name: 'Create channel' });
    expect(create).toBeDisabled();
    await user.click(editor.getByLabelText('Command'));
    await user.paste('exit 0');
    expect(create).toBeEnabled();
  });

  it.each([
    {
      name: 'admins on a server that runs commands',
      canManage: true,
      enabled: true,
      reason: undefined,
    },
    {
      name: 'anyone on a remote node, which checks its own permissions',
      canManage: false,
      enabled: false,
      remoteNode: 'edge',
      reason: undefined,
    },
    {
      name: 'other roles',
      canManage: false,
      enabled: true,
      reason: 'Only admins can change or test local command channels.',
    },
    {
      name: 'a server that does not run commands',
      canManage: false,
      enabled: false,
      reason:
        'This server does not run local commands. Enable permissions.write_dags and permissions.run_dags to deliver to this channel.',
    },
  ])(
    'shows a local command channel to $name',
    ({ canManage, enabled, remoteNode, reason }) => {
      mocks.canManageCommandChannels = canManage;
      mocks.commandChannelsEnabled = enabled;
      renderChannelsPage(
        {},
        [
          {
            id: 'command',
            name: 'Desktop',
            type: 'command',
            enabled: true,
            command: { command: 'notify-send "Dagu" "$DAG_NAME"\necho sent' },
          },
        ],
        remoteNode
      );
      const row = within(screen.getByRole('listitem', { name: 'Desktop' }));
      // The row lists only the first line of the command.
      expect(
        row.getByText('Local command · notify-send "Dagu" "$DAG_NAME"')
      ).toBeVisible();
      const controls = [
        row.getByRole('switch', { name: 'Toggle Desktop' }),
        row.getByRole('button', { name: 'Test' }),
        row.getByRole('button', { name: 'Edit' }),
      ];
      if (reason) {
        expect(row.getByText(reason)).toBeVisible();
        controls.forEach((control) => expect(control).toBeDisabled());
      } else {
        controls.forEach((control) => expect(control).toBeEnabled());
      }
    }
  );

  it('creates a channel with the selected provider', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValue({ data: slackChannel });
    renderChannelsPage({});
    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.click(screen.getByLabelText('Provider'));
    await user.click(screen.getByRole('option', { name: 'Slack' }));
    const editor = within(screen.getByRole('dialog'));
    await user.clear(editor.getByLabelText('Channel name'));
    await user.paste('slack-test');
    await user.click(editor.getByLabelText('Slack webhook URL'));
    await user.paste('https://hooks.slack.com/services/test');
    await user.click(editor.getByRole('button', { name: 'Create channel' }));
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-channels',
      expect.objectContaining({
        body: expect.objectContaining({
          type: 'slack',
          name: 'slack-test',
          slack: expect.objectContaining({
            webhookUrl: 'https://hooks.slack.com/services/test',
          }),
        }),
      })
    );
    expect(
      await screen.findByRole('listitem', { name: 'slack-test' })
    ).toBeVisible();
  });

  it('keeps edits and reports save failures inside the editor', async () => {
    const user = userEvent.setup();
    mocks.client.PUT.mockResolvedValue({ error: { message: 'Save failed' } });
    renderChannelsPage({}, [slackChannel]);
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    await user.type(screen.getByLabelText('Channel name'), '-new');
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(
      await within(screen.getByRole('dialog')).findByRole('alert')
    ).toHaveTextContent('Save failed');
    expect(screen.getByLabelText('Channel name')).toHaveValue('slack-test-new');
  });

  it('persists toggles and keeps the saved state when a toggle fails', async () => {
    const user = userEvent.setup();
    mocks.client.PUT.mockResolvedValueOnce({
      data: { ...slackChannel, enabled: false },
    }).mockResolvedValueOnce({ error: { message: 'Toggle failed' } });
    renderChannelsPage({}, [slackChannel]);
    const toggle = screen.getByRole('switch', { name: 'Toggle slack-test' });
    await user.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    await user.click(toggle);
    expect(await screen.findByRole('alert')).toHaveTextContent('Toggle failed');
    expect(toggle).not.toBeChecked();
  });

  it('tests a disabled channel and shows delivery feedback', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValueOnce({
      data: { results: [{ delivered: true }] },
    }).mockResolvedValueOnce({
      data: {
        results: [{ delivered: false, error: 'Destination unavailable' }],
      },
    });
    renderChannelsPage({}, [{ ...slackChannel, enabled: false }]);
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText('Test delivered')).toBeVisible();
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-channels/{channelId}/test',
      {
        params: {
          path: { channelId: 'slack' },
          query: { remoteNode: 'local' },
        },
      }
    );
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Destination unavailable'
    );
  });

  it('deletes only the selected channel after confirmation', async () => {
    const user = userEvent.setup();
    mocks.client.DELETE.mockResolvedValue({});
    renderChannelsPage({}, [slackChannel]);
    await user.click(
      screen.getByRole('button', { name: 'Channel actions for slack-test' })
    );
    await user.click(screen.getByRole('menuitem', { name: 'Delete channel' }));
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: 'Delete',
      })
    );
    expect(mocks.client.DELETE).toHaveBeenCalledWith(
      '/notification-channels/{channelId}',
      {
        params: {
          path: { channelId: 'slack' },
          query: { remoteNode: 'local' },
        },
      }
    );
    expect(await screen.findByText('No channels configured.')).toBeVisible();
  });

  it('cancels email delivery edits and saves only the configured sender', async () => {
    const user = userEvent.setup();
    const settings = {
      smtp: { host: 'smtp.example.com', port: '587', passwordConfigured: true },
    };
    mocks.client.PUT.mockResolvedValue({ data: settings });
    renderChannelsPage(settings);
    await user.click(screen.getByRole('button', { name: 'Configure' }));
    await user.clear(screen.getByPlaceholderText('SMTP host'));
    await user.type(
      screen.getByPlaceholderText('SMTP host'),
      'unsaved.example.com'
    );
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByRole('button', { name: 'Configure' }));
    expect(screen.getByPlaceholderText('SMTP host')).toHaveValue(
      'smtp.example.com'
    );
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenCalledWith(
      '/notification-settings',
      expect.objectContaining({
        body: {
          smtp: expect.objectContaining({
            host: 'smtp.example.com',
            password: undefined,
          }),
        },
      })
    );
    expect(await screen.findByText('Email delivery saved')).toBeVisible();
  });

  it('blocks channel controls when delivery is unavailable', () => {
    mocks.useQuery.mockReturnValue({
      data: undefined,
      error: new Error('Notification delivery is unavailable'),
      isLoading: false,
      mutate: vi.fn(),
    });

    render(
      <MemoryRouter>
        <AppBarContext.Provider value={{ setTitle: vi.fn() } as never}>
          {withConfig(<NotificationChannelsPage />)}
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText('Notification delivery is unavailable')
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /^save$/i })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /add channel/i })
    ).not.toBeInTheDocument();
  });

  it('preserves the configured password indicator when toggling authentication modes', async () => {
    const user = userEvent.setup();
    renderChannelsPage({
      smtp: {
        host: 'smtp.example.com',
        port: '587',
        username: 'sender@example.com',
        passwordConfigured: true,
      },
    });

    await user.click(screen.getByRole('button', { name: 'Configure' }));
    expect(screen.getByPlaceholderText('Password configured')).toBeVisible();

    await user.click(screen.getByLabelText('SMTP authentication'));
    await user.click(screen.getByRole('option', { name: 'OAuth 2.0' }));
    await user.click(screen.getByLabelText('SMTP authentication'));
    await user.click(screen.getByRole('option', { name: 'Password' }));

    expect(screen.getByPlaceholderText('Password configured')).toBeVisible();
  });

  it('preserves configured OAuth indicators when toggling authentication modes', async () => {
    const user = userEvent.setup();
    renderChannelsPage({
      smtp: {
        host: 'smtp.office365.com',
        port: '587',
        username: 'sender@example.com',
        oauth: {
          provider: 'microsoft',
          tenantId: 'tenant',
          clientId: 'client',
          clientSecretConfigured: true,
          refreshTokenConfigured: false,
          serviceAccountJsonConfigured: false,
        },
      },
    });

    await user.click(screen.getByRole('button', { name: 'Configure' }));
    expect(
      screen.getByPlaceholderText('Client secret configured')
    ).toBeVisible();

    await user.click(screen.getByLabelText('SMTP authentication'));
    await user.click(screen.getByRole('option', { name: 'Password' }));
    await user.click(screen.getByLabelText('SMTP authentication'));
    await user.click(screen.getByRole('option', { name: 'OAuth 2.0' }));

    expect(
      screen.getByPlaceholderText('Client secret configured')
    ).toBeVisible();
  });

  it('keeps typed OAuth secrets when identity fields change', async () => {
    const user = userEvent.setup();
    renderChannelsPage({});
    await user.click(screen.getByRole('button', { name: 'Configure' }));

    await user.click(screen.getByLabelText('SMTP authentication'));
    await user.click(screen.getByRole('option', { name: 'OAuth 2.0' }));

    const clientSecret = screen.getByPlaceholderText('Client secret');
    await user.type(clientSecret, 'typed-secret');
    await user.type(
      screen.getByPlaceholderText('Microsoft tenant ID'),
      'tenant'
    );
    await user.type(screen.getByPlaceholderText('Client ID'), 'client');
    await user.type(
      screen.getByPlaceholderText('Sender mailbox'),
      'sender@example.com'
    );

    expect(clientSecret).toHaveValue('typed-secret');
  });
});

describe('Notification connection', () => {
  const connectionSMTP = {
    smtp: {
      host: 'smtp.example.com',
      port: '587',
      username: 'ops@example.com',
      from: 'ops@example.com',
      connection: true,
      passwordConfigured: false,
    },
  };
  const connection = {
    name: 'notifications',
    workspace: '',
    provider: 'oauth2',
    app: 'app-1',
    grant: 'authorization_code',
    services: [],
    scopes: ['mail'],
    boundHosts: ['smtp.example.com'],
    allowTokenExport: false,
    status: 'needs_reconnect',
    grantedScopes: [],
    createdAt: '2026-12-01T00:00:00Z',
    updatedAt: '2026-12-01T00:00:00Z',
  };
  const query = (data: object | undefined, error?: object) => ({
    data,
    error,
    isLoading: false,
    mutate: vi.fn(),
  });
  const mailApp = {
    id: 'app-1',
    name: 'mail',
    provider: 'oauth2',
    kind: 'byo',
    status: 'ok',
    clientType: 'desktop',
    clientId: 'client',
    endpoints: { authorizeUrl: 'https://auth.example.com/authorize' },
  };
  const providers = query({
    providers: [],
    redirects: [
      {
        mode: 'paste',
        clientType: 'desktop',
        redirectUri: 'http://127.0.0.1:1/oauth/callback',
      },
    ],
  });

  beforeEach(() => {
    mocks.connectionsEnabled = true;
    mocks.isAdmin = false;
  });

  it('keeps the connection when it saves email delivery', async () => {
    const user = userEvent.setup();
    mocks.client.PUT.mockResolvedValue({ data: connectionSMTP });
    renderChannelsPage(connectionSMTP, [], 'local', {
      '/notification-settings/connection': query(connection),
    });
    await user.click(screen.getByRole('button', { name: 'Configure' }));
    expect(screen.queryByPlaceholderText('Password')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenCalledWith(
      '/notification-settings',
      expect.objectContaining({
        body: {
          smtp: {
            host: 'smtp.example.com',
            port: '587',
            username: 'ops@example.com',
            from: 'ops@example.com',
            connection: true,
          },
        },
      })
    );
  });

  it('shows its status and removes it after confirmation', async () => {
    const user = userEvent.setup();
    mocks.client.DELETE.mockResolvedValue({});
    const connectionQuery = query(connection);
    connectionQuery.mutate.mockImplementation(async () => {
      Object.assign(connectionQuery, { error: { status: 404 } });
    });
    renderChannelsPage(connectionSMTP, [], 'local', {
      '/notification-settings/connection': connectionQuery,
      '/oauth-apps': query({ apps: [mailApp] }),
      '/connection-providers': providers,
    });
    const panel = screen.getByRole('region', {
      name: 'Notification connection',
    });
    expect(within(panel).getByText('Needs reconnect')).toBeVisible();
    await user.click(within(panel).getByRole('button', { name: 'Remove' }));
    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText(/Remove the notification connection\?/)
    ).toBeVisible();
    await user.click(within(dialog).getByRole('button', { name: 'Remove' }));
    await waitFor(() =>
      expect(mocks.client.DELETE).toHaveBeenCalledWith(
        '/notification-settings/connection',
        { params: { query: { remoteNode: 'local' } } }
      )
    );
    expect(
      await within(panel).findByText(/No notification connection yet/)
    ).toBeVisible();
    expect(within(panel).queryByText('Needs reconnect')).toBeNull();
  });

  // Only an admin may fetch a client credentials token.
  it('offers the token fetch of a client credentials connection to admins', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValue({ data: connection });
    const clientCredentials = {
      '/notification-settings/connection': query({
        ...connection,
        grant: 'client_credentials',
      }),
    };
    renderChannelsPage(connectionSMTP, [], 'local', clientCredentials);
    expect(
      screen.queryByRole('button', { name: 'Reconnect' })
    ).not.toBeInTheDocument();
    cleanup();

    mocks.isAdmin = true;
    renderChannelsPage(connectionSMTP, [], 'local', clientCredentials);
    await user.click(screen.getByRole('button', { name: 'Reconnect' }));
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-settings/connection/token',
      { params: { query: { remoteNode: 'local' } } }
    );
  });

  it('starts a connect on the notification connection’s own path', async () => {
    const user = userEvent.setup();
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    onTestFinished(() => open.mockRestore());
    mocks.client.POST.mockResolvedValue({
      data: {
        session: 'session-1',
        authorizationUrl: 'https://auth.example.com/authorize?state=x',
        mode: 'paste',
        redirectUri: 'http://127.0.0.1:1/oauth/callback',
        clientId: 'client',
        expiresAt: '2026-12-01T00:10:00Z',
      },
    });
    renderChannelsPage(connectionSMTP, [], 'local', {
      '/notification-settings/connection': query({
        ...connection,
        status: 'pending',
      }),
      '/connection-providers': providers,
      '/oauth-apps/{appId}': query(mailApp),
    });
    await user.click(screen.getByRole('button', { name: 'Connect' }));
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Open sign-in',
      })
    );
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-settings/connection/authorization',
      { params: { query: { remoteNode: 'local' } }, body: {} }
    );
  });

  // A connection that the settings no longer use still shows, so it can be
  // fixed or removed without switching modes.
  it('shows a connection that the settings do not use', () => {
    renderChannelsPage(
      {
        smtp: {
          host: 'smtp.example.com',
          port: '587',
          passwordConfigured: true,
        },
      },
      [],
      'local',
      { '/notification-settings/connection': query(connection) }
    );
    expect(
      screen.getByRole('region', { name: 'Notification connection' })
    ).toBeVisible();
  });

  // The read may fail on a connection that password settings no longer
  // use, so its failure shows there too.
  it('shows a failed read with a retry', async () => {
    const user = userEvent.setup();
    const failed = query(undefined, { status: 500, message: 'boom' });
    renderChannelsPage(
      {
        smtp: {
          host: 'smtp.example.com',
          port: '587',
          passwordConfigured: true,
        },
      },
      [],
      'local',
      { '/notification-settings/connection': failed }
    );
    const alert = screen.getByRole('alert');
    expect(alert).toHaveTextContent("Couldn't load the connection.");
    await user.click(within(alert).getByRole('button', { name: 'Retry' }));
    expect(failed.mutate).toHaveBeenCalled();
  });

  it('creates it on an oauth2 app bound to the SMTP host', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValue({ data: connection });
    renderChannelsPage(connectionSMTP, [], 'local', {
      '/notification-settings/connection': query(undefined, { status: 404 }),
      '/oauth-apps': query({
        apps: [
          mailApp,
          { ...mailApp, id: 'app-2', name: 'google', provider: 'google' },
          { ...mailApp, id: 'app-3', name: 'invalid', status: 'invalid' },
        ],
      }),
      '/connection-providers': providers,
    });
    await user.click(screen.getByRole('combobox', { name: 'OAuth app' }));
    expect(screen.queryByRole('option', { name: 'google' })).toBeNull();
    expect(screen.queryByRole('option', { name: 'invalid' })).toBeNull();
    await user.click(screen.getByRole('option', { name: 'mail' }));
    await user.type(screen.getByRole('textbox', { name: 'Scopes' }), 'mail');
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-settings/connection',
      {
        params: { query: { remoteNode: 'local' } },
        body: {
          app: 'app-1',
          grant: 'authorization_code',
          scopes: ['mail'],
          boundHosts: ['smtp.example.com'],
        },
      }
    );
  });

  // An app that cannot sign in an account takes the client credentials
  // grant, which only an admin may choose.
  it('picks client credentials for an app that cannot sign in', async () => {
    const user = userEvent.setup();
    mocks.isAdmin = true;
    mocks.client.POST.mockResolvedValue({ data: connection });
    renderChannelsPage(connectionSMTP, [], 'local', {
      '/notification-settings/connection': query(undefined, { status: 404 }),
      '/oauth-apps': query({
        apps: [
          {
            ...mailApp,
            id: 'app-4',
            name: 'service',
            endpoints: { tokenUrl: 'https://auth.example.com/token' },
            clientSecretConfigured: true,
          },
        ],
      }),
      '/connection-providers': providers,
    });
    await user.click(screen.getByRole('combobox', { name: 'OAuth app' }));
    await user.click(screen.getByRole('option', { name: 'service' }));
    await user.type(screen.getByRole('textbox', { name: 'Scopes' }), 'mail');
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-settings/connection',
      expect.objectContaining({
        body: expect.objectContaining({
          app: 'app-4',
          grant: 'client_credentials',
        }),
      })
    );
  });
});

describe('NotificationRulesPage', () => {
  it.each(['remote node', 'workspace'])(
    'keeps pending rule saves on their original %s',
    async (scope) => {
      const user = userEvent.setup();
      let completeSave!: () => void;
      mocks.client.PUT.mockImplementationOnce(
        (_path: string, { body }: { body: object }) =>
          new Promise((resolve) => {
            completeSave = () => resolve({ data: body });
          })
      );
      const { changeScope } = renderRulesPage(
        [],
        [NotificationEventType.dag_run_failed],
        'ops'
      );
      if (scope === 'workspace') {
        await user.click(screen.getByLabelText('Applies to'));
        await user.click(screen.getByRole('option', { name: 'ops workspace' }));
        await user.click(
          screen.getByRole('button', { name: 'Configure workspace' })
        );
      }
      await user.click(screen.getByRole('checkbox', { name: 'Succeeded' }));
      await user.click(screen.getByRole('button', { name: 'Save changes' }));
      changeScope(
        scope === 'workspace' ? 'other' : 'ops',
        scope === 'remote node' ? 'remote' : 'local'
      );
      await act(async () => {
        completeSave();
      });
      if (scope === 'workspace') {
        await user.click(screen.getByLabelText('Applies to'));
        await user.click(
          screen.getByRole('option', { name: 'other workspace' })
        );
      }
      expect(screen.getByRole('checkbox', { name: 'Failed' })).toBeChecked();
      expect(
        screen.getByRole('checkbox', { name: 'Succeeded' })
      ).not.toBeChecked();
    }
  );

  // A refetch that fails replaces the rules with its error, and one that
  // succeeds brings them back.
  it('shows a load error after the rules loaded and recovers', () => {
    const { changeScope } = renderRulesPage();
    const loaded = mocks.useQuery.getMockImplementation()!;
    mocks.useQuery.mockImplementation((path: string, init: object) =>
      path === '/notification-routes/global'
        ? { error: { message: 'Rules are unavailable' }, isLoading: false }
        : loaded(path, init)
    );
    changeScope();
    expect(screen.getByText('Rules are unavailable')).toBeInTheDocument();

    mocks.useQuery.mockImplementation(loaded);
    changeScope();
    expect(screen.getByRole('checkbox', { name: 'Aborted' })).toBeChecked();
  });

  it('loads operational defaults for saved routes without events', () => {
    renderRulesPage([], []);

    for (const name of ['Failed', 'Aborted', 'Rejected', 'Waiting']) {
      expect(screen.getByRole('checkbox', { name })).toBeChecked();
    }
    expect(
      screen.getByRole('checkbox', { name: 'Succeeded' })
    ).not.toBeChecked();
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled();
  });

  it('allows clearing events while editing and requires a selection to save', async () => {
    const user = userEvent.setup();
    renderRulesPage();

    await user.click(screen.getByRole('checkbox', { name: 'Aborted' }));
    await user.click(screen.getByRole('checkbox', { name: 'Rejected' }));

    for (const checkbox of screen.getAllByRole('checkbox')) {
      expect(checkbox).not.toBeChecked();
    }
    expect(
      screen.getByText('Select at least one event before saving.')
    ).toBeVisible();
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled();

    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeEnabled();
  });

  it('offers channel creation when every destination has a rule', async () => {
    const user = userEvent.setup();
    renderRulesPage();
    await user.click(screen.getByRole('button', { name: 'Add rule' }));
    const dialog = within(screen.getByRole('dialog'));
    expect(
      dialog.getByText(
        'Every channel already has a rule. Edit an existing rule or create another channel.'
      )
    ).toBeVisible();
    expect(dialog.getByRole('link', { name: 'Add channel' })).toHaveAttribute(
      'href',
      '/notification-channels'
    );
  });

  // While namespaces are on, only admins change channels, which serve every
  // namespace, so a namespace developer edits rules without channel controls.
  it('leaves channel controls to admins while namespaces are on', async () => {
    mocks.namespacesEnabled = true;
    mocks.isAdmin = false;
    const user = userEvent.setup();
    renderRulesPage();

    expect(screen.getByRole('checkbox', { name: 'Aborted' })).toBeChecked();
    expect(
      screen.queryByRole('link', { name: 'Manage channels' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('link', { name: 'Channels' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Test channel' })
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Add rule' }));
    expect(
      within(screen.getByRole('dialog')).queryByRole('link', {
        name: 'Add channel',
      })
    ).not.toBeInTheDocument();
  });

  // While namespaces are on, the selected namespace's rules stand in for Global
  // ones, and no workspace layer exists.
  it('names the selected namespace while namespaces are on', async () => {
    mocks.namespacesEnabled = true;
    const user = userEvent.setup();
    renderRulesPage();

    expect(
      screen.getByText(
        'Choose where the Payments namespace sends workflow updates, and when.'
      )
    ).toBeVisible();
    expect(screen.getByLabelText('Applies to')).toHaveTextContent(
      'Payments namespace'
    );
    expect(
      screen.getByText('Used unless a workflow has its own rules.')
    ).toBeVisible();
    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Namespace rules saved')).toBeVisible();
  });

  it('adds a route for an unused channel', async () => {
    const user = userEvent.setup();
    renderRulesPage([
      { id: 'email', name: 'email-test', type: 'email', enabled: true },
    ]);

    await user.click(screen.getByRole('button', { name: 'Add rule' }));
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: /email-test/,
      })
    );

    expect(
      screen.getByRole('switch', { name: 'Toggle email-test' })
    ).toBeChecked();
    expect(
      screen.getAllByRole('checkbox', { name: 'Failed' })[1]
    ).toBeChecked();
  });

  // A new route selects the connection events only while connections are
  // on, and only then are they offered.
  it.each([
    { connectionsEnabled: true, offered: true },
    { connectionsEnabled: false, offered: false },
  ])(
    'offers connection events when connectionsEnabled is $connectionsEnabled',
    async ({ connectionsEnabled, offered }) => {
      const user = userEvent.setup();
      mocks.connectionsEnabled = connectionsEnabled;
      renderRulesPage([
        { id: 'email', name: 'email-test', type: 'email', enabled: true },
      ]);

      await user.click(screen.getByRole('button', { name: 'Add rule' }));
      await user.click(
        within(screen.getByRole('dialog')).getByRole('button', {
          name: /email-test/,
        })
      );

      const options = screen.queryAllByRole('checkbox', {
        name: 'Connection needs attention',
      });
      if (offered) {
        expect(options).toHaveLength(2);
        expect(options[1]).toBeChecked();
      } else {
        expect(options).toHaveLength(0);
      }
    }
  );

  it('locks rule tests to a local command channel without access', async () => {
    const user = userEvent.setup();
    mocks.canManageCommandChannels = false;
    renderRulesPage([
      { id: 'command', name: 'Desktop', type: 'command', enabled: true },
    ]);
    await user.click(screen.getByRole('button', { name: 'Add rule' }));
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: /Desktop/,
      })
    );

    expect(
      screen.getByText('Only admins can change or test local command channels.')
    ).toBeVisible();
    const [slackTest, commandTest] = screen.getAllByRole('button', {
      name: 'Test channel',
    });
    expect(slackTest).toBeEnabled();
    expect(commandTest).toBeDisabled();
  });

  it('edits events through checkboxes and labels and saves them', async () => {
    const user = userEvent.setup();
    renderRulesPage();

    const failed = screen.getByRole('checkbox', {
      name: 'Failed',
    });
    const rejected = screen.getByRole('checkbox', {
      name: 'Rejected',
    });
    expect(failed).not.toBeChecked();
    expect(rejected).toBeChecked();

    await user.click(failed);
    expect(failed).toBeChecked();
    await user.click(rejected.closest('label')!);
    expect(rejected).not.toBeChecked();

    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenCalledWith(
      '/notification-routes/global',
      {
        params: { query: { remoteNode: 'local' } },
        body: {
          enabled: true,
          inheritGlobal: true,
          routes: [
            {
              id: 'route',
              channelId: 'slack',
              enabled: true,
              events: [
                NotificationEventType.dag_run_aborted,
                NotificationEventType.dag_run_failed,
              ],
            },
          ],
        },
      }
    );
  });
  it('cancels edits without saving and clears the dirty state', async () => {
    const user = userEvent.setup();
    renderRulesPage();
    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    expect(screen.getByText('Unsaved changes')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByRole('checkbox', { name: 'Failed' })).not.toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Rejected' })).toBeChecked();
    expect(screen.getByText('All changes saved')).toBeVisible();
    expect(mocks.client.PUT).not.toHaveBeenCalled();
  });

  // A desktop session does not reload by itself while a rule edit is unsaved.
  it('holds an unsaved rule edit until it is cancelled', async () => {
    const user = userEvent.setup();
    renderRulesPage();
    expect(hasUnsavedEdits()).toBe(false);

    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    expect(hasUnsavedEdits()).toBe(true);

    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(hasUnsavedEdits()).toBe(false);
  });

  it('deletes a rule through its menu and can undo the deletion', async () => {
    const user = userEvent.setup();
    renderRulesPage();
    await user.click(
      screen.getByRole('button', { name: 'Rule actions for slack-test' })
    );
    await user.click(screen.getByRole('menuitem', { name: 'Delete rule' }));
    expect(screen.getByText('No notification rules yet')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(
      screen.getByRole('switch', { name: 'Toggle slack-test' })
    ).toBeChecked();
  });

  // Rules deliver nothing once the server itself is down, so both tabs show
  // what Dagu Cloud emails about, with or without rules.
  it('shows Dagu Cloud alerts beside the rules and channels', () => {
    renderPage();
    expect(screen.getByText('Dagu Cloud alerts')).toBeVisible();
    cleanup();

    renderRulesPage();
    expect(screen.getByText('Dagu Cloud alerts')).toBeVisible();
    cleanup();

    renderChannelsPage({});
    expect(screen.getByText('Dagu Cloud alerts')).toBeVisible();
  });

  it('retains edits when saving fails', async () => {
    const user = userEvent.setup();
    mocks.client.PUT.mockResolvedValue({ error: { message: 'Save failed' } });
    renderRulesPage();
    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Save failed')).toBeVisible();
    expect(screen.getByText('Unsaved changes')).toBeVisible();
    expect(screen.getByRole('checkbox', { name: 'Failed' })).toBeChecked();
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeEnabled();
  });

  it('tests the destination without saving rule edits', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValue({
      data: { results: [{ delivered: true }] },
    });
    renderRulesPage();
    await user.click(screen.getByRole('checkbox', { name: 'Failed' }));
    await user.click(screen.getByRole('button', { name: 'Test channel' }));
    expect(await screen.findByText('Test delivered')).toBeVisible();
    expect(mocks.client.POST).toHaveBeenCalledWith(
      '/notification-channels/{channelId}/test',
      {
        params: {
          path: { channelId: 'slack' },
          query: { remoteNode: 'local' },
        },
      }
    );
    expect(mocks.client.PUT).not.toHaveBeenCalled();
    expect(screen.getByText('Unsaved changes')).toBeVisible();
  });

  it('shows delivery failures', async () => {
    const user = userEvent.setup();
    mocks.client.POST.mockResolvedValue({
      data: {
        results: [{ delivered: false, error: 'Destination unavailable' }],
      },
    });
    renderRulesPage();
    await user.click(screen.getByRole('button', { name: 'Test channel' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Destination unavailable'
    );
  });

  it('configures workspace overrides independently and restores inheritance', async () => {
    const user = userEvent.setup();
    renderRulesPage([], [NotificationEventType.dag_run_failed], 'ops');
    await user.click(screen.getByLabelText('Applies to'));
    await user.click(screen.getByRole('option', { name: 'ops workspace' }));
    expect(screen.getByText('Inheriting Global rules')).toBeVisible();
    expect(screen.getByRole('checkbox', { name: 'Failed' })).toBeDisabled();
    await user.click(
      screen.getByRole('button', { name: 'Configure workspace' })
    );
    await user.click(screen.getByRole('checkbox', { name: 'Succeeded' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenLastCalledWith(
      '/notification-routes/workspaces/{workspaceName}',
      expect.objectContaining({
        params: {
          path: { workspaceName: 'ops' },
          query: { remoteNode: 'local' },
        },
        body: expect.objectContaining({
          inheritGlobal: false,
          routes: [
            expect.objectContaining({
              events: ['dag.run.failed', 'dag.run.succeeded'],
            }),
          ],
        }),
      })
    );
    expect(await screen.findByText('All changes saved')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Use Global rules' }));
    expect(
      screen.getByRole('checkbox', { name: 'Succeeded' })
    ).not.toBeChecked();
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(mocks.client.PUT).toHaveBeenLastCalledWith(
      '/notification-routes/workspaces/{workspaceName}',
      expect.objectContaining({
        body: expect.objectContaining({ inheritGlobal: true }),
      })
    );
  });
});
