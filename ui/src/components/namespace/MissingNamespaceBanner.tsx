// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { NamespaceState } from '@/api/v1/schema';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useNamespaceLabel, useNamespaces } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import { findNamespace } from '@/lib/namespace';

const NAMESPACES_PATH = '/namespaces';

/**
 * Says that the DAG directory of the selected namespace is missing, so its
 * pages list no DAGs or wiki pages. Admins get a link to the namespaces page,
 * which lists the namespace as missing.
 */
export function MissingNamespaceBanner(): React.ReactElement | null {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const { pathname } = useLocation();
  const { enabled, namespaces, namespace } = useNamespaces();
  const label = useNamespaceLabel();
  const missing =
    enabled &&
    findNamespace(namespaces, namespace)?.state === NamespaceState.missing;
  if (!missing || pathname === NAMESPACES_PATH) return null;

  return (
    <div
      role="status"
      className="flex items-center gap-2 border-b border-warning/30 bg-warning/10 px-4 py-1.5 text-sm text-warning"
    >
      <AlertTriangle className="h-4 w-4 shrink-0" />
      <span>
        {ts(
          'The DAG directory of {namespace} is missing, so it shows no DAGs or wiki pages and is not scheduled.',
          { namespace: label }
        )}{' '}
        {isAdmin ? (
          <Link to={NAMESPACES_PATH} className="underline hover:no-underline">
            {ts('Open Namespaces')}
          </Link>
        ) : (
          ts('Ask an admin to restore its directory.')
        )}
      </span>
    </div>
  );
}
