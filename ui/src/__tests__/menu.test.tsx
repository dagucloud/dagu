// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole, ViewSpecType } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { mainListItems as MainListItems } from '../menu';
import { preloadStaticCatalogs } from '@/test/catalogs';

preloadStaticCatalogs();

const useAuthMock = vi.fn();
const useIsAdminMock = vi.fn();
const useCanAccessSystemStatusMock = vi.fn();
const useCanAccessGitSyncMock = vi.fn();
const useCanViewEventLogsMock = vi.fn();
const useCanManageWebhooksMock = vi.fn();
const useCanManageProfilesMock = vi.fn();
const useCanViewAuditLogsMock = vi.fn();
const useCanManageAPIKeysMock = vi.fn();
const useCanChangeNotificationChannelsMock = vi.fn();
const useCanOpenTerminalMock = vi.fn();
const useHasFeatureMock = vi.fn();
const useViewsMock = vi.fn();
const useConnectionAttentionMock = vi.fn();

vi.mock('@/components/LicenseBadge', () => ({ LicenseBadge: () => null }));

vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => useAuthMock(),
  useIsAdmin: () => useIsAdminMock(),
  useCanAccessSystemStatus: () => useCanAccessSystemStatusMock(),
  useCanAccessGitSync: () => useCanAccessGitSyncMock(),
  useCanViewEventLogs: () => useCanViewEventLogsMock(),
  useCanManageWebhooks: () => useCanManageWebhooksMock(),
  useCanManageProfiles: () => useCanManageProfilesMock(),
  useCanViewAuditLogs: () => useCanViewAuditLogsMock(),
  useCanManageAPIKeys: () => useCanManageAPIKeysMock(),
  useCanChangeNotificationChannels: () =>
    useCanChangeNotificationChannelsMock(),
  useCanOpenTerminal: () => useCanOpenTerminalMock(),
}));

vi.mock('@/hooks/useLicense', () => ({
  useHasFeature: (feature: string) => useHasFeatureMock(feature),
  useLicense: () => ({
    valid: true,
    plan: 'pro',
    expiry: '',
    features: [],
    gracePeriod: false,
    community: false,
    source: 'test',
    warningCode: '',
  }),
}));

vi.mock('@/hooks/useViews', () => ({
  useViews: (type?: ViewSpecType) => useViewsMock(type),
}));

vi.mock('@/hooks/useConnectionAttention', () => ({
  useConnectionAttention: () => useConnectionAttentionMock(),
}));

const config: Config = {
  apiURL: '/api/v1',
  basePath: '/',
  title: 'Dagu',
  navbarColor: '',
  tz: 'UTC',
  tzOffsetInSec: 0,
  version: 'test',
  maxDashboardPageLimit: 100,
  remoteNodes: 'local',
  authMode: 'builtin',
  setupRequired: false,
  oidcEnabled: false,
  oidcButtonLabel: '',
  proxyEnabled: false,
  proxyButtonLabel: '',
  terminalEnabled: true,
  gitSyncEnabled: true,
  connectionsEnabled: true,
  updateAvailable: false,
  latestVersion: '',
  upgradeCommand: '',
  installMethod: 'binary',
  restartRequired: false,
  restartCommand: '',
  restartStopsRuns: false,
  restartCanKeepRuns: false,
  webUpgradeAvailable: false,
  permissions: {
    writeDags: true,
    runDags: true,
  },
  license: {
    valid: true,
    plan: 'community',
    expiry: '',
    features: ['audit', 'rbac'],
    gracePeriod: false,
    community: true,
    source: 'test',
    warningCode: '',
  },
  paths: {
    dagsDir: '',
    logDir: '',
    suspendFlagsDir: '',
    adminLogsDir: '',
    baseConfig: '',
    dagRunsDir: '',
    queueDir: '',
    procDir: '',
    serviceRegistryDir: '',
    configFileUsed: '',
    gitSyncDir: '',
    auditLogsDir: '',
  },
};

function renderMenu(
  initialEntry = '/cockpit',
  configOverride: Partial<Config> = {},
  appBarOverride: Partial<React.ContextType<typeof AppBarContext>> = {},
  isOpen = true,
  hideHeader = false,
  namespaceState?: NamespaceContextValue
): void {
  render(
    <UserPreferencesProvider>
      <I18nProvider>
        <MemoryRouter initialEntries={[initialEntry]}>
          <ConfigContext.Provider value={{ ...config, ...configOverride }}>
            <AppBarContext.Provider
              value={{
                title: '',
                setTitle: vi.fn(),
                remoteNodes: ['local'],
                setRemoteNodes: vi.fn(),
                selectedRemoteNode: 'local',
                selectRemoteNode: vi.fn(),
                ...appBarOverride,
              }}
            >
              {namespaceState ? (
                <NamespaceContext.Provider value={namespaceState}>
                  <MainListItems isOpen={isOpen} hideHeader={hideHeader} />
                </NamespaceContext.Provider>
              ) : (
                <MainListItems isOpen={isOpen} hideHeader={hideHeader} />
              )}
            </AppBarContext.Provider>
          </ConfigContext.Provider>
        </MemoryRouter>
      </I18nProvider>
    </UserPreferencesProvider>
  );
}

