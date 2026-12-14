// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type {
  CanvasDirection,
  CanvasGraph,
  ModelDefaults,
} from '../../contracts';
import { subNodeKey, withAiSlots, withFollowers } from '../aiSlots';
import { buildCanvasGraph } from '../graph';
import { layoutRoutes, nodeSize } from '../layout';
import type { CanvasNodeWithRoutes } from '../types';
import { makeModel, makeNames, makeStep } from './fixtures';

/** One step of the action with `with`, after the steps it depends on. */
function step(
  index: number,
  action: string,
  values: Record<string, unknown>,
  depends: string[] = []
) {
  return makeStep({
    key: `steps[${index}]`,
    explicitName: `s${index}`,
    kind: 'action',
    action,
    depends,
    value: { name: `s${index}`, action, with: values, depends },
  });
}

function graphOf(
  steps: ReturnType<typeof step>[],
  modelDefaults?: ModelDefaults
): CanvasGraph {
  const model = makeModel(steps, modelDefaults ? { modelDefaults } : {});
  return buildCanvasGraph({
    model,
    names: makeNames(model),
    issues: { byStep: {}, dag: [] },
  });
}

const agent = (index: number, values = {}, depends: string[] = []) =>
  step(index, 'agent.run', { provider: 'claude', ...values }, depends);

function subKeys(graph: CanvasGraph): string[] {
  return graph.nodes
    .filter((node) => (node as CanvasNodeWithRoutes).sub)
    .map((node) => node.key);
}

function modelOf(graph: CanvasGraph) {
  return (graph.nodes[0] as CanvasNodeWithRoutes).ai?.model;
}

interface Box {
  x: number;
  y: number;
  width: number;
  height: number;
}

function boxesOf(
  graph: CanvasGraph,
  direction: CanvasDirection,
  compact = false
): Record<string, Box> {
  const { positions } = layoutRoutes(graph, direction, undefined, compact);
  return Object.fromEntries(
    graph.nodes.map((node) => [
      node.key,
      { ...positions[node.key]!, ...nodeSize(node, compact, direction) },
    ])
  );
}

const overlaps = (a: Box, b: Box) =>
  a.x < b.x + b.width &&
  b.x < a.x + a.width &&
  a.y < b.y + b.height &&
  b.y < a.y + a.height;

