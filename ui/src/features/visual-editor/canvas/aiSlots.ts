// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { CanvasGraph, CanvasNode, StepKey } from '../contracts';
import type { SubItem, SubSlot } from './subRow';
import { planSlotCard, type SlotLine } from './toolGroups';
import type { CanvasNodeWithRoutes, NodePositions, SlotEntry } from './types';

const SUB_PREFIX = 'slot:';

/**
 * The field that the form focuses when a sub-node of the slot opens it: the
 * Model section, or the control that adds a DAG tool or a skill.
 */
export const SLOT_FOCUS: Record<SubSlot, string> = {
  model: 'with.model',
  tools: 'with.dags',
  skills: 'with.skills',
};

/**
 * Key of the sub-node of a slot of a step. Only a step of the YAML has
 * sub-nodes, and the keys of those steps are positions such as `steps[0]`,
 * so no step of the graph takes this key.
 */
export function subNodeKey(owner: StepKey, slot: SubSlot): string {
  return `${SUB_PREFIX}${owner}:${slot}`;
}

/** True for a sub-node of a step. */
export function isSubNode(node: CanvasNode): boolean {
  return (node as CanvasNodeWithRoutes).sub !== undefined;
}

/** The keys of the sub-nodes of a drawn graph, which are not steps. */
export function subNodeKeys(graph: CanvasGraph): ReadonlySet<string> {
  return new Set(graph.nodes.filter(isSubNode).map((node) => node.key));
}

/**
 * Adds the sub-nodes of the chat and agent steps to a graph for the layout
 * and the drawing: the Model node of each, the card of each Tools or Skills
 * slot with entries, and with `adds` a "+" for each empty one. Each step
 * gets the list of its sub-nodes, so that the layout keeps their room. It
 * is the same graph when no step has one. The edits never read the result.
 */
export function withAiSlots(graph: CanvasGraph, adds: boolean): CanvasGraph {
  const nodes: CanvasNode[] = [];
  for (const node of graph.nodes as CanvasNodeWithRoutes[]) {
    const ai = node.ai;
    if (!ai || node.lane !== 'main') {
      nodes.push(node);
      continue;
    }
    const subs: { item: SubItem; node: CanvasNodeWithRoutes }[] = [];
    const add = (slot: SubSlot, kind: SubItem['kind'], card?: SlotLine[]) => {
      const key = subNodeKey(node.key, slot);
      subs.push({
        item: { key, slot, kind, ...(card ? { lines: card.length } : {}) },
        node: {
          key,
          // The label of a sub-node names its step.
          label: node.label,
          kind: 'other',
          lane: 'main',
          issues: { errors: 0, warnings: 0 },
          sub: {
            owner: node.key,
            slot,
            ...(kind === 'model' ? { model: ai.model } : {}),
            ...(card ? { card } : {}),
          },
        },
      });
    };
    add('model', 'model');
    // A step that takes the DAG's whole `llm` block has no "+": an entry of
    // its own would replace the block, and with it the model.
    const slot = (name: SubSlot, entries: SlotEntry[]) => {
      if (entries.length > 0) add(name, 'card', planSlotCard(entries));
      else if (adds && !ai.inherited) add(name, 'add');
    };
    slot('skills', ai.skills);
    slot('tools', ai.tools);
    const owner: CanvasNodeWithRoutes = {
      ...node,
      subRow: subs.map((sub) => sub.item),
    };
    nodes.push(owner, ...subs.map((sub) => sub.node));
  }
  return nodes.length === graph.nodes.length ? graph : { ...graph, nodes };
}

/**
 * The places of a drag with the sub-nodes of each moved step, moved by the
 * same distance. A sub-node does not move alone.
 */
export function withFollowers(
  graph: CanvasGraph,
  positions: NodePositions,
  moved: NodePositions
): NodePositions {
  const subs = subNodeKeys(graph);
  const result: NodePositions = {};
  for (const [key, to] of Object.entries(moved)) {
    if (subs.has(key)) continue;
    result[key] = to;
    const node = graph.nodes.find((item) => item.key === key) as
      | CanvasNodeWithRoutes
      | undefined;
    const from = positions[key];
    if (!from || !node?.subRow) continue;
    for (const { key: follower } of node.subRow) {
      const at = positions[follower];
      if (at) {
        result[follower] = { x: at.x + to.x - from.x, y: at.y + to.y - from.y };
      }
    }
  }
  return result;
}
