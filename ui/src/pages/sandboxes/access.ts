// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { UserRole, type components } from '@/api/v1/schema';
import { useAuth, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { findNamespace } from '@/lib/namespace';
import { normalizeAccess, roleAtLeast } from '@/lib/workspaceAccess';

type Sandbox = components['schemas']['Sandbox'];

/** What the user may do with the sandboxes of a namespace. */
export type SandboxRights = { stop: boolean; delete: boolean };

/**
 * Returns what the user may do with each sandbox, as the server decides:
 * stop with the right to run the DAGs of its namespace, delete as its admin.
 * The sandboxes of a namespace that no longer exists, or that only the host
 * of a worker holds, which only a user who sees every namespace sees, take
 * the role of the user in every namespace.
 */
export function useSandboxRights(): (sandbox: Sandbox) => SandboxRights {
  const config = useConfig();
  const { user } = useAuth();
  const { enabled: namespacesOn, namespaces } = useNamespaces();
  return (sandbox) => {
    if (config.authMode !== 'builtin') {
      return { stop: config.permissions.runDags, delete: true };
    }
    const existing =
      namespacesOn && !sandbox.deletedNamespaceId && !sandbox.hostNamespaceId
        ? findNamespace(namespaces, sandbox.namespace)
        : undefined;
    const everyNamespace =
      user && normalizeAccess(user.workspaceAccess).all ? user.role : null;
    const role = namespacesOn
      ? (existing?.role ?? everyNamespace)
      : (user?.role ?? null);
    return {
      stop: config.permissions.runDags && roleAtLeast(role, UserRole.operator),
      delete: roleAtLeast(role, UserRole.admin),
    };
  };
}

/**
 * Why the web terminal cannot open a shell in a sandbox of a node: the
 * server has no built-in authentication, which tells apart the people who
 * use the terminal, it does not let people write and run DAGs, or the node
 * is remote, while the terminal opens on this server.
 */
export type TerminalBlock = 'no-builtin-auth' | 'no-dag-changes' | 'remote';

/**
 * How the user can get a shell in a sandbox: null when they may not, as
 * only an admin may, in a namespace that exists; 'open' when the web
 * terminal opens it; else why it cannot, and the user runs the command of
 * the shell on the host.
 */
export type ShellAccess = null | 'open' | TerminalBlock;

/**
 * Returns the access to a shell in the sandboxes of namespace on
 * remoteNode, also in one that does not exist yet, which the shell makes.
 * namespace is empty while namespaces are off, and for a namespace that no
 * longer exists, where no shell opens.
 */
export function useShellAccess(
  remoteNode: string,
  namespace: string
): ShellAccess {
  const isAdmin = useIsAdmin();
  const { authMode, permissions } = useConfig();
  const { enabled: namespacesOn, namespaces } = useNamespaces();
  if (!isAdmin) return null;
  if (namespacesOn && !findNamespace(namespaces, namespace)) return null;
  if (remoteNode !== 'local') return 'remote';
  // terminal.enabled governs only the shell of the host of the server.
  if (authMode !== 'builtin') return 'no-builtin-auth';
  return permissions.writeDags && permissions.runDags
    ? 'open'
    : 'no-dag-changes';
}

/**
 * Whether Dagu ever starts a sandbox on a host of remoteNode: false where
 * nothing that the host adds helps, as on Windows, and undefined while that
 * is not known. host is the ID of the host of a worker, or empty for the
 * host of the node's server. The page config tells it for the host of this
 * server, and checkSupported, the answer of the check of the host, for
 * another.
 */
export function useHostSupported(
  remoteNode: string,
  host: string,
  checkSupported?: boolean
): boolean | undefined {
  const { sandboxSupported } = useConfig();
  return remoteNode === 'local' && !host ? sandboxSupported : checkSupported;
}
