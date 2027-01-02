// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Activity,
  BookOpen,
  Bot,
  Box,
  CalendarDays,
  ClipboardList,
  Cloud,
  FileCode2,
  FileCog,
  FileText,
  FolderOpen,
  FolderTree,
  Folders,
  Gauge,
  Globe,
  History,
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
  ServerCog,
  Settings2,
  ShieldCheck,
  Share2,
  SlidersHorizontal,
  SquareTerminal,
  Webhook,
} from 'lucide-react';
import * as React from 'react';
import { UserRole } from '@/api/v1/schema';
import {
  useAuth,
  useCanAccessGitSync,
  useCanAccessSystemStatus,
  useCanChangeNotificationChannels,
  useCanManageProfiles,
  useCanManageWebhooks,
  useCanOpenTerminal,
  useCanViewAuditLogs,
  useCanViewEventLogs,
  useIsAdmin,
} from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaceRole } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useAccessPages } from '@/hooks/useAccessPages';
import {
  CONNECT_AGENT_PATH,
  useCanConnectAgent,
} from '@/hooks/useConnectAgent';
import { useI18n } from '@/i18n/I18nProvider';
import type { PageOf, PageScope } from '@/lib/pageScope';
import { roleAtLeast } from '@/lib/roles';

/** A page the current user can open from the app navigation. */
export type NavigationLink = {
  to: string;
  text: string;
  icon: React.ReactNode;
  /** Other words the command palette finds this page by. */
  keywords?: string[];
  /** Paths that also mark this link active; defaults to `to` and its children. */
  activePaths?: string[];
  /**
   * Pages reached through this link's page. The sidebar shows only this link,
   * active on any of them; the command palette lists each.
   */
  subpages?: NavigationLink[];
};

/** A link to a page of one scope. */
export type ScopedLink<Scope extends PageScope> = NavigationLink & {
  to: PageOf<Scope>;
};

/** Pages of one scope under a common name. */
export type NavigationSection<Link = NavigationLink> = {
  key: string;
  scope: PageScope;
  label: string;
  icon: React.ReactNode;
  items: Link[];
};

// Its type keeps a page out of a section of the other scope.
type SectionOf<Scope extends PageScope> = Omit<
  NavigationSection<ScopedLink<Scope> | false>,
  'scope'
>;

/**
 * Returns the app's navigation destinations filtered by the current user's
 * permissions: the main pages and sections of the selected namespace, then
 * the sections of the server. Sections with no visible pages are omitted.
 */
export function useNavigationSections(): {
  mainItems: NavigationLink[];
  sections: NavigationSection[];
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
  const canChangeNotificationChannels = useCanChangeNotificationChannels();
  const canConnectAgent = useCanConnectAgent();
  const canOpenTerminal = useCanOpenTerminal();
  const accessPages = useAccessPages();
  const { t, ts } = useI18n();

  const mainItems: (ScopedLink<'namespace'> | false)[] = [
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
    canViewEventLogs && {
      to: '/event-logs',
      text: t('navigation.events'),
      icon: <ScrollText size={16} />,
    },
  ];

  const namespaceSections: SectionOf<'namespace'>[] = [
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
        {
          to: '/skills',
          text: t('navigation.skills'),
          icon: <FileText size={16} />,
        },
        canAccessGitSync && {
          to: '/files',
          text: t('navigation.files'),
          icon: <FolderTree size={16} />,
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
        canManageNotifications && {
          to: '/notification-rules',
          text: t('navigation.notificationRules'),
          icon: <ListChecks size={16} />,
        },
        {
          to: '/nodes',
          text: t('navigation.nodes'),
          icon: <Server size={16} />,
        },
      ],
    },
  ];

  const serverSections: SectionOf<'server'>[] = [
    {
      key: 'monitor',
      label: t('navigation.monitor'),
      icon: <Monitor size={16} />,
      items: [
        canAccessSystemStatus &&
          withSubpages(
            {
              to: '/system-status',
              text: t('navigation.systemStatus'),
              icon: <Activity size={16} />,
            },
            [
              canOpenTerminal && {
                to: '/terminal',
                text: t('navigation.terminal'),
                icon: <SquareTerminal size={16} />,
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
        // The server serves the sandboxes of its own host.
        remoteNode === 'local' && {
          to: '/sandboxes',
          text: t('navigation.sandboxes'),
          icon: <Box size={16} />,
        },
        canViewAuditLogs && {
          to: '/audit-logs',
          text: t('navigation.auditLogs'),
          icon: <ClipboardList size={16} />,
        },
      ],
    },
    // What every namespace uses.
    {
      key: 'shared',
      label: t('navigation.shared'),
      icon: <Share2 size={16} />,
      items: [
        // The server reads the library on this node alone.
        remoteNode === 'local' && {
          to: '/library',
          text: t('navigation.library'),
          icon: <Library size={16} />,
        },
        {
          to: '/calendars',
          text: t('navigation.calendars'),
          icon: <CalendarDays size={16} />,
        },
        canManageNotifications &&
          canChangeNotificationChannels && {
            to: '/notification-channels',
            text: t('navigation.notificationChannels'),
            icon: <Send size={16} />,
          },
        {
          to: '/api-docs',
          text: t('navigation.apiReference'),
          icon: <FileCode2 size={16} />,
        },
      ],
    },
    {
      key: 'server',
      label: t('navigation.serverSettings'),
      icon: <ServerCog size={16} />,
      items: [
        accessPages.length > 0 &&
          withSubpages(
            {
              to: '/access',
              text: t('navigation.access'),
              icon: <ShieldCheck size={16} />,
            },
            accessPages
          ),
        isAdmin && {
          to: '/namespaces',
          text: t('navigation.namespaces'),
          icon: <Folders size={16} />,
        },
        isAdmin && {
          to: '/remote-nodes',
          text: t('navigation.remoteNodes'),
          icon: <Globe size={16} />,
        },
        canConnectAgent && {
          to: CONNECT_AGENT_PATH,
          text: t('integrations.aiAgents'),
          icon: <Bot size={16} />,
          // The page stays once its dialog closes.
          activePaths: ['/integrations'],
        },
        isAdmin && {
          to: '/license',
          text: t('navigation.license'),
          icon: <Cloud size={16} />,
          keywords: ['license', ts('License'), ts('Plan')],
        },
      ],
    },
  ];

  return {
    mainItems: mainItems.filter((item) => item !== false),
    sections: [
      ...visibleSections('namespace', namespaceSections),
      ...visibleSections('server', serverSections),
    ],
  };
}

function visibleSections<Scope extends PageScope>(
  scope: Scope,
  sections: SectionOf<Scope>[]
): NavigationSection[] {
  return sections
    .map((section) => ({
      ...section,
      scope,
      items: section.items.filter((item) => item !== false),
    }))
    .filter((section) => section.items.length > 0);
}

/** Groups the visible pages under a link, which is active on any of them. */
function withSubpages(
  link: ScopedLink<'server'>,
  pages: (ScopedLink<'server'> | false)[]
): ScopedLink<'server'> {
  const subpages = pages.filter((page) => page !== false);
  return {
    ...link,
    activePaths: [link.to, ...subpages.map((page) => page.to)],
    subpages,
  };
}
