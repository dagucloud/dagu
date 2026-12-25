// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbList,
  BreadcrumbSeparator,
} from '@/components/ui/breadcrumb';
import { Button } from '@/components/ui/button';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { linkedNamespace, namespaceLink } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import { useI18n } from '@/i18n/I18nProvider';
import { translate, type TranslationKey } from '@/i18n/messages';
import { Home } from 'lucide-react';
import React from 'react';
import { Link, useLocation } from 'react-router-dom';

type BreadcrumbItemData = {
  label: string;
  to: string;
};

const STATIC_ROUTE_LABELS: Record<string, TranslationKey> = {
  '/': 'navigation.overview',
  '/home': 'navigation.home',
  '/dashboard': 'navigation.timeline',
  '/cockpit': 'navigation.cockpit',
  '/api-docs': 'navigation.apiReference',
  '/integrations': 'navigation.integrations',
  '/notifications': 'navigation.notifications',
  '/notification-rules': 'navigation.notificationRules',
  '/notification-channels': 'navigation.notificationChannels',
  '/incidents': 'navigation.incidents',
  '/incident-providers': 'navigation.incidentConnections',
  '/incident-policies': 'navigation.incidentRouting',
  '/dags': 'navigation.workflows',
  '/library': 'navigation.library',
  '/skills': 'navigation.skills',
  '/sandboxes': 'navigation.sandboxes',
  '/search': 'navigation.search',
  '/base-config': 'navigation.baseConfig',
  '/calendars': 'navigation.calendars',
  '/connections': 'navigation.connections',
  '/nodes': 'navigation.nodes',
  '/wiki': 'navigation.wiki',
  '/queues': 'navigation.queues',
  '/dag-runs': 'navigation.executions',
  '/artifacts': 'navigation.artifacts',
  '/system-status': 'navigation.systemStatus',
  '/screens': 'navigation.screens',
  '/users': 'navigation.users',
  '/namespaces': 'navigation.namespaces',
  '/administration': 'navigation.administration',
  '/remote-nodes': 'navigation.remoteNodes',
  '/api-keys': 'navigation.apiKeys',
  '/service-accounts': 'navigation.serviceAccounts',
  '/webhooks': 'navigation.webhooks',
  '/terminal': 'navigation.terminal',
  '/event-logs': 'navigation.events',
  '/audit-logs': 'navigation.auditLogs',
  '/license': 'navigation.license',
  '/settings': 'navigation.settings',
  '/git-sync': 'navigation.gitSync',
};

// Top-level routes that exist but have no static label above.
const UNLABELED_ROUTE_ROOTS = new Set([
  'backfills',
  'docs',
  'login',
  'profiles',
  'secrets',
  'setup',
]);

function isKnownRouteRoot(segment: string): boolean {
  return (
    UNLABELED_ROUTE_ROOTS.has(segment) || `/${segment}` in STATIC_ROUTE_LABELS
  );
}

type Translate = (key: TranslationKey) => string;

