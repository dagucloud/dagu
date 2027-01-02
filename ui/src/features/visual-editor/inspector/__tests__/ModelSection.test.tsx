// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { useCallback, useMemo, useState, type ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
  EffortLevel,
  ModelProtocolName,
  type components,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type { DagEditOp, EditorConnections } from '../../contracts';
import { parseDagDoc, parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
import {
  PARAMETERS_DEBOUNCE_MS,
  ParametersSection,
} from '../sections/Parameters';
import { realSchema } from './realSchema';

type ModelChoices = components['schemas']['ModelChoiceListResponse'];
type ModelChoice = components['schemas']['ModelChoice'];

// The built-in CLIs are those of the test fixture.
vi.mock('@/hooks/useCliProviders', async () => {
  const { CLI_PROVIDERS } = await import('@/test/cliProviders');
  return { useCliProviders: () => CLI_PROVIDERS };
});
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

// The model choices that GET /model-choices answers, by consumer, and the
// consumers of the reads.
// A read waits for gate when it is set.
const api = vi.hoisted(() => ({
  choices: {} as Record<string, unknown>,
  reads: [] as string[],
  gate: null as Promise<void> | null,
}));

// Another query, which a call site makes always or never, reads as in the
// app.
vi.mock('@/hooks/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('@/hooks/api')>();
  const { default: useSWR } = await import('swr');
  type Init = { params: { query: { consumer: string } } } | null;
  const readChoices = async (init: Init) => {
    api.reads.push(init!.params.query.consumer);
    await api.gate;
    const choices = api.choices[init!.params.query.consumer];
    if (!choices) throw new Error('no choices');
    return choices;
  };
  const useQuery = (path: string, init: Init, options: object) =>
    path === '/model-choices'
      ? useSWR(
          init === null ? null : [path, init],
          () => readChoices(init),
          options
        )
      : (original.useQuery as (...args: unknown[]) => unknown)(
          path,
          init,
          options
        );
  return { ...original, useQuery };
});

const ALL_EFFORTS = [
  EffortLevel.low,
  EffortLevel.medium,
  EffortLevel.high,
  EffortLevel.xhigh,
  EffortLevel.max,
];

const SONNET = {
  id: 'claude-sonnet-4-6',
  displayName: 'Claude Sonnet 4.6',
  efforts: [EffortLevel.low, EffortLevel.medium, EffortLevel.high],
};
const OPUS = {
  id: 'claude-opus-4-7',
  displayName: 'Claude Opus 4.7',
  efforts: ALL_EFFORTS,
};

function choice(name: string, extra: Partial<ModelChoice> = {}): ModelChoice {
  return {
    name,
    preset: 'anthropic',
    protocol: ModelProtocolName.anthropic_messages,
    allowedModels: [],
    efforts: ALL_EFFORTS,
    models: [SONNET, OPUS],
    truncated: false,
    ...extra,
  };
}

const MISMATCH =
  'tooled cannot use connection "openai-team": it serves openai-responses, and tooled needs anthropic-messages';

function claudeChoices(extra: Partial<ModelChoices> = {}): ModelChoices {
  return {
    llmConnection: 'anthropic-main',
    llmModel: SONNET.id,
    efforts: ALL_EFFORTS,
    aliases: [],
    connections: [
      choice('anthropic-main'),
      choice('openai-team', {
        preset: 'openai',
        protocol: undefined,
        disabledReason: MISMATCH,
        efforts: [],
        models: [],
      }),
      choice('stale', { allowedModels: [SONNET.id] }),
    ],
    ...extra,
  };
}

function modelConnection(name: string, status = ConnectionStatus.connected) {
  return connectionHint({
    name,
    provider: ConnectionProviderName.model,
    grant: ConnectionGrant.api_key,
    status,
    tools: { state: 'none' },
  });
}

const connections: EditorConnections = {
  state: 'ready',
  dag: 'demo',
  list: [
    modelConnection('anthropic-main'),
    modelConnection('openai-team'),
    modelConnection('stale', ConnectionStatus.needs_reconnect),
  ],
  refresh: vi.fn(async () => undefined),
  readTools: vi.fn(),
};

