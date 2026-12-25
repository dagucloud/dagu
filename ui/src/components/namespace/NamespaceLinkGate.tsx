// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import { useLocation, type Location } from 'react-router-dom';
import { NotFoundState } from '@/components/PageStates';
import { useNamespaceLabel, useNamespaces } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import {
  findNamespace,
  linkedNamespace,
  namespaceLink,
  namespaceResourceList,
} from '@/lib/namespace';

/**
 * Stands in for the page of one resource of a namespace whose link names a
 * namespace the user cannot see, the same for one that does not exist. The
 * selection stays, and the page never shows the resource of the same name
 * in the selected namespace, which the user could run by mistake. A list page
 * shows the selected namespace's list.
 */
export function NamespaceLinkGate({
  location,
  children,
}: {
  /** The location of the page; the router's when unset. */
  location?: Location;
  children: ReactNode;
}): ReactNode {
  const routerLocation = useLocation();
  const { pathname, search } = location ?? routerLocation;
  const { loaded, error, namespaces, namespace } = useNamespaces();
  const shown = useNamespaceLabel();
  const { t, ts } = useI18n();
  const linked = linkedNamespace(new URLSearchParams(search))?.trim() ?? '';
  const list = namespaceResourceList(pathname);
  // A node that lists no namespaces for the user answers for its default one.
  if (!namespace || !linked || !list) return children;
  // A failed reload keeps the list read before. Without any list, the page
  // waits for it; when it failed, the requests name the linked namespace, and
  // the server answers for one the user cannot see as for a missing one.
  if (namespaces.length === 0 && !loaded) return error ? children : null;
  if (findNamespace(namespaces, linked)) return children;
  return (
    <NotFoundState
      title={ts('Namespace not found')}
      description={t('common.namespaceNotFound', { namespace: linked })}
      // A user with no role in any namespace has no list to open.
      action={
        namespaces.length > 0
          ? {
              to: namespaceLink(list, namespace),
              label: ts('Open {namespace}', { namespace: shown }),
            }
          : undefined
      }
    />
  );
}