function decodePathSegment(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

// The query that keeps the remote node that a page's link names, or none.
function remoteNodeQuery(search: string): string {
  const remoteNode = new URLSearchParams(search).get('remoteNode');
  return remoteNode ? `?remoteNode=${encodeURIComponent(remoteNode)}` : '';
}

function humanizePathSegment(segment: string): string {
  return decodePathSegment(segment)
    .replace(/[-_]+/g, ' ')
    .replace(/\b\w/g, (char) => char.toUpperCase());
}

// Workflow page sections that have a catalog name. The others are shown as
// their path segment.
const DAG_SECTION_KEYS: Record<string, TranslationKey> = {
  executions: 'navigation.executions',
  wiki: 'navigation.wiki',
  notifications: 'navigation.notifications',
  incidents: 'navigation.incidents',
  webhook: 'navigation.webhooks',
};

export function getBreadcrumbItems(
  pathname: string,
  t: Translate = (key) => translate('en', key),
  search = '',
  connectionsEnabled = false,
  namespacesEnabled = false,
  isAdmin = true,
  sandboxEnabled = false
): BreadcrumbItemData[] {
  const normalized = pathname.replace(/\/+$/, '') || '/';
  const segments = normalized.split('/').filter(Boolean);
  const items: BreadcrumbItemData[] = [
    { label: t('navigation.home'), to: '/home' },
  ];

  if (normalized === '/home') {
    return items;
  }

  if (normalized === '/') {
    return [...items, { label: t('navigation.overview'), to: '/' }];
  }

  if (segments[0] === 'dags') {
    items.push({ label: t('navigation.workflows'), to: '/dags' });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/dags/${segments[1]}`,
      });
    }
    if (segments[2]) {
      const sectionKey = DAG_SECTION_KEYS[segments[2]];
      items.push({
        label: sectionKey ? t(sectionKey) : humanizePathSegment(segments[2]),
        to: `/dags/${segments[1]}/${segments[2]}`,
      });
    }
    return items;
  }

  if (segments[0] === 'calendars') {
    // A calendar page on another node keeps that node in its crumbs.
    const query = remoteNodeQuery(search);
    items.push({ label: t('navigation.calendars'), to: `/calendars${query}` });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/calendars/${segments[1]}${query}`,
      });
    }
    return items;
  }

  // While connections or sandboxes are off, their pages do not exist.
  if (
    (segments[0] === 'connections' && !connectionsEnabled) ||
    (segments[0] === 'sandboxes' && !sandboxEnabled)
  ) {
    items.push({ label: t('navigation.pageNotFound'), to: normalized });
    return items;
  }

  // While namespaces are off, their pages do not exist.
  if (
    (segments[0] === 'namespaces' || segments[0] === 'library') &&
    !namespacesEnabled
  ) {
    items.push({ label: t('navigation.pageNotFound'), to: normalized });
    return items;
  }

  if (normalized === '/namespaces/migration-report') {
    items.push(
      { label: t('navigation.administration'), to: '/administration' },
      { label: t('navigation.namespaces'), to: '/namespaces' },
      { label: t('navigation.migrationReport'), to: normalized }
    );
    return items;
  }

  if (segments[0] === 'library') {
    items.push({ label: t('navigation.library'), to: '/library' });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/library/${segments[1]}`,
      });
    }
    return items;
  }

  if (segments[0] === 'skills') {
    // A skill's name is unique only in its namespace.
    const namespace = linkedNamespace(new URLSearchParams(search)) ?? '';
    items.push({
      label: t('navigation.skills'),
      to: namespaceLink('/skills', namespace),
    });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: namespaceLink(`/skills/${segments[1]}`, namespace),
      });
    }
    return items;
  }

  if (segments[0] === 'sandboxes') {
    // The list holds the sandboxes of every namespace of a node. The query
    // of a sandbox's page names its node and namespace.
    items.push({
      label: t('navigation.sandboxes'),
      to: `/sandboxes${remoteNodeQuery(search)}`,
    });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/sandboxes/${segments[1]}${search}`,
      });
    }
    return items;
  }

  if (segments[0] === 'connections') {
    // A connection's name is unique only in its workspace.
    const workspace = new URLSearchParams(search).get('workspace');
    const query = workspace
      ? `?workspace=${encodeURIComponent(workspace)}`
      : '';
    items.push({
      label: t('navigation.connections'),
      to: `/connections${query}`,
    });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/connections/${segments[1]}${query}`,
      });
    }
    return items;
  }

  if (segments[0] === 'dag-runs') {
    items.push({ label: t('navigation.executions'), to: '/dag-runs' });
    return items;
  }

  // A backfill has no list page of its own: it sits with the runs it makes.
  if (segments[0] === 'backfills') {
    items.push({ label: t('navigation.executions'), to: '/dag-runs' });
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/backfills/${segments[1]}`,
      });
    }
    return items;
  }

  if (segments[0] === 'queues') {
    items.push(
      { label: t('navigation.executions'), to: '/dag-runs' },
      { label: t('navigation.queues'), to: '/queues' }
    );
    if (segments[1]) {
      items.push({
        label: decodePathSegment(segments[1]),
        to: `/queues/${segments[1]}`,
      });
    }
    return items;
  }

  if (segments[0] === 'wiki' || segments[0] === 'docs') {
    items.push(
      { label: t('navigation.workflows'), to: '/dags' },
      { label: t('navigation.wiki'), to: '/wiki' }
    );
    let wikiPath = '/wiki';
    for (const segment of segments.slice(1)) {
      wikiPath += `/${segment}`;
      items.push({ label: decodePathSegment(segment), to: wikiPath });
    }
    return items;
  }

  if (
    [
      'users',
      'namespaces',
      'administration',
      'remote-nodes',
      'api-keys',
      'service-accounts',
      'terminal',
      'license',
      'settings',
    ].includes(segments[0] ?? '')
  ) {
    // Administration is an admin page; others reach these pages directly.
    if (normalized !== '/administration' && isAdmin) {
      items.push({
        label: t('navigation.administration'),
        to: '/administration',
      });
    }
    // A service account's page sits under the list, which names it.
    const root = `/${segments[0] ?? ''}`;
    items.push({
      label:
        (STATIC_ROUTE_LABELS[root]
          ? t(STATIC_ROUTE_LABELS[root])
          : undefined) ?? humanizePathSegment(segments[0] ?? ''),
      to: root,
    });
    return items;
  }

  if (
    ['system-status', 'screens', 'event-logs', 'audit-logs'].includes(
      segments[0] ?? ''
    )
  ) {
    items.push({ label: t('navigation.monitor'), to: '/system-status' });
    items.push({
      label:
        (STATIC_ROUTE_LABELS[normalized]
          ? t(STATIC_ROUTE_LABELS[normalized])
          : undefined) ?? humanizePathSegment(segments[0] ?? ''),
      to: normalized,
    });
    return items;
  }

  if (['integrations', 'webhooks', 'api-docs'].includes(segments[0] ?? '')) {
    if (normalized !== '/integrations') {
      items.push({
        label: t('navigation.integrations'),
        to: '/integrations',
      });
    }
    items.push({
      label:
        (STATIC_ROUTE_LABELS[normalized]
          ? t(STATIC_ROUTE_LABELS[normalized])
          : undefined) ?? humanizePathSegment(segments[0] ?? ''),
      to: normalized,
    });
    return items;
  }

  if (
    ['notifications', 'notification-rules', 'notification-channels'].includes(
      segments[0] ?? ''
    )
  ) {
    if (normalized !== '/notifications') {
      items.push({
        label: t('navigation.notifications'),
        to: '/notifications',
      });
    }
    items.push({
      label:
        (STATIC_ROUTE_LABELS[normalized]
          ? t(STATIC_ROUTE_LABELS[normalized])
          : undefined) ?? humanizePathSegment(segments[0] ?? ''),
      to: normalized,
    });
    return items;
  }

  if (
    ['incidents', 'incident-providers', 'incident-policies'].includes(
      segments[0] ?? ''
    )
  ) {
    if (normalized !== '/incidents') {
      items.push({ label: t('navigation.incidents'), to: '/incidents' });
    }
    items.push({
      label:
        (STATIC_ROUTE_LABELS[normalized]
          ? t(STATIC_ROUTE_LABELS[normalized])
          : undefined) ?? humanizePathSegment(segments[0] ?? ''),
      to: normalized,
    });
    return items;
  }

  if (segments[0] === 'views' && segments[1]) {
    items.push(
      { label: t('navigation.cockpit'), to: '/cockpit' },
      {
        label: decodePathSegment(segments[1]),
        to: `/views/${segments[1]}`,
      }
    );
    return items;
  }

  const exactLabel = STATIC_ROUTE_LABELS[normalized];
  if (exactLabel) {
    items.push({ label: t(exactLabel), to: normalized });
    return items;
  }

  if (!isKnownRouteRoot(segments[0] ?? '')) {
    items.push({ label: t('navigation.pageNotFound'), to: normalized });
    return items;
  }

  for (let index = 0; index < segments.length; index += 1) {
    const path = `/${segments.slice(0, index + 1).join('/')}`;
    items.push({
      label:
        (STATIC_ROUTE_LABELS[path]
          ? t(STATIC_ROUTE_LABELS[path])
          : undefined) ?? humanizePathSegment(segments[index] ?? ''),
      to: path,
    });
  }

  return items;
}

