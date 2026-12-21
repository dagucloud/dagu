// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import { Link, useNavigate, type LinkProps } from 'react-router-dom';
import {
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { namespaceLink } from '@/lib/namespace';
import { peekPageURL, type PeekTarget } from './peekParams';
import { useShowPeek } from './usePeekOrOpen';

type Props = Omit<LinkProps, 'to'> & {
  /** What the link opens; `target` stays the attribute of the anchor. */
  peek: PeekTarget;
  remoteNode?: string;
  /** The namespace of the target, when it is not the page's. */
  namespace?: string;
};

/**
 * A link to the full page of a peek target, in the namespace of the page. A
 * plain primary click shows it where one can show; a middle, Ctrl, Cmd,
 * Shift or Alt click keeps the native behavior of the link.
 */
export function PeekLink({
  peek,
  remoteNode,
  namespace,
  onClick,
  ...props
}: Props): ReactElement {
  const node = useRemoteNode(remoteNode);
  const pageNamespace = useRequestNamespace();
  const { selectNamespace } = useNamespaces();
  const navigate = useNavigate();
  const showPeek = useShowPeek();
  // A target of another namespace opens in that namespace, which the peek of
  // this page cannot show.
  const otherNamespace =
    !!pageNamespace && !!namespace && namespace !== pageNamespace;
  const to = namespaceLink(
    peekPageURL(peek, node),
    pageNamespace && (namespace || pageNamespace)
  );
  return (
    <Link
      {...props}
      to={to}
      onClick={(event) => {
        onClick?.(event);
        if (
          event.defaultPrevented ||
          event.button !== 0 ||
          event.ctrlKey ||
          event.metaKey ||
          event.shiftKey ||
          event.altKey
        ) {
          return;
        }
        if (otherNamespace) {
          // The page opens in its namespace from its first render, as after a
          // switch: rendered in the page's namespace first, it would read the
          // target there.
          event.preventDefault();
          selectNamespace(namespace);
          navigate(to);
          return;
        }
        if (showPeek(peek)) event.preventDefault();
      }}
    />
  );
}
