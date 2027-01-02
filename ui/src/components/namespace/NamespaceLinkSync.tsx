// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import {
  UNSAFE_NavigationContext,
  useLocation,
  useNavigate,
  useSearchParams,
} from 'react-router-dom';
import { useRemoteNodeLinkPending } from '@/components/RemoteNodeLinkGate';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useI18n } from '@/i18n/I18nProvider';
import {
  findNamespace,
  linkedNamespace,
  NAMESPACE_PARAM,
  showsNamespaceResource,
} from '@/lib/namespace';

/**
 * Whether the history is at a newer location than the rendered one: the router
 * renders a navigation some time after it. The type of the navigator does not
 * name its location.
 */
function isAhead(navigator: object, renderedKey: string): boolean {
  const { location } = navigator as { location?: { key: string } };
  return location !== undefined && location.key !== renderedKey;
}

/**
 * Selects the namespace that the URL names with ?namespace=, so that a link to a
 * page of a namespace opens it there. A namespace the user cannot see leaves the
 * selection and says so. The URL of a page of one resource of a namespace
 * names the namespace shown, so that a copied address opens that resource and
 * not one of the same name in the reader's namespace.
 */
export function NamespaceLinkSync(): null {
  const [searchParams] = useSearchParams();
  const linked = linkedNamespace(searchParams)?.trim() ?? '';
  const { namespace, loaded, namespaces, selectNamespace } = useNamespaces();
  // The namespaces read for the selected node are not yet those of the node
  // that the link names.
  const nodePending = useRemoteNodeLinkPending();
  const location = useLocation();
  const navigate = useNavigate();
  const { navigator } = React.useContext(UNSAFE_NavigationContext);
  const { showToast } = useSimpleToast();
  const { t } = useI18n();
  // The link handled last, so that each link selects or reports once.
  const handled = React.useRef('');

  React.useEffect(() => {
    if (!linked) {
      handled.current = '';
      return;
    }
    // A node that lists no namespaces for the user has none to select.
    if (!namespace || !loaded || nodePending || handled.current === linked) {
      return;
    }
    handled.current = linked;
    const match = findNamespace(namespaces, linked);
    if (match) {
      // Selecting keeps the namespace for the next visit too.
      selectNamespace(match.name);
      return;
    }
    showToast(t('common.namespaceNotFound', { namespace: linked }), {
      variant: 'error',
    });
  }, [
    linked,
    loaded,
    namespace,
    namespaces,
    nodePending,
    selectNamespace,
    showToast,
    t,
  ]);

  // A link's namespace decides, also one the user cannot see: naming another
  // namespace in its place would point the address at a resource of the same
  // name there.
  const unnamed =
    loaded &&
    !nodePending &&
    !!namespace &&
    !linked &&
    showsNamespaceResource(location.pathname, location.search);
  React.useEffect(() => {
    // A write from a location that is no longer the latest would undo the
    // navigation. The effect runs again once that navigation renders.
    if (!unnamed || isAhead(navigator, location.key)) return;
    const query = new URLSearchParams(location.search);
    query.set(NAMESPACE_PARAM, namespace);
    // The state keeps a page opened over another, as a run over a list.
    navigate(
      { pathname: location.pathname, search: `?${query}`, hash: location.hash },
      { replace: true, state: location.state }
    );
  }, [location, navigate, navigator, namespace, unnamed]);

  return null;
}