beforeEach(() => {
  api.choices = {};
  api.reads = [];
  api.gate = null;
});

/** The YAML of a DAG whose one step is action with the `with` block. */
function dagText(action: string, withBlock: Record<string, unknown>): string {
  const lines = Object.entries(withBlock).map(
    ([key, value]) => `      ${key}: ${JSON.stringify(value)}`
  );
  return [
    'steps:',
    '  - name: s',
    `    action: ${action}`,
    '    with:',
    ...lines,
    '',
  ].join('\n');
}

/**
 * Renders the parameters of the first step of text as the editor does: each
 * edit goes through an edit session, and the step and the DAG-level keys
 * are parsed back from the text.
 */
function setup(text: string) {
  const doc = {
    text,
    ops: [] as DagEditOp[],
    session: null as EditSession | null,
    setConnections: null as ((next: EditorConnections) => void) | null,
  };
  function Editor() {
    const [shown, setShown] = useState(text);
    const [listed, setListed] = useState(connections);
    doc.setConnections = setListed;
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    doc.session = session;
    const onEdit = useCallback(
      (op: DagEditOp) => {
        doc.ops.push(op);
        session.apply(op);
      },
      [session]
    );
    return (
      <ParametersSection
        step={model.steps[0]!}
        readOnly={false}
        onEdit={onEdit}
        fieldIssues={{}}
        schema={realSchema!}
        customActions={[]}
        connections={listed}
        modelDefaults={model.modelDefaults}
        docText={shown}
        candidates={[]}
      />
    );
  }
  const cache = new Map();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => cache, dedupingInterval: 0 }}>
      <MemoryRouter>{children}</MemoryRouter>
    </SWRConfig>
  );
  render(<Editor />, { wrapper });
  return {
    ops: doc.ops,
    text: () => doc.text,
    undo: () => act(() => doc.session!.undo()),
    setConnections: (next: EditorConnections) =>
      act(() => doc.setConnections!(next)),
    withValue: () => parseDagDoc(doc.text).steps[0]?.value.with,
  };
}

/** The picker of a field once the model choices have loaded. */
async function picker(label: string): Promise<HTMLElement> {
  const name = new RegExp(`^${label}`);
  await waitFor(() =>
    expect(screen.getByRole('button', { name })).not.toHaveAttribute(
      'aria-busy'
    )
  );
  return screen.getByRole('button', { name });
}

async function open(label: string): Promise<HTMLElement[]> {
  fireEvent.click(await picker(label));
  return screen.getAllByRole('option');
}

const flush = () =>
  act(
    () => new Promise((done) => setTimeout(done, PARAMETERS_DEBOUNCE_MS + 50))
  );

