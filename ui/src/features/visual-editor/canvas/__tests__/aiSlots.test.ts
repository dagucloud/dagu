// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { CanvasDirection, CanvasGraph } from '../../contracts';
import { parseDagDoc, resolveStepNames } from '../../doc';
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

function yamlGraph(text: string): CanvasGraph {
  const model = parseDagDoc(text);
  return buildCanvasGraph({
    model,
    names: resolveStepNames(model),
    issues: { byStep: {}, dag: [] },
  });
}

function graphOf(steps: ReturnType<typeof step>[]): CanvasGraph {
  const model = makeModel(steps);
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

/** The lines of the card of a slot of the first step. */
function cardOf(graph: CanvasGraph, slot: 'tools' | 'skills') {
  const key = subNodeKey(graph.nodes[0]!.key, slot);
  return (
    graph.nodes.find((node) => node.key === key) as
      | CanvasNodeWithRoutes
      | undefined
  )?.sub?.card;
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
      step(1, 'harness.run', { provider: 'claude' }),
    ]);

    expect(subKeys(withAiSlots(graph, true))).toEqual([
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[0]', 'skills'),
      subNodeKey('steps[0]', 'tools'),
    ]);
    // The run view draws the same nodes without "+".
    expect(subKeys(withAiSlots(graph, false))).toEqual([
      subNodeKey('steps[0]', 'model'),
    ]);
  });

  it('draws a card for each slot with entries, in the run view too', () => {
    const graph = graphOf([
      agent(0, { dags: [{ name: 'lookup' }], skills: ['review'] }),
    ]);
    const keys = [
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[0]', 'skills'),
      subNodeKey('steps[0]', 'tools'),
    ];

    expect(subKeys(withAiSlots(graph, true))).toEqual(keys);
    expect(subKeys(withAiSlots(graph, false))).toEqual(keys);
    expect(cardOf(withAiSlots(graph, false), 'skills')).toEqual([
      {
        type: 'entry',
        entry: { kind: 'skill', name: 'review', path: 'with.skills[0]' },
      },
    ]);
  });

  // Each entry has the kind of Spec 090 and the field path that the form
  // shows it at.
  it('reads the entries of each kind with their paths', () => {
    const ai = (text: string) =>
      (yamlGraph(text).nodes[0] as CanvasNodeWithRoutes).ai;

    expect(
      ai(`
steps:
  - action: agent.run
    with:
      provider: claude
      prompt: hi
      sandbox: true
      dags: [{ name: lookup }, { bad: 1 }]
      mcp_servers: [github, { name: docs, url: "https://x" }]
      tools: { builtin: { read: true, write: false, shell: { allow: [git] } } }
      skills: [review]
`)
    ).toMatchObject({
      tools: [
        { kind: 'dag', name: 'lookup', path: 'with.dags[0]' },
        { kind: 'dag', name: '', path: 'with.dags[1]' },
        { kind: 'mcp', name: 'github', path: 'with.mcp_servers[0]' },
        { kind: 'mcp', name: '', path: 'with.mcp_servers[1]' },
        { kind: 'builtin', name: 'read', path: 'with.tools.builtin.read' },
        { kind: 'builtin', name: '', path: 'with.tools.builtin.write' },
        { kind: 'builtin', name: 'shell', path: 'with.tools.builtin.shell' },
      ],
      skills: [{ kind: 'skill', name: 'review', path: 'with.skills[0]' }],
      sandbox: true,
    });
    // The list form of tools names DAG tools; a value that only the YAML
    // editor shows is one entry with no name.
    expect(
      ai(`
steps:
  - action: chat.completion
    with: { prompt: hi, tools: [lookup], skills: review, sandbox: true }
`)
    ).toMatchObject({
      tools: [{ kind: 'dag', name: 'lookup', path: 'with.tools[0]' }],
      skills: [{ kind: 'skill', name: '', path: 'with.skills' }],
      sandbox: false,
    });
  });

  // A value that the step form leaves to the YAML is one row with no name
  // at the box that says so; only an empty slot has a "+".
  it('reads the tools by the rules of the step form', () => {
    const tools = (action: string, values: Record<string, unknown>) =>
      (graphOf([step(0, action, values)]).nodes[0] as CanvasNodeWithRoutes).ai
        ?.tools;
    const yamlOnly = (kind: string, path: string) => [{ kind, name: '', path }];

    expect(
      tools('agent.run', {
        provider: 'codex',
        tools: { builtin: { read: true } },
        mcp_servers: ['github'],
      })
    ).toEqual([
      ...yamlOnly('mcp', 'with.mcp_servers'),
      ...yamlOnly('builtin', 'with.tools'),
    ]);
    expect(
      tools('agent.run', {
        provider: 'claude',
        tools: { builtin: { read: 'yes', shell: true, bash: true } },
      })
    ).toEqual([
      { kind: 'builtin', name: '', path: 'with.tools.builtin.read' },
      { kind: 'builtin', name: '', path: 'with.tools.builtin.shell' },
      ...yamlOnly('builtin', 'with.tools'),
    ]);
    expect(
      tools('agent.run', { provider: 'claude', tools: { other: [1] } })
    ).toEqual(yamlOnly('builtin', 'with.tools'));
    expect(tools('chat.completion', { tools: { builtin: {} } })).toEqual(
      yamlOnly('dag', 'with.tools')
    );
  });

  // An entry that names no mcp connection can hold a credential in its URL.
  it('names no MCP entry that is not a connection', () => {
    const ai = (
      graphOf([agent(0, { mcp_servers: ['https://u:secret@h/mcp'] })])
        .nodes[0] as CanvasNodeWithRoutes
    ).ai;
    expect(ai?.tools).toEqual([
      { kind: 'mcp', name: '', path: 'with.mcp_servers[0]' },
    ]);
  });

  // The form shows only a notice for YAML that anchors, aliases or merge
  // keys share: the rows keep their names and open that notice.
  it('opens the group of shared YAML', () => {
    const ai = yamlGraph(`
x-servers: &servers [github]
x-builtin: &builtin { read: true }
steps:
  - action: agent.run
    with:
      provider: claude
      prompt: hi
      mcp_servers: *servers
      tools: { builtin: *builtin }
      skills: [review]
`).nodes[0] as CanvasNodeWithRoutes;
    expect(ai.ai).toMatchObject({
      tools: [
        { kind: 'mcp', name: 'github', path: 'with.mcp_servers' },
        { kind: 'builtin', name: 'read', path: 'with.tools' },
      ],
      skills: [{ kind: 'skill', name: 'review', path: 'with.skills[0]' }],
    });
  });

  // The loader applies merge keys and aliases to `with`.
  it('reads a merged and an aliased with', () => {
    const graph = yamlGraph(`
steps:
  - name: a
    action: agent.run
    with: &w { provider: claude, prompt: hi, sandbox: true, tools: { builtin: { read: true } } }
  - name: b
    action: agent.run
    with: { <<: *w, prompt: again }
  - name: c
    action: agent.run
    with: *w
`);
    for (const node of graph.nodes.slice(1, 3)) {
      expect((node as CanvasNodeWithRoutes).ai).toMatchObject({
        sandbox: true,
        tools: [{ kind: 'builtin', name: 'read', path: 'with.tools' }],
      });
    }
  });

  // The loader takes a skill once, trimmed as it trims, U+0085 included.
  it('keeps the first row of a repeated skill', () => {
    const ai = (
      graphOf([agent(0, { skills: ['review', '\u0085review ', 'triage'] })])
        .nodes[0] as CanvasNodeWithRoutes
    ).ai;
    expect(ai?.skills).toEqual([
      { kind: 'skill', name: 'review', path: 'with.skills[0]' },
      { kind: 'skill', name: 'triage', path: 'with.skills[2]' },
    ]);
  });

  // A map that merges itself has no value: the step draws no slots.
  it('draws no slots for a recursive merge', () => {
    const graph = yamlGraph(`
steps:
  - action: agent.run
    with: &w
      <<: *w
      provider: claude
`);
    expect((graph.nodes[0] as CanvasNodeWithRoutes).ai).toBeUndefined();
    expect(subKeys(withAiSlots(graph, true))).toEqual([]);
  });

  // The anchor of `- &base` shares the whole step.
  it('opens the group of a step with an anchor', () => {
    const graph = yamlGraph(`
steps:
  - &base
    action: agent.run
    with: { provider: claude, prompt: hi, skills: [review] }
`);
    expect((graph.nodes[0] as CanvasNodeWithRoutes).ai?.skills).toEqual([
      { kind: 'skill', name: 'review', path: 'with.skills' },
    ]);
  });

  it('names no MCP entry whose connection the loader refuses', () => {
    const ai = (
      graphOf([
        agent(0, { mcp_servers: [{ connection: 'https://u:secret@h/mcp' }] }),
      ]).nodes[0] as CanvasNodeWithRoutes
    ).ai;
    expect(ai?.tools).toEqual([
      { kind: 'mcp', name: '', path: 'with.mcp_servers[0]' },
    ]);
  });

  // The rows that the form edits stay beside the notice of a category that
  // it does not show; a shell with only denied commands is one to repair.
  it('keeps the built-in rows beside an unknown category', () => {
    const ai = (
      graphOf([
        agent(0, {
          tools: {
            builtin: { read: true, shell: { deny: ['ls'] } },
            bogus: 1,
          },
        }),
      ]).nodes[0] as CanvasNodeWithRoutes
    ).ai;
    expect(ai?.tools).toEqual([
      { kind: 'builtin', name: 'read', path: 'with.tools.builtin.read' },
      { kind: 'builtin', name: 'shell', path: 'with.tools.builtin.shell' },
      { kind: 'builtin', name: '', path: 'with.tools' },
    ]);
  });

  it('counts MCP servers and built-in tools as tools', () => {
    const graph = graphOf([
      agent(0, { mcp_servers: ['github'] }),
      agent(1, { tools: { builtin: { read: true } } }),
      agent(2, { tools: { builtin: {} } }),
    ]);

    const adds = withAiSlots(graph, true).nodes.filter((node) => {
      const sub = (node as CanvasNodeWithRoutes).sub;
      return sub?.slot === 'tools' && !sub.card;
    });
    expect(adds.map((node) => node.key)).toEqual([
      subNodeKey('steps[2]', 'tools'),
    ]);
  });

  it('shows the connection and the model, else the provider', () => {
    expect(
      modelOf(
        yamlGraph(`
steps:
  - action: agent.run
    with: { provider: claude, connection: main, model: opus, prompt: hi }
`)
      )
    ).toEqual({ name: 'opus', via: 'main', more: 0 });
    expect(
      modelOf(
        yamlGraph(`
steps:
  - action: agent.run
    with: { provider: claude, model: sonnet, prompt: hi }
`)
      )
    ).toEqual({ name: 'sonnet', via: 'claude', more: 0 });
    expect(
      modelOf(
        yamlGraph(`
steps:
  - action: chat.completion
    with:
      prompt: hi
      model:
        - { name: a, connection: one }
        - { name: b, provider: openai }
`)
      )
    ).toEqual({ name: 'a', via: 'one', more: 1 });
  });

  // Spec 093 Keys: what the loader resolves from the step and the DAG's
  // `llm` block.
  it('shows the model that the step takes from the DAG', () => {
    // An agent step on a CLI with an adapter takes the connection and its model.
    expect(
      modelOf(
        yamlGraph(`
llm: { connection: openai-team, model: gpt-5 }
steps:
  - action: agent.run
    with: { provider: codex, prompt: hi }
`)
      )
    ).toEqual({ name: 'gpt-5', via: 'openai-team', more: 0 });
    // A chat step with no keys of its own takes the whole block.
    expect(
      modelOf(
        yamlGraph(`
llm: { provider: openai, model: gpt-4o }
steps:
  - action: chat.completion
    with: { prompt: hi }
`)
      )
    ).toEqual({ name: 'gpt-4o', via: 'openai', more: 0 });
    expect(
      modelOf(
        yamlGraph(`
llm:
  model:
    - { name: a, provider: openai }
    - { name: b, provider: anthropic }
steps:
  - action: chat.completion
    with: { prompt: hi }
`)
      )
    ).toEqual({ name: 'a', via: 'openai', more: 1 });
    // A chat step with keys of its own takes the connection and its model.
    expect(
      modelOf(
        yamlGraph(`
llm: { connection: shared, model: gpt, skills: [review] }
steps:
  - action: chat.completion
    with: { prompt: hi, temperature: 0.2 }
`)
      )
    ).toEqual({ name: 'gpt', via: 'shared', more: 0 });
  });

  // The loader reads the block with its aliases resolved.
  it("reads the aliases of the DAG's llm block", () => {
    expect(
      modelOf(
        yamlGraph(`
env: { MODEL: &m gpt-4o }
llm: { provider: openai, model: *m }
steps:
  - action: chat.completion
    with: { prompt: hi }
`)
      )
    ).toEqual({ name: 'gpt-4o', via: 'openai', more: 0 });

    const graph = withAiSlots(
      yamlGraph(`
x-llm: &llm { provider: openai, model: gpt-4o }
llm: *llm
steps:
  - action: chat.completion
    with: { prompt: hi }
`),
      true
    );
    expect(modelOf(graph)).toEqual({ name: 'gpt-4o', via: 'openai', more: 0 });
    expect(subKeys(graph)).toEqual([subNodeKey('steps[0]', 'model')]);
  });

  // A chat step with no keys of its own takes the DAG's tools and skills
  // with its model: an entry of its own would replace them all.
  it('draws no "+" on a step that takes the DAG\'s llm block', () => {
    const graph = (own: string) =>
      withAiSlots(
        yamlGraph(`
llm:
  { provider: openai, model: gpt-4o, dags: [{ name: lookup }], skills: [review] }
steps:
  - action: chat.completion
    with: { prompt: hi${own} }
`),
        true
      );

    // The cards list the DAG's entries, which are no fields of the step.
    expect(subKeys(graph(''))).toEqual([
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[0]', 'skills'),
      subNodeKey('steps[0]', 'tools'),
    ]);
    expect((graph('').nodes[0] as CanvasNodeWithRoutes).ai).toMatchObject({
      tools: [{ kind: 'dag', name: 'lookup' }],
      skills: [{ kind: 'skill', name: 'review' }],
    });
    expect(cardOf(graph(''), 'tools')).toEqual([
      { type: 'entry', entry: { kind: 'dag', name: 'lookup' } },
    ]);
    expect(subKeys(graph(', model: gpt-4o-mini'))).toEqual([
      subNodeKey('steps[0]', 'model'),
      subNodeKey('steps[0]', 'skills'),
      subNodeKey('steps[0]', 'tools'),
    ]);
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

  // The layout ranks each step with the room of its sub-nodes, cards
  // included: no box touches another, in a fan and a chain.
  it('keeps the sub-nodes clear of the neighbours', () => {
    const many = {
      dags: ['a', 'b', 'c', 'd'].map((name) => ({ name })),
      mcp_servers: ['github', 'slack'],
      tools: { builtin: { read: true } },
      skills: ['review', 'triage'],
    };
    const graph = withAiSlots(
      graphOf([
        step(0, 'command', {}),
        agent(1, many, ['s0']),
        step(2, 'chat.completion', { skills: ['review'] }, ['s0']),
        agent(3, many, ['s0']),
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

  // On a canvas of a run, node keys are step names.
  it('moves a step named like a sub-node', () => {
    const graph = withAiSlots(
      {
        nodes: [
          {
            key: 'slot:prepare',
            label: 'slot:prepare',
            kind: 'run',
            lane: 'main',
            issues: { errors: 0, warnings: 0 },
          },
        ],
        edges: [],
        editableEdges: false,
      },
      true
    );

    expect(
      withFollowers(
        graph,
        { 'slot:prepare': { x: 0, y: 0 } },
        {
          'slot:prepare': { x: 5, y: 5 },
        }
      )
    ).toEqual({ 'slot:prepare': { x: 5, y: 5 } });
  });
});
