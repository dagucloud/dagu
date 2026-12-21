// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NodeStatus, Status } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { usePageVisible } from '@/hooks/usePageVisible';
import type { DAGRunDetails } from './dagRunDetailsRequest';
import { useBoundedDAGRunDetails } from './useBoundedDAGRunDetails';

/** Read the immediate parent only when the open child is below the root fan-out. */
export function useLiveRetryParentUnavailable(
  child: DAGRunDetails | null,
  root: DAGRunDetails | null | undefined
): boolean {
  const remoteNode = useRemoteNode();
  const visible = usePageVisible();
  const eligible =
    root?.status === Status.Running &&
    !!child?.finishedAt &&
    (child.status === Status.Failed || child.status === Status.PartialSuccess);
  const parentId = child?.parentDAGRunId;
  const nested = eligible && parentId && parentId !== root.dagRunId;
  const { data } = useBoundedDAGRunDetails({
    target: nested
      ? {
          remoteNode,
          name: child.parentDAGRunName ?? '',
          dagRunId: parentId,
          parentName: root.name,
          parentDAGRunId: root.dagRunId,
          subDAGRunId: parentId,
        }
      : null,
    enabled: !!nested && visible,
    pollIntervalMs: 2000,
  });
  if (!eligible) return false;
  const parent = nested ? data : root;
  return (
    parent?.status !== Status.Running ||
    !parent.nodes?.some(
      (node) =>
        node.status === NodeStatus.Running &&
        node.step.parallel &&
        node.subRuns?.some((run) => run.dagRunId === child.dagRunId)
    )
  );
}
