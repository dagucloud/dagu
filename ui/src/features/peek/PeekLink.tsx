// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import { Link, type LinkProps } from 'react-router-dom';
import { useRequestProject } from '@/contexts/ProjectContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { projectLink } from '@/lib/project';
import { peekPageURL, type PeekTarget } from './peekParams';
import { useShowPeek } from './usePeekOrOpen';

type Props = Omit<LinkProps, 'to'> & {
  /** What the link opens; `target` stays the attribute of the anchor. */
  peek: PeekTarget;
  remoteNode?: string;
  /** The project of the target, when it is not the page's. */
  project?: string;
};

/**
 * A link to the full page of a peek target, in the project of the page. A
 * plain primary click shows it where one can show; a middle, Ctrl, Cmd,
 * Shift or Alt click keeps the native behavior of the link.
 */
export function PeekLink({
  peek,
  remoteNode,
  project,
  onClick,
  ...props
}: Props): ReactElement {
  const node = useRemoteNode(remoteNode);
  const pageProject = useRequestProject();
  const showPeek = useShowPeek();
  // A target of another project opens in that project, which the peek of
  // this page cannot show.
  const otherProject = !!pageProject && !!project && project !== pageProject;
  return (
    <Link
      {...props}
      to={projectLink(
        peekPageURL(peek, node),
        pageProject && (project || pageProject)
      )}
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
        if (!otherProject && showPeek(peek)) event.preventDefault();
      }}
    />
  );
}
