// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { NodeStatus } from '@/api/v1/schema';
import type { CanvasEdge, CanvasNode, GhostLook, StepKey } from '../contracts';
import type { LauncherState, LauncherStatus } from '../launchers/model';
import type { EdgeBundleData } from './bundles';
import type { RetryFacts } from './retryPolicy';
import type { ToolKind } from '../tools/kinds';
import type { FlowEdge, FlowNode, Waypoint } from './engine';
import type { SubItem, SubLink, SubSlot } from './subRow';
import type { SlotLine } from './toolGroups';

/** Node type names of the canvas. */
export type CanvasNodeType =
  | 'step'
  | 'router'
  | 'handler'
  | 'agent'
  | 'tool'
  | 'submodel'
  | 'subadd'
  | 'subcard'
  | 'launcher'
  | 'ghost';

/** The types of the sub-nodes that the canvas draws beside a step. */
export const SUB_NODE_TYPES: ReadonlySet<string> = new Set<CanvasNodeType>([
  'submodel',
  'subadd',
  'subcard',
]);

/** Key of the agent node of an agent DAG. It is not a step of the YAML. */
export const AGENT_NODE_KEY = 'agent';

/** Edge type names of the canvas: one for each `CanvasEdge` kind. */
export type CanvasEdgeType =
  | CanvasEdge['kind']
  | 'launcher'
  | 'ghost'
  | 'sublink';

/** Handle of a node that is not a router port. */
export const SOURCE_HANDLE = 'source';
export const TARGET_HANDLE = 'target';

const ROUTE_HANDLE_PREFIX = 'route:';

/** Source handle id of the router port for `pattern`. */
export function routeHandleId(pattern: string): string {
  return ROUTE_HANDLE_PREFIX + pattern;
}

/** Route pattern of a router port handle id, or null for any other handle. */
export function patternFromHandle(
  handleId: string | null | undefined
): string | null {
  if (!handleId || !handleId.startsWith(ROUTE_HANDLE_PREFIX)) {
    return null;
  }
  return handleId.slice(ROUTE_HANDLE_PREFIX.length);
}

/** Status of a task of an agent DAG: the `AgentTask` status of a run. */
export type AgentTaskState = 'open' | 'completed' | 'skipped' | 'failed';

/** A task on the hub of an agent. */
export interface AgentTaskView {
  name: string;
  description?: string;
}

/** What the hub of an agent DAG shows. */
export interface AgentHubData {
  provider?: string;
  model?: string;
  systemFirstLine?: string;
  maxIterations?: number;
  tasks: AgentTaskView[];
}

/** A tool card of an agent DAG: a step that the agent can choose to run. */
export interface ToolCardData {
  description?: string;
}

/** The model that a chat or agent step names, as its Model node shows it. */
export interface StepModelFacts {
  /** The model, its own or the inherited one; empty when the step names none. */
  name: string;
  /** The model connection, else the provider; empty when it has neither. */
  via: string;
  /** The entries of a model list after the first one. */
  more: number;
}

/** An entry of the Tools or Skills slot of a step, as a row of its card. */
export interface SlotEntry {
  kind: ToolKind | 'skill';
  /** The name; empty for an entry that only the YAML editor shows. */
  name: string;
  /**
   * The field path of the entry, relative to the step. An entry that the
   * step takes from the `llm` block of the DAG has none.
   */
  path?: string;
}

/** What the slots of a chat or agent step show (Spec 091 UI contract). */
export interface AiStepFacts {
  model: StepModelFacts;
  /** The DAG tools, then the MCP servers, then the built-in tools. */
  tools: SlotEntry[];
  skills: SlotEntry[];
  /**
   * The step takes the whole `llm` block of the DAG, its tools and skills
   * included: an entry of its own would replace that block.
   */
  inherited: boolean;
  /** The step is an agent step that runs with the sandbox. */
  sandbox: boolean;
}

/**
 * A sub-node of a chat or agent step: its Model node, the "+" of an empty
 * slot, or the card of a slot with entries. It is not a step: the canvas
 * adds it for the layout and the drawing.
 */
