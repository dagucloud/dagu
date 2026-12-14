// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { UserRole } from '@/api/v1/schema';
import { useAuth } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useProjectRole } from '@/contexts/ProjectContext';
import { roleAtLeast } from '@/lib/workspaceAccess';

/**
 * Whether the user may change the skills of the project that requests here
 * address, as the server decides: the DAG write permission and the developer
 * role in that project, or the global role while projects are off. A
 * workspace grant does not count: skills belong to a project.
 */
export function useCanWriteSkills(): boolean {
  const config = useConfig();
  const { user } = useAuth();
  const projectRole = useProjectRole();
  if (!config.permissions.writeDags) return false;
  if (config.authMode !== 'builtin') return true;
  const role = projectRole !== undefined ? projectRole : (user?.role ?? null);
  return roleAtLeast(role, UserRole.developer);
}
