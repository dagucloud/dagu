// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { memo } from 'react';
import {
  BaseEdge,
  useNodeBoxes,
  type EdgeProps,
  type NodeBox,
} from '../engine';
import type { SubPoint, SubSide } from '../subRow';
import type { CanvasFlowEdge } from '../types';
import { DASHED } from './dash';

// The boxes by node id, built once for each set of boxes that all the links
// share, so that a drag costs each link two lookups, not two scans.
const byId = new WeakMap<readonly NodeBox[], Map<string, NodeBox>>();

function boxIndex(boxes: readonly NodeBox[]): Map<string, NodeBox> {
  let index = byId.get(boxes);
  if (!index) {
    index = new Map(boxes.map((box) => [box.id, box]));
    byId.set(boxes, index);
  }
  return index;
}

/**
 * A smooth S from the side of the step that faces the sub-node to its entry.
 * Both ends follow the side: sideways beside the step, up or down above or
 * under it.
 */
export function subLinkPath(
  from: SubPoint,
  to: SubPoint,
  side: SubSide
): string {
  if (side === 'left' || side === 'right') {
    const mid = (from.x + to.x) / 2;
    return `M ${from.x},${from.y} C ${mid},${from.y} ${mid},${to.y} ${to.x},${to.y}`;
  }
  const mid = (from.y + to.y) / 2;
  return `M ${from.x},${from.y} C ${from.x},${mid} ${to.x},${mid} ${to.x},${to.y}`;
}

// The drawn link. A move of another node gives the same path, and the link
// does not draw again.
const SubLinkPath = memo(function SubLinkPath({
  id,
  path,
}: {
  id: string;
  path: string;
}) {
  return (
    <g data-testid="ve-canvas-sub-link">
      <BaseEdge
        id={id}
        path={path}
        interactionWidth={0}
        className="stroke-muted-foreground"
        style={{
          strokeWidth: 1.25,
          strokeDasharray: DASHED,
          pointerEvents: 'none',
        }}
      />
    </g>
  );
});

/**
 * The link from a chat or agent step to one of its sub-nodes. It reads the
 * boxes of both ends, so that it follows a drag. It is thin and dashed, has
 * no arrow and no button, and the pointer goes through it.
 */
function SubLinkEdgeComponent({ id, data }: EdgeProps<CanvasFlowEdge>) {
  const boxes = boxIndex(useNodeBoxes());
  const link = data?.link;
  const owner = data && boxes.get(data.edge.source);
  const sub = data && boxes.get(data.edge.target);
  if (!link || !owner || !sub) {
    return null;
  }
  return (
    <SubLinkPath
      id={id}
      path={subLinkPath(
        { x: owner.x + link.from.x, y: owner.y + link.from.y },
        { x: sub.x + link.to.x, y: sub.y + link.to.y },
        link.side
      )}
    />
  );
}

export const SubLinkEdge = memo(SubLinkEdgeComponent);
