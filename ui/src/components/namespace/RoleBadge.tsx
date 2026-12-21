// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components, UserRole } from '@/api/v1/schema';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { namespaceAccessOf } from './NamespaceAccessEditor';

type WorkspaceAccess = components['schemas']['WorkspaceAccess'];

/**
 * Shows the role of a user or API key in a list. While namespaces are on, one
 * limited to no workspace has roles in single namespaces only, though the API
 * reports the role viewer for it.
 */
export function RoleBadge({
  role,
  workspaceAccess,
}: {
  role: UserRole;
  workspaceAccess?: WorkspaceAccess;
}): React.ReactElement {
  const { t } = useI18n();
  const { enabled } = useNamespaces();
  const namespaceRolesOnly =
    enabled && namespaceAccessOf(role, workspaceAccess).role === null;
  return (
    <span
      className={cn(
        'whitespace-nowrap rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground',
        !namespaceRolesOnly && 'capitalize'
      )}
    >
      {namespaceRolesOnly ? t('common.namespaceRolesOnly') : role}
    </span>
  );
}
