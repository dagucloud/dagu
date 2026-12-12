// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ClipboardList, Lock, ScrollText } from 'lucide-react';
import type { ReactElement, ReactNode } from 'react';
import { Link, matchPath, useLocation } from 'react-router-dom';
import { useHasFeature } from '@/hooks/useLicense';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

/**
 * Shows the event log and audit log pages as tabs of one page. A lock marks
 * the audit log tab while the license does not include audit logs.
 */
export function LogTabs({ children }: { children: ReactNode }): ReactElement {
  const { pathname } = useLocation();
  const { t, ts } = useI18n();
  const hasAudit = useHasFeature('audit');
  const tabs = [
    { to: '/event-logs', label: t('navigation.events'), Icon: ScrollText },
    {
      to: '/audit-logs',
      label: t('navigation.auditLogs'),
      Icon: ClipboardList,
      locked: !hasAudit,
    },
  ];

  return (
    <div className="flex h-full min-h-0 flex-col gap-4">
      <nav
        aria-label={ts('Logs')}
        className="inline-flex shrink-0 items-center self-start border-b border-border"
      >
        {tabs.map(({ to, label, Icon, locked }) => {
          const active = matchPath(to, pathname) !== null;
          return (
            <Link
              key={to}
              to={to}
              aria-current={active ? 'page' : undefined}
              className={cn(
                'inline-flex h-12 items-center gap-2 border-b-2 px-4 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                active
                  ? 'border-primary text-foreground [&_svg]:text-primary'
                  : 'border-transparent text-text-secondary hover:bg-muted hover:text-foreground'
              )}
            >
              <Icon className="size-4" />
              {label}
              {locked && (
                <>
                  <Lock aria-hidden className="size-3.5" />
                  <span className="sr-only">{`, ${ts('Not included')}`}</span>
                </>
              )}
            </Link>
          );
        })}
      </nav>
      <div className="min-h-0 flex-1">{children}</div>
    </div>
  );
}