describe.skipIf(!realSchema)('Model section', () => {
  it('puts the Agent CLI, Connection, Model, and Effort together', async () => {
    api.choices.tooled = claudeChoices();
    setup(dagText('harness.run', { provider: 'tooled', prompt: 'hi' }));
    await picker('Connection');

    // A field on its schema's own control nests a box of the same path.
    const paths = [
      ...new Set(
        [...document.querySelectorAll('[data-field-path^="with."]')].map(
          (box) => box.getAttribute('data-field-path')
        )
      ),
    ];
    const at = paths.indexOf('with.provider');
    expect(paths.slice(at, at + 4)).toEqual([
      'with.provider',
      'with.connection',
      'with.model',
      'with.effort',
    ]);
    expect(screen.getByText('Agent CLI')).toBeVisible();
  });

  it('starts with the inherited connection and lists the unusable ones', async () => {
    api.choices.tooled = claudeChoices();
    const { ops } = setup(
      dagText('agent.run', { provider: 'tooled', prompt: 'hi' })
    );

    expect(await picker('Connection')).toHaveTextContent(
      'Namespace default (anthropic-main)'
    );
    const options = await open('Connection');
    expect(options[0]).toHaveTextContent('Namespace default (anthropic-main)');
    const unusable = screen.getByRole('option', { name: /^openai-team/ });
    expect(unusable).toHaveAttribute('aria-disabled', 'true');
    expect(unusable).toHaveTextContent(MISMATCH);

    fireEvent.click(unusable);
    await flush();
    expect(ops).toEqual([]);
  });

  it("names the CLI's own sign-in on an agent.run step that inherits no connection", async () => {
    api.choices.tooled = claudeChoices({ llmConnection: undefined });
    setup(dagText('agent.run', { provider: 'tooled', prompt: 'hi' }));

    expect(await picker('Connection')).toHaveTextContent(
      "The CLI's own sign-in"
    );
    expect(screen.queryByRole('button', { name: /^Model/ })).toBeNull();
  });

  it.each([
    {
      why: 'cannot use the inherited connection',
      provider: 'tooled',
      llmConnection: 'openai-team',
      dag: '',
    },
    {
      why: 'cannot use the own sign-in of its CLI',
      provider: 'paired',
      dag: '',
    },
    { why: 'runs in a sandbox', provider: 'tooled', dag: 'sandbox: true\n' },
  ])(
    'needs a selection when an agent.run step $why',
    async ({ provider, llmConnection, dag }) => {
      api.choices[provider] = claudeChoices({ llmConnection });
      setup(dag + dagText('agent.run', { provider, prompt: 'hi' }));

      expect(await picker('Connection')).toHaveTextContent(
        'Choose a connection'
      );
      await open('Connection');
      expect(
        screen.queryByRole('option', { name: "The CLI's own sign-in" })
      ).toBeNull();
    }
  );

  it("names the CLI's own sign-in on a harness.run step", async () => {
    api.choices.tooled = claudeChoices();
    setup(dagText('harness.run', { provider: 'tooled', prompt: 'hi' }));

    expect(await picker('Connection')).toHaveTextContent(
      "The CLI's own sign-in"
    );
    // A step on the CLI's own sign-in keeps the model field of its schema.
    expect(screen.queryByRole('button', { name: /^Model/ })).toBeNull();
  });

  it('keeps the fields of the schema for a CLI without an adapter', () => {
    setup(dagText('harness.run', { provider: 'cursor', prompt: 'hi' }));

    expect(screen.queryByRole('button', { name: /^Connection/ })).toBeNull();
  });

  it("suggests the catalog's models by display name and writes the ID", async () => {
    api.choices.tooled = claudeChoices();
    const { withValue } = setup(
      dagText('agent.run', {
        provider: 'tooled',
        connection: 'anthropic-main',
        prompt: 'hi',
      })
    );

    expect(await picker('Model')).toHaveTextContent(
      'Namespace default model (claude-sonnet-4-6)'
    );
    await open('Model');
    fireEvent.click(screen.getByRole('option', { name: /^Claude Opus 4\.7/ }));
    await flush();

    expect(withValue()).toMatchObject({ model: OPUS.id });
  });

  it('offers the effort levels of the model', async () => {
    api.choices.tooled = claudeChoices();
    setup(
      dagText('agent.run', {
        provider: 'tooled',
        connection: 'anthropic-main',
        model: SONNET.id,
        prompt: 'hi',
      })
    );
    await picker('Model');

    const effort = screen.getByRole('combobox', { name: 'Effort' });
    const levels = [...effort.querySelectorAll('option')].map(
      (option) => option.value
    );
    expect(levels).toEqual(['', 'low', 'medium', 'high']);
  });

  // The CLI accepts fewer levels on the protocol of the connection than on
  // its others, and the catalog lacks the model.
  it('offers the effort levels of the protocol of the connection', async () => {
    api.choices.tooled = claudeChoices({
      connections: [
        choice('anthropic-main', {
          efforts: [EffortLevel.low, EffortLevel.medium],
        }),
      ],
    });
    setup(
      dagText('agent.run', {
        provider: 'tooled',
        connection: 'anthropic-main',
        model: 'claude-new',
        prompt: 'hi',
      })
    );
    await picker('Model');

    const effort = screen.getByRole('combobox', { name: 'Effort' });
    const levels = [...effort.querySelectorAll('option')].map(
      (option) => option.value
    );
    expect(levels).toEqual(['', 'low', 'medium']);
  });

  describe('warnings', () => {
    const shown = async (withBlock: Record<string, unknown>) => {
      setup(
        dagText('agent.run', { provider: 'tooled', prompt: 'hi', ...withBlock })
      );
      await picker('Connection');
    };

    it('names the closest catalog ID of a model that the catalog lacks', async () => {
      api.choices.tooled = claudeChoices();
      await shown({ connection: 'anthropic-main', model: 'claude-sonet-4-6' });

      const warning = screen.getByText(
        'claude-sonet-4-6 is not a model of anthropic-main. Did you mean claude-sonnet-4-6?'
      );
      expect(warning).toBeVisible();
      expect(await picker('Model')).toHaveAccessibleDescription(
        warning.textContent!
      );
    });

    it.each([
      ['a reference', { model: '${MODEL}' }, claudeChoices()],
      [
        'a truncated catalog',
        { model: 'claude-new' },
        claudeChoices({
          connections: [choice('anthropic-main', { truncated: true })],
        }),
      ],
    ])('gives no model warning for %s', async (_, withBlock, choices) => {
      api.choices.tooled = choices;
      await shown({ connection: 'anthropic-main', ...withBlock });

      expect(screen.queryByText(/is not a model of/)).toBeNull();
    });

    // The allowed_models of stale lack both models; the exemptions come
    // first.
    it.each([
      ['a reference', '${MODEL}', false],
      ['a truncated catalog', OPUS.id, true],
    ])(
      'gives no allowed_models warning for %s',
      async (_, model, truncated) => {
        api.choices.tooled = claudeChoices({
          connections: [
            choice('stale', { allowedModels: [SONNET.id], truncated }),
          ],
        });
        await shown({ connection: 'stale', model });

        expect(screen.queryByText(/does not allow the model/)).toBeNull();
      }
    );

    it('suggests the aliases of the CLI and gives them no warning', async () => {
      api.choices.tooled = claudeChoices({ aliases: ['opus', 'sonnet'] });
      await shown({ connection: 'stale', model: 'sonnet' });

      expect(screen.queryByText(/is not a model of/)).toBeNull();
      expect(screen.queryByText(/does not allow the model/)).toBeNull();
      await open('Model');
      expect(screen.getByRole('option', { name: 'opus' })).toBeVisible();
    });

    it('warns of an effort level that the model lacks', async () => {
      api.choices.tooled = claudeChoices();
      await shown({
        connection: 'anthropic-main',
        model: SONNET.id,
        effort: 'xhigh',
      });

      expect(
        screen.getByText(
          'claude-sonnet-4-6 has no effort level xhigh on anthropic-main.'
        )
      ).toBeVisible();
    });

    it('warns of a model that allowed_models lacks and of a rejected key', async () => {
      api.choices.tooled = claudeChoices();
      await shown({ connection: 'stale', model: OPUS.id });

      expect(
        screen.getByText('stale does not allow the model claude-opus-4-7.')
      ).toBeVisible();
      expect(
        screen.getByText(
          'The provider rejected the key of stale. A manager can rotate it on the Connections page.'
        )
      ).toBeVisible();
    });
  });

  it('replaces the old keys of a chat step with a picked connection', async () => {
    api.choices['chat.completion'] = claudeChoices({
      llmConnection: undefined,
      llmModel: undefined,
      efforts: [],
    });
    const original = [
      'steps:',
      '  - name: s',
      '    action: chat.completion',
      '    with:',
      '      prompt: hi',
      '      provider: openai # the old keys',
      '      model: gpt-5',
      '      base_url: https://llm.example.com/v1',
      '      api_key_name: LLM_KEY',
      '      thinking:',
      '        enabled: true',
      '',
    ].join('\n');
    const { withValue, text, undo } = setup(original);

    expect(await picker('Connection')).toHaveTextContent(
      "No connection: the step's provider settings"
    );
    await open('Connection');
    fireEvent.click(screen.getByRole('option', { name: /^anthropic-main/ }));
    await flush();

    expect(withValue()).toEqual({
      prompt: 'hi',
      model: 'gpt-5',
      thinking: { enabled: true },
      connection: 'anthropic-main',
    });
    // The pick is one edit: one undo gives the text back as it was.
    undo();
    expect(text()).toBe(original);
  });

  // Removing the anchored provider would leave the alias of the second
  // step unresolved, so the pick as a whole is refused.
  it('leaves the text as it was when part of a chat pick fails', async () => {
    api.choices['chat.completion'] = claudeChoices({
      llmConnection: undefined,
    });
    const original = [
      'steps:',
      '  - name: s',
      '    action: chat.completion',
      '    with:',
      '      prompt: hi',
      '      provider: &p openai',
      '      base_url: https://llm.example.com/v1',
      '      api_key_name: LLM_KEY',
      '  - name: t',
      '    action: chat.completion',
      '    with:',
      '      prompt: hi',
      '      provider: *p',
      '',
    ].join('\n');
    const { text } = setup(original);

    await open('Connection');
    fireEvent.click(screen.getByRole('option', { name: /^anthropic-main/ }));
    await flush();

    expect(text()).toBe(original);
  });

  it('locks the connection of a chat step with a model list', async () => {
    api.choices['chat.completion'] = claudeChoices();
    const { ops } = setup(
      dagText('chat.completion', {
        prompt: 'hi',
        model: [{ connection: 'anthropic-main', name: SONNET.id }],
        base_url: 'https://llm.example.com/v1',
      })
    );

    expect(await picker('Connection')).toBeDisabled();
    expect(
      screen.getByText('Each entry of the model list names its own connection.')
    ).toBeVisible();
    await flush();
    expect(ops).toEqual([]);
  });

  describe('the harness of a harness.run step', () => {
    it('is the provider of the DAG-level harness block', async () => {
      api.choices.tooled = claudeChoices();
      setup(
        [
          'harness:',
          '  provider: tooled',
          dagText('harness.run', { prompt: 'hi' }),
        ].join('\n')
      );

      expect(await picker('Connection')).toHaveTextContent(
        "The CLI's own sign-in"
      );
      expect(api.reads).toEqual(['tooled']);
    });

    it("takes the harness block's connection and model", async () => {
      api.choices.tooled = claudeChoices();
      setup(
        [
          'harness:',
          '  provider: tooled',
          '  connection: anthropic-main',
          `  model: ${OPUS.id}`,
          dagText('harness.run', { prompt: 'hi' }),
        ].join('\n')
      );

      expect(await picker('Connection')).toHaveTextContent(
        'Namespace default (anthropic-main)'
      );
      expect(await picker('Model')).toHaveTextContent(
        'Namespace default model (claude-opus-4-7)'
      );
    });

    it('is the built-in CLI that a null harness restores', async () => {
      api.choices.tooled = claudeChoices();
      setup(
        [
          'harnesses:',
          '  tooled: null',
          dagText('harness.run', { provider: 'tooled', prompt: 'hi' }),
        ].join('\n')
      );

      expect(await picker('Connection')).toHaveTextContent(
        "The CLI's own sign-in"
      );
    });

    it('is a custom harness that shadows a built-in CLI', () => {
      api.choices.tooled = claudeChoices();
      setup(
        [
          'harnesses:',
          '  tooled:',
          '    binary: my-claude',
          dagText('harness.run', { provider: 'tooled', prompt: 'hi' }),
        ].join('\n')
      );

      expect(screen.queryByRole('button', { name: /^Connection/ })).toBeNull();
      expect(api.reads).toEqual([]);
    });
  });

  it('takes the name as text while the choices fail to load', async () => {
    const { withValue } = setup(
      dagText('agent.run', { provider: 'tooled', prompt: 'hi' })
    );
    const retry = await screen.findByRole('button', { name: 'Try again' });
    expect(screen.getByText("Couldn't load the model choices.")).toBeVisible();

    // No list makes a connection pickable: the name is typed.
    expect(screen.queryByRole('button', { name: /^Connection/ })).toBeNull();
    fireEvent.change(screen.getByRole('textbox', { name: 'Connection' }), {
      target: { value: 'anthropic-main' },
    });
    await flush();
    expect(withValue()).toMatchObject({ connection: 'anthropic-main' });

    api.choices.tooled = claudeChoices();
    fireEvent.click(retry);
    expect(await picker('Connection')).toHaveTextContent('anthropic-main');
  });

  it('focuses the Connection control once a retry held the focus', async () => {
    setup(dagText('agent.run', { provider: 'tooled', prompt: 'hi' }));
    const retry = await screen.findByRole('button', { name: 'Try again' });

    api.choices.tooled = claudeChoices();
    retry.focus();
    fireEvent.keyDown(retry, { key: 'Enter' });
    fireEvent.click(retry);

    await waitFor(() =>
      expect(screen.getByRole('button', { name: /^Connection/ })).toHaveFocus()
    );
  });

  it('picks no connection until the choices of a new list load', async () => {
    api.choices.tooled = claudeChoices();
    const { setConnections } = setup(
      dagText('agent.run', { provider: 'tooled', prompt: 'hi' })
    );
    await picker('Connection');

    let release = () => {};
    api.gate = new Promise((done) => (release = done));
    setConnections({ ...connections, choicesRevision: 1 });
    await open('Connection');
    expect(
      screen.queryByRole('option', { name: /^anthropic-main/ })
    ).toBeNull();

    await act(async () => release());
    expect(
      await screen.findByRole('option', { name: /^anthropic-main/ })
    ).not.toHaveAttribute('aria-disabled');
  });

  it("takes the draft's llm.connection and llm.model", async () => {
    // The saved DAG names anthropic-main; the draft names stale.
    api.choices.tooled = claudeChoices();
    setup(
      [
        'llm:',
        '  connection: stale',
        `  model: ${OPUS.id}`,
        dagText('agent.run', { provider: 'tooled', prompt: 'hi' }),
      ].join('\n')
    );

    expect(await picker('Connection')).toHaveTextContent(
      'Namespace default (stale)'
    );
    // The warnings check the inherited model.
    expect(
      screen.getByText('stale does not allow the model claude-opus-4-7.')
    ).toBeVisible();
  });

  it('reads the choices once for each consumer', async () => {
    api.choices.tooled = claudeChoices();
    api.choices.paired = claudeChoices();
    setup(dagText('agent.run', { provider: 'tooled', prompt: 'hi' }));
    await picker('Connection');

    const prompt = screen.getByRole('textbox', { name: /^prompt/i });
    for (const value of ['h', 'he', 'hey']) {
      fireEvent.change(prompt, { target: { value } });
    }
    await flush();
    const cli = screen.getByRole('combobox', { name: 'Agent CLI' });
    fireEvent.change(cli, { target: { value: 'paired' } });
    await flush();
    await picker('Connection');
    fireEvent.change(cli, { target: { value: 'tooled' } });
    await flush();
    await picker('Connection');

    expect(api.reads).toEqual(['tooled', 'paired']);
  });

  it('moves the focus to the text box at a picked reference', async () => {
    api.choices.tooled = claudeChoices();
    setup(
      dagText('agent.run', {
        provider: 'tooled',
        connection: 'anthropic-main',
        prompt: 'hi',
      })
    );

    const trigger = await picker('Model');
    trigger.focus();
    fireEvent.keyDown(trigger, { key: 'ArrowDown' });
    const search = screen.getByRole('combobox', { name: 'Search models' });
    fireEvent.change(search, { target: { value: '${MODEL}' } });
    fireEvent.keyDown(search, { key: 'Enter' });

    const box = await screen.findByRole('textbox', { name: 'Model' });
    expect(box).toHaveValue('${MODEL}');
    expect(box).toHaveFocus();
  });
});
