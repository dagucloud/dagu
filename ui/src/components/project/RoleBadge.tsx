// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { UserRole } from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

/**
 * Shows the server-wide role of a user or API key in a list. One without a
 * server-wide role has roles in single projects only.
 */
export function RoleBadge({ role }: { role?: UserRole }): React.ReactElement {
  const { t } = useI18n();
  return (
    <span
      className={cn(
        'whitespace-nowrap rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground',
        role && 'capitalize'
      )}
    >
      {role ?? t('common.projectRolesOnly')}
    </span>
  );
}
