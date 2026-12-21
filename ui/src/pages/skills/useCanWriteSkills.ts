// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { UserRole } from '@/api/v1/schema';
import { useAuth } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaceRole } from '@/contexts/NamespaceContext';
import { roleAtLeast } from '@/lib/workspaceAccess';

/**
 * Whether the user may change the skills of the namespace that requests here
 * address, as the server decides: the DAG write permission and the developer
 * role in that namespace, or the global role while namespaces are off. A
 * workspace grant does not count: skills belong to a namespace.
 */
export function useCanWriteSkills(): boolean {
  const config = useConfig();
  const { user } = useAuth();
  const namespaceRole = useNamespaceRole();
  if (!config.permissions.writeDags) return false;
  if (config.authMode !== 'builtin') return true;
  const role =
    namespaceRole !== undefined ? namespaceRole : (user?.role ?? null);
  return roleAtLeast(role, UserRole.developer);
}
