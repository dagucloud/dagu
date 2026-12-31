// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Activity,
  Bell,
  Blocks,
  BookOpen,
  Bot,
  Box,
  ClipboardList,
  FileCode2,
  CalendarDays,
  FileCog,
  FileText,
  FolderOpen,
  Folders,
  FolderTree,
  Gauge,
  History,
  KeyRound,
  Layers,
  Library,
  ListChecks,
  Monitor,
  MonitorPlay,
  Network,
  Package,
  Plug,
  ScrollText,
  Send,
  Server,
  Settings,
  Settings2,
  SlidersHorizontal,
  SquareTerminal,
  UserCog,
  Users,
  Webhook,
} from 'lucide-react';
import * as React from 'react';
import { UserRole } from '@/api/v1/schema';
import {
  useAuth,
  useCanAccessGitSync,
  useCanAccessSystemStatus,
  useCanChangeNotificationChannels,
  useCanManageAPIKeys,
  useCanManageProfiles,
  useCanManageWebhooks,
  useCanViewAuditLogs,
  useCanViewEventLogs,
  useIsAdmin,
} from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaceRole } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import {
  CONNECT_AGENT_PATH,
  useCanConnectAgent,
} from '@/hooks/useConnectAgent';
import { useI18n } from '@/i18n/I18nProvider';
import { roleAtLeast } from '@/lib/roles';

/** A page the current user can open from the app navigation. */
export type NavigationLink = {
  to: string;
  text: string;
  icon: React.ReactNode;
  /** Paths that also mark this link active; defaults to `to` and its children. */
  activePaths?: string[];
  /**
   * Pages reached through this link's page. The sidebar shows only this link,
   * active on any of them; the command palette lists each.
   */
  subpages?: NavigationLink[];
  /**
   * The sidebar lists the subpages under this entry, which opens and closes
   * the list in place of linking to its own page.
   */
  expandable?: boolean;
};

export type NavigationSection<T = NavigationLink> = {
  key: string;
  label: string;
  icon: React.ReactNode;
  items: T[];
};

/**
 * Returns the app's navigation destinations filtered by the current user's
 * permissions. Administration has its own link for admins. Sections with
 * no visible pages are omitted.
 */