describe('AI slots of a step', () => {
  it('draws the Model node and a "+" for each empty slot', () => {
    const graph = graphOf([
      agent(0),
      agent(1, { dags: [{ name: 'lookup' }] }),
      step(2, 'chat.completion', { skills: ['review'] }),
      step(3, 'harness.run', { provider: 'claude' }),
    ]);

    expect(subKeys(withAiSlots(graph, true))).toEqual([
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[0]', 'skills'),
      subNodeKey('steps[0]', 'tools'),
      subNodeKey('steps[1]', 'model'),
      subNodeKey('steps[1]', 'skills'),
      subNodeKey('steps[2]', 'model'),
      subNodeKey('steps[2]', 'tools'),
    ]);
    // The run view draws the same nodes without "+".
    expect(subKeys(withAiSlots(graph, false))).toEqual([
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[1]', 'model'),
      subNodeKey('steps[2]', 'model'),
    ]);
  });

  it('counts MCP servers and built-in tools as tools', () => {
    const graph = graphOf([
      agent(0, { mcp_servers: ['github'] }),
      agent(1, { tools: { builtin: { read: true } } }),
      agent(2, { tools: { builtin: { read: false } } }),
    ]);

    expect(
      subKeys(withAiSlots(graph, true)).filter((key) => key.endsWith('tools'))
    ).toEqual([subNodeKey('steps[2]', 'tools')]);
  });

  it('shows the connection and the model, else the provider', () => {
    expect(
      modelOf(graphOf([agent(0, { connection: 'main', model: 'opus' })]))
    ).toEqual({ name: 'opus', via: 'main', more: 0 });
    expect(modelOf(graphOf([agent(0, { model: 'sonnet' })]))).toEqual({
      name: 'sonnet',
      via: 'claude',
      more: 0,
    });
    // A chat step takes the connection and the model of the DAG.
    expect(
      modelOf(
        graphOf([step(0, 'chat.completion', {})], {
          llm: {
            connection: 'shared',
            model: 'gpt',
            replacesConnection: false,
          },
        })
      )
    ).toEqual({ name: 'gpt', via: 'shared', more: 0 });
    // ...and its provider and model, which name no connection.
    expect(
      modelOf(
        graphOf([step(0, 'chat.completion', {})], {
          llm: { model: 'gpt-4o', replacesConnection: true },
        })
      )
    ).toEqual({ name: 'gpt-4o', via: '', more: 0 });
    expect(
      modelOf(
        graphOf([
          step(0, 'chat.completion', {
            model: [
              { name: 'a', connection: 'one' },
              { name: 'b', provider: 'openai' },
            ],
          }),
        ])
      )
    ).toEqual({ name: 'a', via: 'one', more: 1 });
  });

  // Spec 090: top to bottom, the Model sits left of the step, and the Skills
  // then the Tools right of it; left to right, the Model sits above it, and
  // the Skills then the Tools under it.
  it('places the slots by the direction', () => {
    const graph = withAiSlots(graphOf([agent(0)]), true);
    const [model, skills, tools] = (['model', 'skills', 'tools'] as const).map(
      (slot) => subNodeKey('steps[0]', slot)
    );

    const tb = boxesOf(graph, 'TB');
    const card = tb['steps[0]']!;
    expect(tb[model!]!.x + tb[model!]!.width).toBeLessThan(card.x);
    for (const key of [skills!, tools!]) {
      expect(tb[key]!.x).toBeGreaterThan(card.x + card.width);
    }
    expect(tb[skills!]!.y).toBeLessThan(tb[tools!]!.y);

    const lr = boxesOf(graph, 'LR');
    const row = lr['steps[0]']!;
    expect(lr[model!]!.y + lr[model!]!.height).toBeLessThan(row.y);
    for (const key of [skills!, tools!]) {
      expect(lr[key]!.y).toBeGreaterThan(row.y + row.height);
    }
    expect(lr[skills!]!.x).toBeLessThan(lr[tools!]!.x);
  });

  // The layout ranks each step with the room of its sub-nodes: no box touches
  // another, in a fan and a chain.
  it('keeps the sub-nodes clear of the neighbours', () => {
    const graph = withAiSlots(
      graphOf([
        step(0, 'command', {}),
        agent(1, {}, ['s0']),
        step(2, 'chat.completion', {}, ['s0']),
        agent(3, {}, ['s0']),
        agent(4, {}, ['s1', 's2']),
        step(5, 'command', {}, ['s4']),
      ]),
      true
    );
    for (const direction of ['TB', 'LR'] as const) {
      for (const compact of [false, true]) {
        const boxes = boxesOf(graph, direction, compact);
        const keys = Object.keys(boxes);
        for (const a of keys) {
          for (const b of keys) {
            if (a < b) {
              expect(
                overlaps(boxes[a]!, boxes[b]!),
                `${a} and ${b}, ${direction}${compact ? ' compact' : ''}`
              ).toBe(false);
            }
          }
        }
      }
    }
  });

  it('moves the sub-nodes with a dragged step, never alone', () => {
    const graph = withAiSlots(graphOf([agent(0)]), true);
    const { positions } = layoutRoutes(graph, 'TB');
    const model = subNodeKey('steps[0]', 'model');
    const at = positions['steps[0]']!;

    const moved = withFollowers(graph, positions, {
      'steps[0]': { x: at.x + 30, y: at.y - 10 },
      [model]: { x: 0, y: 0 },
    });

    expect(moved[model]).toEqual({
      x: positions[model]!.x + 30,
      y: positions[model]!.y - 10,
    });
  });
});