export function ContentNavigation({
  pathname,
}: {
  pathname: string;
}): React.ReactElement {
  const { t } = useI18n();
  const { search } = useLocation();
  const connectionsEnabled = useConfig().connectionsEnabled === true;
  const sandboxEnabled = useConfig().sandboxEnabled === true;
  const { enabled: namespacesEnabled } = useNamespaces();
  const isAdmin = useIsAdmin();
  const items = getBreadcrumbItems(
    pathname,
    t,
    search,
    connectionsEnabled,
    namespacesEnabled,
    isAdmin,
    sandboxEnabled
  );

  return (
    <div className="hidden min-h-12 items-center gap-3 border-b border-border bg-background/95 px-4 md:flex">
      <Button asChild variant="ghost" size="icon-sm" className="shrink-0">
        <Link to="/home" aria-label={t('navigation.contentHome')}>
          <Home className="h-4 w-4" />
        </Link>
      </Button>
      <Breadcrumb className="min-w-0">
        <BreadcrumbList className="min-w-0 flex-nowrap overflow-hidden">
          {items.map((item, index) => {
            const isLast = index === items.length - 1;
            return (
              <React.Fragment key={`${item.label}-${index}`}>
                {index > 0 && (
                  <BreadcrumbSeparator className="shrink-0 text-muted-foreground/50">
                    /
                  </BreadcrumbSeparator>
                )}
                <BreadcrumbItem className="min-w-0">
                  <Link
                    to={item.to}
                    aria-current={isLast ? 'page' : undefined}
                    className={cn(
                      'block truncate hover:text-foreground',
                      isLast
                        ? 'font-medium text-foreground'
                        : 'text-muted-foreground',
                      item.label.length > 28 && 'max-w-[28ch]'
                    )}
                  >
                    {item.label}
                  </Link>
                </BreadcrumbItem>
              </React.Fragment>
            );
          })}
        </BreadcrumbList>
      </Breadcrumb>
    </div>
  );
}
