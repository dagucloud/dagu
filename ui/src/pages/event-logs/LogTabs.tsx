// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ClipboardList, Lock, ScrollText } from 'lucide-react';
import type { ReactElement, ReactNode } from 'react';
import { PageTabs } from '@/components/PageTabs';
import { useHasFeature } from '@/hooks/useLicense';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Shows the event log and audit log pages as tabs of one page. A lock marks
 * the audit log tab while the license does not include audit logs.
 */
export function LogTabs({ children }: { children: ReactNode }): ReactElement {
  const { t, ts } = useI18n();
  const hasAudit = useHasFeature('audit');

  return (
    <div className="flex h-full min-h-0 flex-col gap-4">
      <div className="shrink-0 border-b border-border">
        <PageTabs
          label={ts('Logs')}
          tabs={[
            {
              to: '/event-logs',
              text: t('navigation.events'),
              icon: <ScrollText className="size-4" />,
            },
            {
              to: '/audit-logs',
              text: t('navigation.auditLogs'),
              icon: <ClipboardList className="size-4" />,
              suffix: !hasAudit && (
                <>
                  <Lock aria-hidden className="size-3.5" />
                  <span className="sr-only">{`, ${ts('Not included')}`}</span>
                </>
              ),
            },
          ]}
        />
      </div>
      <div className="min-h-0 flex-1">{children}</div>
    </div>
  );
}
