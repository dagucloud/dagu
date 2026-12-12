// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components, UserRole } from '@/api/v1/schema';
import { useProjects } from '@/contexts/ProjectContext';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { projectAccessOf } from './ProjectAccessEditor';

type WorkspaceAccess = components['schemas']['WorkspaceAccess'];

/**
 * Shows the role of a user or API key in a list. While projects are on, one
 * limited to no workspace has roles in single projects only, though the API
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
  const { enabled } = useProjects();
  const projectRolesOnly =
    enabled && projectAccessOf(role, workspaceAccess).role === null;
  return (
    <span
      className={cn(
        'whitespace-nowrap rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground',
        !projectRolesOnly && 'capitalize'
      )}
    >
      {projectRolesOnly ? t('common.projectRolesOnly') : role}
    </span>
  );
}