beforeEach(() => {
  localStorage.clear();
  document.documentElement.lang = 'en';
  useViewsMock.mockReset();
  useViewsMock.mockReturnValue({ views: [] });
  useConnectionAttentionMock.mockReturnValue({
    needsReconnect: 0,
    refreshTokenExpiring: 0,
    signedIn: 0,
  });
  useAuthMock.mockReturnValue({
    user: { id: '1', username: 'admin', role: UserRole.admin },
  });
  useIsAdminMock.mockReturnValue(true);
  useCanAccessSystemStatusMock.mockReturnValue(true);
  useCanAccessGitSyncMock.mockReturnValue(true);
  useCanViewEventLogsMock.mockReturnValue(true);
  useCanManageWebhooksMock.mockReturnValue(true);
  useCanManageProfilesMock.mockReturnValue(true);
  useCanViewAuditLogsMock.mockReturnValue(true);
  useCanManageAPIKeysMock.mockReturnValue(true);
  useCanChangeNotificationChannelsMock.mockReturnValue(true);
  useCanOpenTerminalMock.mockReturnValue(true);
  useHasFeatureMock.mockReturnValue(true);
});

describe('sidebar menu', () => {
  // The mobile drawer has its own title and close button.
  it('leaves the title and collapse toggle to a container that has its own', () => {
    renderMenu('/cockpit', {}, {}, true, true);

    expect(
      screen.queryByRole('button', { name: 'Collapse sidebar' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('navigation', { name: 'Primary' })).toBeVisible();
  });

  it('localizes shell controls without English wrappers', () => {
    localStorage.setItem(
      'user_preferences',
      JSON.stringify({ locale: 'zh-CN' })
    );
    renderMenu(
      '/cockpit',
      {},
      { remoteNodes: ['local', 'worker-a'], selectedRemoteNode: 'worker-a' }
    );

    expect(
      screen.getByRole('combobox', { name: '远程服务器' })
    ).toHaveTextContent('worker-a');
    expect(
      screen.getByRole('button', { name: '收起侧边栏' })
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '配置' }));
    expect(screen.getByRole('button', { name: '集成' })).toBeVisible();
    expect(screen.getByRole('link', { name: '配置与密钥' })).toHaveAttribute(
      'href',
      '/profiles'
    );
    expect(screen.getByRole('button', { name: '服务器设置' })).toBeVisible();
    expect(screen.getByRole('combobox', { name: '主题' })).toHaveAttribute(
      'title',
      '跟随系统'
    );
  });

  it('keeps the compact language selector within its trigger', () => {
    renderMenu('/cockpit', {}, {}, false);

    const languageSelector = screen.getByRole('combobox', {
      name: 'Language',
    });
    expect(languageSelector).toHaveClass('h-7', 'w-7');
    expect(languageSelector.className).toContain('[&>svg:last-child]:hidden');
  });

  it('keeps theme and language as icon controls beside the user menu', () => {
    renderMenu('/cockpit');

    expect(screen.getByRole('combobox', { name: 'Language' })).toHaveClass(
      'h-7',
      'w-7'
    );
    expect(screen.getByRole('combobox', { name: 'Theme' })).toHaveAttribute(
      'title',
      'System'
    );
  });

  // An admin always has the picker, so the single namespace is a non-admin's.
  it.each([
    { names: ['default', 'ops'], admin: true },
    { names: ['default'], admin: false },
  ])(
    'renders the namespace picker independently of remote nodes for $names',
    async ({ names, admin }) => {
      useIsAdminMock.mockReturnValue(admin);
      const selectNamespace = vi.fn();
      renderMenu('/cockpit', {}, { remoteNodes: [] }, true, false, {
        namespace: 'default',
        namespaces: names.map((name) => ({
          name,
          displayName: name,
          createdAt: '2026-01-01T00:00:00Z',
          state: NamespaceState.active,
          role: UserRole.admin,
        })),
        loaded: true,
        error: null,
        selectNamespace,
        refresh: vi.fn(),
      });
      expect(
        screen.queryByRole('combobox', { name: /remote server/i })
      ).not.toBeInTheDocument();
      if (names.length === 1) {
        expect(
          screen.queryByRole('combobox', { name: 'Namespace' })
        ).not.toBeInTheDocument();
        return;
      }
      const user = userEvent.setup();
      await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
      await user.click(screen.getByRole('option', { name: 'ops' }));
      expect(selectNamespace).toHaveBeenCalledWith('ops');
    }
  );

  it('hides the remote node selector when local is the only option', () => {
    renderMenu('/cockpit', {}, { remoteNodes: ['local'] });

    expect(
      screen.queryByRole('combobox', { name: /remote server/i })
    ).not.toBeInTheDocument();
  });

  it('shows the remote node selector when another node is available', () => {
    renderMenu(
      '/cockpit',
      {},
      {
        remoteNodes: ['local', 'worker-a'],
        selectedRemoteNode: 'worker-a',
      }
    );

    expect(
      screen.getByRole('combobox', { name: /remote server/i })
    ).toHaveTextContent('worker-a');
  });

  // The link must be reachable with the keyboard, which an open selector
  // list does not allow.
  it('asks remote node users for feedback after the selector', async () => {
    renderMenu(
      '/cockpit',
      {},
      { remoteNodes: ['local', 'worker-a'], selectedRemoteNode: 'worker-a' }
    );

    const user = userEvent.setup();
    screen.getByRole('combobox', { name: /remote server/i }).focus();
    await user.tab();

    const link = screen.getByRole('link', {
      name: 'Tell us how you use them.',
    });
    expect(link).toHaveFocus();
    expect(link).toHaveAttribute(
      'href',
      'https://github.com/dagucloud/dagu/issues/5108'
    );
  });

  it('opens search from the sidebar with a keyboard shortcut hint', () => {
    renderMenu();

    expect(screen.getByRole('button', { name: 'Search...' })).toHaveAttribute(
      'aria-keyshortcuts',
      'Meta+K Control+K'
    );
  });

  function toggleGroup(name: string) {
    fireEvent.click(screen.getByRole('button', { name }));
  }

  it('keeps the primary pages visible with groups closed', () => {
    renderMenu();

    const expectLinks = (
      container: HTMLElement,
      links: [name: string, href: string][]
    ) => {
      for (const [name, href] of links) {
        expect(within(container).getByRole('link', { name })).toHaveAttribute(
          'href',
          href
        );
      }
    };

    expectLinks(document.body, [
      ['Overview', '/'],
      ['Workflows', '/dags'],
      ['Executions', '/dag-runs'],
      ['Queues', '/queues'],
    ]);
    for (const name of [
      'Resources',
      'Monitor',
      'Configure',
      'Server Settings',
    ]) {
      const button = screen.getByRole('button', { name });
      expect(button).toHaveAttribute('aria-expanded', 'false');
      fireEvent.click(button);
      expect(button).toHaveAttribute('aria-expanded', 'true');
    }
    expectLinks(screen.getByRole('group', { name: 'Resources' }), [
      ['Artifacts', '/artifacts'],
      ['Wiki', '/wiki'],
      ['Library', '/library'],
      ['Skills', '/skills'],
      ['Files', '/files'],
    ]);
    expectLinks(screen.getByRole('group', { name: 'Monitor' }), [
      ['System Status', '/system-status'],
      ['Events', '/event-logs'],
    ]);
    expectLinks(screen.getByRole('group', { name: 'Configure' }), [
      ['Profiles & Secrets', '/profiles'],
      ['Base Config', '/base-config'],
      ['Calendars', '/calendars'],
      ['Nodes', '/nodes'],
    ]);
    for (const name of ['Audit Logs', 'Webhooks', 'Users', 'Settings']) {
      expect(screen.queryByRole('link', { name })).not.toBeInTheDocument();
    }
    expect(
      screen.queryByRole('button', { name: 'Workflows' })
    ).not.toBeInTheDocument();
  });

  it('remembers manual expansion separately from following the active page', () => {
    renderMenu('/skills/pdf');
    expect(screen.getByRole('link', { name: 'Skills' })).toHaveAttribute(
      'aria-current',
      'page'
    );
    toggleGroup('Monitor');
    fireEvent.click(screen.getByRole('link', { name: 'Events' }));
    expect(screen.getByRole('button', { name: 'Resources' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    cleanup();
    renderMenu();
    expect(screen.getByRole('link', { name: 'Events' })).toBeVisible();
    toggleGroup('Monitor');
    cleanup();
    renderMenu();
    expect(screen.getByRole('button', { name: 'Monitor' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
  });

  it.each([
    [
      'Configure',
      'Integrations',
      [
        ['AI agents', '/integrations?connect=agent'],
        ['Connections', '/connections'],
        ['Webhooks', '/webhooks'],
        ['API Reference', '/api-docs'],
      ],
    ],
    [
      'Monitor',
      'Notifications',
      [
        ['Rules', '/notification-rules'],
        ['Channels', '/notification-channels'],
      ],
    ],
  ])('lists the pages of %s > %s and remembers it', (group, name, pages) => {
    renderMenu();
    toggleGroup(group);
    expect(screen.getByRole('button', { name })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    toggleGroup(name);
    cleanup();

    renderMenu();
    const links = within(screen.getByRole('group', { name })).getAllByRole(
      'link'
    );
    expect(
      links.map((link) => [link.textContent, link.getAttribute('href')])
    ).toEqual(pages);
    toggleGroup(name);
    cleanup();

    renderMenu();
    expect(screen.getByRole('button', { name })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
  });

  // The choice holds on every page, so opening a subpage by its address or
  // from the page itself does not open the list again.
  it('keeps the list of subpages closed on one of its pages', () => {
    renderMenu('/webhooks');

    expect(
      screen.getByRole('button', { name: 'Integrations' })
    ).toHaveAttribute('aria-expanded', 'false');
  });

  it.each([
    ['Monitor', ['System Status', 'Events', 'Notifications', 'Worker Screens']],
    [
      'Configure',
      [
        'Base Config',
        'Profiles & Secrets',
        'Integrations',
        'Calendars',
        'Nodes',
      ],
    ],
  ])('orders the entries of %s', (name, entries) => {
    renderMenu();
    toggleGroup(name);

    const text = screen.getByRole('group', { name }).textContent ?? '';
    const positions = entries.map((entry) => text.indexOf(entry));
    expect(positions).not.toContain(-1);
    expect(positions).toEqual([...positions].sort((a, b) => a - b));
  });

  it('scrolls to the current page and to the pages of an opened group', () => {
    const scrollIntoView = vi
      .spyOn(Element.prototype, 'scrollIntoView')
      .mockImplementation(() => undefined);
    const shown = (element: HTMLElement) =>
      scrollIntoView.mock.contexts.some((context) =>
        (context as Element).contains(element)
      );
    renderMenu('/base-config');
    expect(shown(screen.getByRole('link', { name: 'Base Config' }))).toBe(true);

    scrollIntoView.mockClear();
    fireEvent.click(screen.getByRole('button', { name: 'Monitor' }));

    expect(shown(screen.getByRole('link', { name: 'Events' }))).toBe(true);
    scrollIntoView.mockRestore();
  });

  it('lists subpages in the menu of the icon rail', async () => {
    const user = userEvent.setup();
    renderMenu('/webhooks', {}, {}, false);
    screen.getByRole('button', { name: 'Configure' }).focus();
    await user.keyboard('{Enter}');

    const integrations = screen.getByRole('group', { name: 'Integrations' });
    expect(
      within(integrations).getByRole('menuitem', { name: 'Webhooks' })
    ).toHaveAttribute('aria-current', 'page');
  });

  it('pins a subpage above its group', () => {
    renderMenu();
    toggleGroup('Configure');
    toggleGroup('Integrations');
    fireEvent.click(screen.getByRole('button', { name: 'Pin Webhooks' }));

    expect(
      screen.getByRole('button', { name: 'Unpin Webhooks' })
    ).toBeVisible();
    expect(
      within(screen.getByRole('group', { name: 'Integrations' })).queryByRole(
        'link',
        { name: 'Webhooks' }
      )
    ).toBeNull();
  });

  // A manager could pin API Keys while it was an entry of its own.
  it('keeps the pin of a page that is a tab of its entry now', () => {
    useIsAdminMock.mockReturnValue(false);
    localStorage.setItem(
      'user_preferences',
      JSON.stringify({ pinnedPages: ['/api-keys'] })
    );
    renderMenu('/api-keys');
    toggleGroup('Server Settings');

    expect(screen.getByRole('link', { name: 'API Keys' })).toHaveAttribute(
      'aria-current',
      'page'
    );
    expect(
      screen.getByRole('link', { name: 'Users & API Keys' })
    ).not.toHaveAttribute('aria-current');
  });

  // Integrations could be pinned while it was a link to its own page.
  it('keeps an earlier pin of an entry that lists its pages now', () => {
    localStorage.setItem(
      'user_preferences',
      JSON.stringify({ pinnedPages: ['/integrations'] })
    );
    renderMenu();
    toggleGroup('Configure');

    expect(screen.getByRole('link', { name: 'Integrations' })).toHaveAttribute(
      'href',
      '/integrations'
    );
    expect(screen.getByRole('button', { name: 'Integrations' })).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Unpin Integrations' }));
    expect(screen.queryByRole('link', { name: 'Integrations' })).toBeNull();
  });

  it('pins a page above its group and restores it when unpinned', () => {
    renderMenu();
    toggleGroup('Resources');
    fireEvent.click(screen.getByRole('button', { name: 'Pin Skills' }));
    toggleGroup('Resources');
    cleanup();
    renderMenu();
    const skills = screen.getByRole('link', { name: 'Skills' });
    expect(skills).toHaveAttribute('href', '/skills');
    fireEvent.click(skills);
    expect(skills).toHaveAttribute('aria-current', 'page');
    fireEvent.click(screen.getByRole('button', { name: 'Unpin Skills' }));
    const resources = screen.getByRole('group', { name: 'Resources' });
    expect(
      within(resources).getByRole('link', { name: 'Skills' })
    ).toHaveAttribute('aria-current', 'page');
  });

  it('only shows pinned destinations available to the current user', () => {
    renderMenu('/files');
    fireEvent.click(screen.getByRole('button', { name: 'Pin Files' }));
    cleanup();
    useCanAccessGitSyncMock.mockReturnValue(false);
    renderMenu();
    toggleGroup('Configure');
    expect(screen.queryByRole('link', { name: 'Files' })).toBeNull();
  });

  it('opens a group from the icon rail with the keyboard', async () => {
    const user = userEvent.setup();
    renderMenu('/skills/pdf', {}, {}, false);
    const resources = screen.getByRole('button', { name: 'Resources' });
    resources.focus();
    await user.keyboard('{Enter}');
    expect(resources).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByRole('menuitem', { name: 'Skills' })).toHaveAttribute(
      'aria-current',
      'page'
    );
    await user.keyboard('{Escape}');
    expect(resources).toHaveAttribute('aria-expanded', 'false');
  });

  it('marks Connections and its closed parents while connections need reconnecting', () => {
    useConnectionAttentionMock.mockReturnValue({
      needsReconnect: 2,
      refreshTokenExpiring: 0,
      signedIn: 2,
    });
    renderMenu();

    const title = 'Connections needing reconnect: 2';
    for (const name of ['Configure', 'Integrations']) {
      const parent = screen.getByRole('button', { name });
      expect(parent).toHaveAttribute('title', title);
      fireEvent.click(parent);
      expect(parent).not.toHaveAttribute('title');
    }
    const link = screen.getByRole('link', {
      name: 'Connections, needing reconnect: 2',
    });
    expect(link).toHaveAttribute('href', '/connections');
    expect(link).toHaveAttribute('title', title);
  });

  it('marks Connections while a sign-in ends within two days', () => {
    useConnectionAttentionMock.mockReturnValue({
      needsReconnect: 1,
      refreshTokenExpiring: 3,
      signedIn: 4,
    });
    renderMenu();
    toggleGroup('Configure');
    toggleGroup('Integrations');

    expect(
      screen.getByRole('link', {
        name: 'Connections, needing reconnect: 1, sign-in ending within two days or ended: 3',
      })
    ).toHaveAttribute(
      'title',
      'Connections needing reconnect: 1\nConnections whose sign-in ends within two days or has ended: 3'
    );
  });

  // A connection to reconnect marks the item as an error, an ending sign-in
  // alone as a warning, as the Connections page colours it.
  it('marks an ending sign-in alone as a warning', () => {
    useConnectionAttentionMock.mockReturnValue({
      needsReconnect: 0,
      refreshTokenExpiring: 1,
      signedIn: 1,
    });
    renderMenu();
    toggleGroup('Configure');
    toggleGroup('Integrations');

    const link = screen.getByRole('link', {
      name: 'Connections, sign-in ending within two days or ended: 1',
    });
    expect(link.querySelector('.bg-warning')).not.toBeNull();
    expect(link.querySelector('.bg-error')).toBeNull();
  });

  // The notification connection belongs to no namespace, so Channels carries
  // its badge and Connections does not count it.
  it('marks Channels while the notification connection needs reconnecting', () => {
    useConnectionAttentionMock.mockReturnValue({
      needsReconnect: 0,
      refreshTokenExpiring: 0,
      signedIn: 0,
      notificationConnection: 'needs_reconnect',
    });
    renderMenu();
    const title = 'The notification connection needs reconnecting.';
    expect(screen.getByRole('button', { name: 'Monitor' })).toHaveAttribute(
      'title',
      title
    );
    toggleGroup('Monitor');
    toggleGroup('Notifications');
    toggleGroup('Configure');

    const link = screen.getByRole('link', { name: `Channels. ${title}` });
    expect(link).toHaveAttribute('href', '/notification-channels');
    expect(link.querySelector('.bg-error')).not.toBeNull();
    expect(
      screen
        .getByRole('button', { name: 'Integrations' })
        .querySelector('.bg-error')
    ).toBeNull();
  });

  it('shows Files to server-wide viewers', () => {
    useAuthMock.mockReturnValue({
      user: {
        id: 'viewer-1',
        username: 'viewer',
        role: UserRole.viewer,
      },
    });

    renderMenu('/files');

    expect(screen.getByRole('link', { name: 'Files' })).toBeVisible();
  });

  // Files edits the DAG directory and sets up git sync, so it shows while
  // git sync is off.
  it('shows Files while git sync is off', () => {
    renderMenu('/files', { gitSyncEnabled: false });

    expect(screen.getByRole('link', { name: 'Files' })).toBeVisible();
  });

  it('hides Files from workspace-scoped users', () => {
    useCanAccessGitSyncMock.mockReturnValue(false);

    renderMenu('/files');
    toggleGroup('Configure');

    expect(
      screen.queryByRole('link', { name: 'Files' })
    ).not.toBeInTheDocument();
  });

  it('lists what belongs to the server for an admin', () => {
    renderMenu();
    toggleGroup('Server Settings');

    const links = within(
      screen.getByRole('group', { name: 'Server Settings' })
    ).getAllByRole('link');
    expect(
      links.map((link) => [link.textContent, link.getAttribute('href')])
    ).toEqual([
      ['Users & API Keys', '/access'],
      ['Namespaces', '/namespaces'],
      ['Remote Servers', '/remote-nodes'],
      ['Plan & features', '/license'],
    ]);
  });

  // The page shows this server's workers, whose screens show the runs of
  // every namespace.
  it.each([
    { admin: false, shown: false },
    { admin: true, shown: true },
  ])('links Screens for an admin only: $admin', ({ admin, shown }) => {
    useIsAdminMock.mockReturnValue(admin);

    renderMenu();
    toggleGroup('Monitor');

    const link = screen.queryByRole('link', { name: 'Worker Screens' });
    if (shown) expect(link).toHaveAttribute('href', '/screens');
    else expect(link).not.toBeInTheDocument();
  });

  // The roles in namespaces decide who else manages keys.
  it('shows a namespace manager only Access of the server', () => {
    useIsAdminMock.mockReturnValue(false);
    renderMenu();
    toggleGroup('Server Settings');

    expect(
      within(screen.getByRole('group', { name: 'Server Settings' }))
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['Users & API Keys']);
  });

  it('leaves the server out for a user who manages nothing of it', () => {
    useIsAdminMock.mockReturnValue(false);
    useCanManageAPIKeysMock.mockReturnValue(false);
    renderMenu();

    expect(
      screen.queryByRole('button', { name: 'Server Settings' })
    ).not.toBeInTheDocument();
  });

  it('renders pinned views as standalone sidebar links', () => {
    useViewsMock.mockImplementation((type?: ViewSpecType) => ({
      views:
        type === undefined
          ? [{ id: 'v1', name: 'Prod board', pinned: true }]
          : [],
    }));

    renderMenu('/');

    // Overview stays a flat link, not an accordion.
    expect(
      screen.queryByRole('button', { name: 'Overview' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Overview' })).toHaveAttribute(
      'href',
      '/'
    );
    // The pinned view is its own top-level link.
    expect(screen.getByRole('link', { name: 'Prod board' })).toHaveAttribute(
      'href',
      '/views/v1'
    );
  });

  describe('bookmark ordering', () => {
    const names = ['Board', 'Runs', 'Workflows view', 'Reports'];

    function bookmarkNames(): (string | null)[] {
      return screen
        .getAllByRole('link')
        .map((link) => link.textContent)
        .filter((name) => names.includes(name ?? ''));
    }

    beforeEach(() => {
      useViewsMock.mockImplementation((type?: ViewSpecType) => ({
        views: [
          {
            id: type ?? 'kanban',
            name: names[
              [
                undefined,
                ViewSpecType.run,
                ViewSpecType.workflow,
                ViewSpecType.artifact,
              ].indexOf(type)
            ],
            pinned: true,
          },
        ],
      }));
    });

    it('reorders across view types by dragging and remembers the order', () => {
      renderMenu();
      const board = screen.getByRole('link', { name: 'Board' });
      const reports = screen.getByRole('link', { name: 'Reports' });
      const dataTransfer = {
        setData: vi.fn(),
        effectAllowed: '',
        dropEffect: '',
      };

      fireEvent.dragStart(reports, { dataTransfer });
      fireEvent.dragOver(board, { dataTransfer });
      fireEvent.drop(board, { dataTransfer });
      fireEvent.dragEnd(reports, { dataTransfer });

      expect(bookmarkNames()).toEqual([
        'Reports',
        'Board',
        'Runs',
        'Workflows view',
      ]);
      expect(screen.getByRole('link', { name: 'Overview' })).toHaveAttribute(
        'aria-current',
        'page'
      );
      cleanup();
      renderMenu();
      expect(bookmarkNames()).toEqual([
        'Reports',
        'Board',
        'Runs',
        'Workflows view',
      ]);
      fireEvent.click(screen.getByRole('link', { name: 'Reports' }));
      expect(screen.getByRole('link', { name: 'Reports' })).toHaveAttribute(
        'aria-current',
        'page'
      );
    });

    it('moves focused bookmarks with Alt and arrow keys, including when collapsed', () => {
      renderMenu('/cockpit', {}, {}, false);
      const board = screen.getByRole('link', { name: 'Board' });
      board.focus();

      fireEvent.keyDown(board, { key: 'ArrowUp', altKey: true });
      expect(bookmarkNames()).toEqual(names);
      fireEvent.keyDown(board, { key: 'ArrowDown' });
      expect(bookmarkNames()).toEqual(names);
      fireEvent.keyDown(board, { key: 'ArrowDown', altKey: true });
      expect(bookmarkNames()).toEqual([
        'Runs',
        'Board',
        'Workflows view',
        'Reports',
      ]);
      expect(board).toHaveFocus();
      fireEvent.keyDown(board, { key: 'ArrowUp', altKey: true });
      expect(bookmarkNames()).toEqual(names);
    });

    it('preserves hidden bookmarks and separate remote orders, appending new bookmarks', () => {
      localStorage.setItem(
        'user_preferences',
        JSON.stringify({
          pinnedViewOrder: {
            local: ['workflow', 'hidden-workspace', 'kanban', 'run'],
            remote: ['artifact', 'run', 'workflow', 'kanban'],
          },
        })
      );
      renderMenu();
      expect(bookmarkNames()).toEqual([
        'Workflows view',
        'Board',
        'Runs',
        'Reports',
      ]);
      fireEvent.keyDown(screen.getByRole('link', { name: 'Board' }), {
        key: 'ArrowUp',
        altKey: true,
      });
      cleanup();

      renderMenu('/cockpit', {}, { selectedRemoteNode: 'remote' });
      expect(bookmarkNames()).toEqual([
        'Reports',
        'Runs',
        'Workflows view',
        'Board',
      ]);
      cleanup();

      useViewsMock.mockImplementation((type?: ViewSpecType) => ({
        views:
          type === undefined
            ? [
                { id: 'kanban', name: 'Board', pinned: true },
                {
                  id: 'hidden-workspace',
                  name: 'Hidden workspace',
                  pinned: true,
                },
                { id: 'workflow', name: 'Workflows view', pinned: true },
              ]
            : [],
      }));
      renderMenu();
      expect(
        screen
          .getAllByRole('link')
          .slice(0, 3)
          .map((link) => link.textContent)
      ).toEqual(['Board', 'Hidden workspace', 'Workflows view']);
    });

    it('keeps the order when a drag is cancelled or comes from outside the bookmarks', () => {
      renderMenu();
      const board = screen.getByRole('link', { name: 'Board' });
      const reports = screen.getByRole('link', { name: 'Reports' });
      const dataTransfer = {
        setData: vi.fn(),
        effectAllowed: '',
        dropEffect: '',
      };

      fireEvent.drop(board, { dataTransfer });
      expect(bookmarkNames()).toEqual(names);
      fireEvent.dragStart(reports, { dataTransfer });
      fireEvent.dragOver(board, { dataTransfer });
      fireEvent.dragEnd(reports, { dataTransfer });
      expect(bookmarkNames()).toEqual(names);
      cleanup();
      renderMenu();
      expect(bookmarkNames()).toEqual(names);
    });
  });

  it('renders starred workflow views in the sidebar', () => {
    useViewsMock.mockImplementation((type?: ViewSpecType) => ({
      views:
        type === ViewSpecType.workflow
          ? [
              {
                id: 'workflow-1',
                name: 'Production workflows',
                pinned: true,
              },
              {
                id: 'other-scope',
                name: 'Default workspace workflows',
                pinned: true,
              },
            ]
          : [],
    }));

    renderMenu('/dags?view=workflow-1');

    expect(
      screen.getByRole('link', { name: 'Production workflows' })
    ).toHaveAttribute('href', '/dags?view=workflow-1');
    const starredViewLink = screen.getByRole('link', {
      name: 'Production workflows',
    });
    expect(starredViewLink).toHaveAttribute('aria-current', 'page');
    expect(starredViewLink.querySelector('svg')).toHaveClass('lucide-star');
    const workflowsLink = screen.getByRole('link', { name: 'Workflows' });
    expect(workflowsLink).not.toHaveAttribute('aria-current');
    expect(workflowsLink.querySelector('svg')).toHaveClass('lucide-network');
    expect(
      screen.getByRole('link', { name: 'Default workspace workflows' })
    ).toHaveAttribute('href', '/dags?view=other-scope');
  });

  it('renders starred run views for the current scope in the sidebar', () => {
    useViewsMock.mockImplementation((type?: ViewSpecType) => ({
      views:
        type === ViewSpecType.run
          ? [
              {
                id: 'run-1',
                name: 'Failed runs',
                pinned: true,
              },
            ]
          : [],
    }));

    renderMenu('/dag-runs?view=run-1');

    const runViewLink = screen.getByRole('link', { name: 'Failed runs' });
    expect(runViewLink).toHaveAttribute('href', '/dag-runs?view=run-1');
    expect(runViewLink).toHaveAttribute('aria-current', 'page');
    expect(runViewLink.querySelector('svg')).toHaveClass('lucide-star');
    const executionsLink = screen.getByRole('link', { name: 'Executions' });
    expect(executionsLink).not.toHaveAttribute('aria-current');
  });

  it('renders starred artifact views for the current scope in the sidebar', () => {
    useViewsMock.mockImplementation((type?: ViewSpecType) => ({
      views:
        type === ViewSpecType.artifact
          ? [
              {
                id: 'artifact-1',
                name: 'Nightly reports',
                pinned: true,
              },
            ]
          : [],
    }));

    renderMenu('/artifacts?view=artifact-1');

    const artifactViewLink = screen.getByRole('link', {
      name: 'Nightly reports',
    });
    expect(artifactViewLink).toHaveAttribute(
      'href',
      '/artifacts?view=artifact-1'
    );
    expect(artifactViewLink).toHaveAttribute('aria-current', 'page');
    expect(artifactViewLink.querySelector('svg')).toHaveClass('lucide-star');
    const artifactsLink = screen.getByRole('link', { name: 'Artifacts' });
    expect(artifactsLink).not.toHaveAttribute('aria-current');
  });

  it('keeps Workflows selected when the active view is not starred', () => {
    useViewsMock.mockImplementation((type?: ViewSpecType) => ({
      views:
        type === ViewSpecType.workflow
          ? [
              {
                id: 'workflow-1',
                name: 'Production workflows',
                pinned: false,
              },
            ]
          : [],
    }));

    renderMenu('/dags?view=workflow-1');

    expect(
      screen.queryByRole('link', { name: 'Production workflows' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Workflows' })).toHaveAttribute(
      'aria-current',
      'page'
    );
  });

  it('uses Workflows as the selectable Definitions entry', () => {
    renderMenu('/dags');

    expect(screen.getByRole('link', { name: /workflows/i })).toHaveAttribute(
      'href',
      '/dags'
    );
    expect(screen.getByRole('link', { name: /workflows/i })).toHaveAttribute(
      'aria-current',
      'page'
    );
    expect(
      screen.queryByRole('link', { name: /definitions/i })
    ).not.toBeInTheDocument();
  });

  it('hides notifications for non-builtin auth without write permission', () => {
    renderMenu('/cockpit', {
      authMode: 'basic',
      permissions: { ...config.permissions, writeDags: false },
    });

    toggleGroup('Monitor');
    expect(
      screen.queryByRole('button', { name: 'Notifications' })
    ).not.toBeInTheDocument();
  });

  it.each([
    ['/dag-runs', 'Executions'],
    ['/dags/example', 'Workflows'],
    ['/queues', 'Queues'],
    ['/artifacts', 'Artifacts'],
    ['/system-status', 'System Status'],
    ['/event-logs', 'Events'],
    ['/audit-logs', 'Events'],
    ['/users', 'Users & API Keys'],
    ['/service-accounts/bot', 'Users & API Keys'],
    ['/terminal', 'System Status'],
  ])('marks %s as the active entry', (path, label) => {
    renderMenu(path);

    expect(screen.getByRole('link', { name: label })).toHaveAttribute(
      'aria-current',
      'page'
    );
  });
});
