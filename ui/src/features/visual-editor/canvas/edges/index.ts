// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ComponentType } from 'react';
import type { EdgeProps } from '../engine';
import type { CanvasFlowEdge } from '../types';
import { DependencyEdge } from './DependencyEdge';
import { LockedEdge } from './LockedEdge';
import { SubLinkEdge } from './SubLinkEdge';

/** Edge components of the canvas, keyed by `CanvasEdgeType`. */
export const edgeTypes = {
  depends: DependencyEdge,
  route: DependencyEdge,
  inferred: LockedEdge,
  order: LockedEdge,
  agent: LockedEdge,
  sublink: SubLinkEdge,
} satisfies Record<string, ComponentType<EdgeProps<CanvasFlowEdge>>>;