export function useNavigationSections(): {
  mainItems: NavigationLink[];
  sections: NavigationSection[];
  administration?: NavigationLink;
} {
  const config = useConfig();
  const isAdmin = useIsAdmin();
  const { user } = useAuth();
  const namespaceRole = useNamespaceRole();
  const remoteNode = useRemoteNode();
  // These pages work on the selected namespace.
  const namespaceScopedRole =
    namespaceRole !== undefined ? namespaceRole : (user?.role ?? null);
  const canWrite =
    config.authMode !== 'builtin'
      ? config.permissions.writeDags
      : roleAtLeast(namespaceScopedRole, UserRole.developer);
  const canManageNotifications =
    config.authMode !== 'builtin'
      ? config.permissions.writeDags
      : roleAtLeast(namespaceScopedRole, UserRole.developer);
  const canAccessSystemStatus = useCanAccessSystemStatus();
  const canAccessGitSync = useCanAccessGitSync();
  const canManageWebhooks = useCanManageWebhooks();
  const canManageProfiles = useCanManageProfiles();
  const canViewEventLogs = useCanViewEventLogs();
  const canViewAuditLogs = useCanViewAuditLogs();
  const canManageAPIKeys = useCanManageAPIKeys();
  const canChangeNotificationChannels = useCanChangeNotificationChannels();
  const canConnectAgent = useCanConnectAgent();
  const { t } = useI18n();

  const mainItems: NavigationLink[] = [
    {
      to: '/',
      text: t('navigation.overview'),
      icon: <Gauge size={16} />,
      activePaths: ['/', '/dashboard', '/cockpit'],
    },
    {
      to: '/dags',
      text: t('navigation.workflows'),
      icon: <Network size={16} />,
    },
    {
      to: '/dag-runs',
      text: t('navigation.executions'),
      icon: <History size={16} />,
    },
    {
      to: '/queues',
      text: t('navigation.queues'),
      icon: <Layers size={16} />,
    },
  ];

  const sections: NavigationSection<NavigationLink | false>[] = [
    {
      key: 'resources',
      label: t('navigation.resources'),
      icon: <FolderOpen size={16} />,
      items: [
        {
          to: '/artifacts',
          text: t('navigation.artifacts'),
          icon: <Package size={16} />,
        },
        {
          to: '/wiki',
          text: t('navigation.wiki'),
          icon: <BookOpen size={16} />,
        },
        // The server reads the library on this node alone.
        remoteNode === 'local' && {
          to: '/library',
          text: t('navigation.library'),
          icon: <Library size={16} />,
        },
        {
          to: '/skills',
          text: t('navigation.skills'),
          icon: <FileText size={16} />,
        },
        // The server serves the sandboxes of its own host.
        remoteNode === 'local' && {
          to: '/sandboxes',
          text: t('navigation.sandboxes'),
          icon: <Box size={16} />,
        },
        canAccessGitSync && {
          to: '/files',
          text: t('navigation.files'),
          icon: <FolderTree size={16} />,
        },
      ],
    },
    {
      key: 'monitor',
      label: t('navigation.monitor'),
      icon: <Monitor size={16} />,
      items: [
        canAccessSystemStatus && {
          to: '/system-status',
          text: t('navigation.systemStatus'),
          icon: <Activity size={16} />,
        },
        canViewEventLogs &&
          withSubpages(
            {
              to: '/event-logs',
              text: t('navigation.events'),
              icon: <ScrollText size={16} />,
            },
            [
              canViewAuditLogs && {
                to: '/audit-logs',
                text: t('navigation.auditLogs'),
                icon: <ClipboardList size={16} />,
              },
            ]
          ),
        canManageNotifications &&
          withSubpages(
            {
              to: '/notifications',
              text: t('navigation.notifications'),
              icon: <Bell size={16} />,
              expandable: true,
            },
            [
              {
                to: '/notification-rules',
                text: t('navigation.rules'),
                icon: <ListChecks size={16} />,
              },
              canChangeNotificationChannels && {
                to: '/notification-channels',
                text: t('navigation.channels'),
                icon: <Send size={16} />,
              },
            ]
          ),
        // The page shows this server's workers, whose screens show the runs
        // of every namespace.
        isAdmin && {
          to: '/screens',
          text: t('navigation.screens'),
          icon: <MonitorPlay size={16} />,
        },
      ],
    },
    {
      key: 'configure',
      label: t('navigation.configure'),
      icon: <Settings2 size={16} />,
      items: [
        canWrite && {
          to: '/base-config',
          text: t('navigation.baseConfig'),
          icon: <FileCog size={16} />,
        },
        canManageProfiles && {
          to: '/profiles',
          text: t('navigation.profilesSecrets'),
          icon: <SlidersHorizontal size={16} />,
        },
        withSubpages(
          {
            to: '/integrations',
            text: t('navigation.integrations'),
            icon: <Blocks size={16} />,
            expandable: true,
          },
          [
            canConnectAgent && {
              to: CONNECT_AGENT_PATH,
              text: t('integrations.aiAgents'),
              icon: <Bot size={16} />,
            },
            config.connectionsEnabled === true && {
              to: '/connections',
              text: t('navigation.connections'),
              icon: <Plug size={16} />,
            },
            canManageWebhooks && {
              to: '/webhooks',
              text: t('navigation.webhooks'),
              icon: <Webhook size={16} />,
            },
            {
              to: '/api-docs',
              text: t('navigation.apiReference'),
              icon: <FileCode2 size={16} />,
            },
          ]
        ),
        {
          to: '/calendars',
          text: t('navigation.calendars'),
          icon: <CalendarDays size={16} />,
        },
        {
          to: '/nodes',
          text: t('navigation.nodes'),
          icon: <Server size={16} />,
        },
        // Admins find API keys under Administration.
        !isAdmin &&
          canManageAPIKeys && {
            to: '/api-keys',
            text: t('navigation.apiKeys'),
            icon: <KeyRound size={16} />,
          },
        !isAdmin &&
          canManageAPIKeys && {
            to: '/service-accounts',
            text: t('navigation.serviceAccounts'),
            icon: <UserCog size={16} />,
          },
      ],
    },
  ];

  return {
    mainItems,
    administration: isAdmin
      ? withSubpages(
          {
            to: '/administration',
            text: t('navigation.administration'),
            icon: <Settings size={16} />,
          },
          [
            {
              to: '/namespaces',
              text: t('navigation.namespaces'),
              icon: <Folders size={16} />,
            },
            config.authMode === 'builtin' && {
              to: '/users',
              text: t('navigation.users'),
              icon: <Users size={16} />,
            },
            config.authMode === 'builtin' && {
              to: '/api-keys',
              text: t('navigation.apiKeys'),
              icon: <KeyRound size={16} />,
            },
            config.authMode === 'builtin' && {
              to: '/service-accounts',
              text: t('navigation.serviceAccounts'),
              icon: <UserCog size={16} />,
            },
            {
              to: '/settings',
              text: t('navigation.settings'),
              icon: <Settings size={16} />,
            },
            config.terminalEnabled && {
              to: '/terminal',
              text: t('navigation.terminal'),
              icon: <SquareTerminal size={16} />,
            },
          ]
        )
      : undefined,
    sections: sections
      .map((section) => ({
        ...section,
        items: section.items.filter(
          (item): item is NavigationLink => item !== false
        ),
      }))
      .filter((section) => section.items.length > 0),
  };
}

/** Groups the visible pages under a link, which is active on any of them. */
function withSubpages(
  link: NavigationLink,
  pages: (NavigationLink | false)[]
): NavigationLink {
  const subpages = pages.filter(
    (page): page is NavigationLink => page !== false
  );
  return {
    ...link,
    activePaths: [link.to, ...subpages.map((page) => page.to)],
    subpages,
  };
}