export interface SubNodeData {
  owner: StepKey;
  slot: SubSlot;
  /** Set on the Model node. */
  model?: StepModelFacts;
  /** Set on a card: the lines that it draws. */
  card?: SlotLine[];
}

/**
 * The agent facts of the run that is shown. They are not in the graph: the
 * graph is what the YAML decides, and the nodes read the run from
 * `AgentRunContext`.
 */
export interface AgentRunInfo {
  /** Turns of the agent: the highest turn of its events. */
  iterations: number;
  /** Calls of each tool, by server step name. */
  calls: Record<string, number>;
  /** Status of each task of the run, by task name. */
  tasks: Record<string, AgentTaskState>;
}

/**
 * Canvas node with the targets of each route pattern as written in the YAML.
 * Gestures need the written targets, so that a target that does not resolve
 * to a step stays in the list when a port changes.
 */
export interface CanvasNodeWithRoutes extends CanvasNode {
  routeTargets?: Record<string, string[]>;
  /** Set on the agent node of an agent DAG. */
  hub?: AgentHubData;
  /** Set on the steps of an agent DAG, which draw as tool cards. */
  tool?: ToolCardData;
  /** The retry policy of the step, when it has one: its card draws the loop. */
  retry?: RetryFacts;
  /** Set on a chat or agent step of the main lane: what its slots show. */
  ai?: AiStepFacts;
  /** Set on a step of the drawn graph that has sub-nodes. */
  subRow?: SubItem[];
  /** Set on a sub-node of the drawn graph. */
  sub?: SubNodeData;
}

/**
 * Canvas edge with the name or id as written in the YAML that gave the edge.
 * Set on `depends` and `route` edges.
 */
export interface CanvasEdgeWithRef extends CanvasEdge {
  written?: string;
}

/** Data of a flow node of the canvas. */
export interface StepNodeData extends Record<string, unknown> {
  node: CanvasNodeWithRoutes;
  /** True while the cursor of the YAML is in the step. */
  highlighted?: boolean;
  /** Set on tool cards while the tool filter has text: does the tool match. */
  filterMatch?: boolean;
  /** True when a "+" stalk can add a child: the step has no outgoing edge. */
  isSink?: boolean;
  /** Router ports with no target, where a "+" stalk can add a step. */
  openPorts?: string[];
  /** Set on a launcher node: how it is drawn. */
  launcher?: LauncherState;
  /** Set on the ghost node of the Add step list: the choice that it shows, or null. */
  ghost?: GhostLook | null;
}

/** Data of a flow edge of the canvas. */
export interface CanvasEdgeData extends Record<string, unknown> {
  edge: CanvasEdgeWithRef;
  /** English i18n source text that tells why the edge cannot be deleted, or null. */
  lockReason: string | null;
  /** True when the "+" button can insert a step on this edge. */
  insertable: boolean;
  /** True on an inferred edge whose explicit link the canvas can write again. */
  restorable?: boolean;
  /** Run status of the source step, when a run is shown. */
  sourceStatus?: NodeStatus;
  /** Run status of the target step, when a run is shown. */
  targetStatus?: NodeStatus;
  /** Set on a launcher edge: the status of its launcher. */
  launcher?: LauncherStatus;
  /**
   * Points that the curve of a long edge crosses, from the layout: the
   * edge goes around the cards of the ranks between its ends.
   */
  waypoints?: Waypoint[];
  /**
   * Set on an edge that shares a trunk with others: the junctions, and the
   * pieces of its path that it draws and where the pointer reaches it.
   */
  bundle?: EdgeBundleData;
  /** Set on the link from a step to one of its sub-nodes. */
  link?: SubLink;
}

export type StepFlowNode = FlowNode<StepNodeData, CanvasNodeType>;
export type CanvasFlowEdge = FlowEdge<CanvasEdgeData, CanvasEdgeType>;

/** Top-left positions of the nodes, keyed by step. */
export type NodePositions = Record<StepKey, { x: number; y: number }>;
