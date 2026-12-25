// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { type ReactNode, useContext, useEffect, useRef } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { AppBarContext } from '@/contexts/AppBarContext';

const REMOTE_NODE_PARAM = 'remoteNode';

// The pages of the resources of the node that their address names: those
// of sandboxes, as a sandbox of the same name on another node is another
// sandbox. The router matches paths without regard to case.
const NODE_PAGE = /^\/sandboxes(\/|$)/i;

type NodeLink = {
  /** The node that the address names on a page of NODE_PAGE, or ''. */
  linked: string;
  /** The node that the app bar selects. */
  selected: string;
  /** Whether the app bar can select linked and does not select it yet. */
  pending: boolean;
};

function useNodeLink(): NodeLink {
  const { pathname, search } = useLocation();
  const { remoteNodes, selectedRemoteNode } = useContext(AppBarContext);
  const linked = NODE_PAGE.test(pathname)
    ? (new URLSearchParams(search).get(REMOTE_NODE_PARAM)?.trim() ?? '')
    : '';
  const selected = selectedRemoteNode?.trim() || 'local';
  return {
    linked,
    selected,
    pending:
      linked !== '' && linked !== selected && remoteNodes.includes(linked),
  };
}

/**
 * Whether the app bar has yet to select the node that the address names.
 * Until it does, the namespaces of the app, which it reads for the selected
 * node, are not those of the page.
 */
export function useRemoteNodeLinkPending(): boolean {
  return useNodeLink().pending;
}

/**
 * Shows a page of sandboxes whose address names a node only once the app
 * bar selects that node, so that the page and the namespaces that the app
 * reads for it belong to one node. A new address selects its node, which
 * the app bar keeps for the next visit too. A node that the user picks
 * afterwards takes the node out of the address, so that the page follows
 * the pick. A node that the app bar does not offer stays in the address,
 * and the page shows what the server answers for it.
 */
export function RemoteNodeLinkGate({
  children,
}: {
  children: ReactNode;
}): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const { selectRemoteNode } = useContext(AppBarContext);
  const { linked, selected, pending } = useNodeLink();
  // The address and the selection handled last, which tell a new address
  // from a node that the user picked.
  const handled = useRef({ linked: '', selected });

  useEffect(() => {
    const previous = handled.current;
    handled.current = { linked, selected };
    if (!linked || linked === selected) return;
    if (linked === previous.linked && selected !== previous.selected) {
      const query = new URLSearchParams(location.search);
      query.delete(REMOTE_NODE_PARAM);
      const search = query.toString();
      navigate(
        {
          pathname: location.pathname,
          search: search ? `?${search}` : '',
          hash: location.hash,
        },
        { replace: true, state: location.state }
      );
      return;
    }
    if (pending) selectRemoteNode(linked);
  }, [linked, location, navigate, pending, selectRemoteNode, selected]);

  return pending ? null : children;
}
