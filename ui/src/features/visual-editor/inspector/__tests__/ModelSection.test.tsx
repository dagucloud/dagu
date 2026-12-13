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
import { applyEdit, parseDagDoc, parseDagDocLenient } from '../../doc';
import {
  PARAMETERS_DEBOUNCE_MS,
  ParametersSection,
} from '../sections/Parameters';
import { realSchema } from './realSchema';

type ModelChoices = components['schemas']['ModelChoiceListResponse'];
type ModelChoice = components['schemas']['ModelChoice'];

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

// The model choices that GET /model-choices answers, by consumer.
const api = vi.hoisted(() => ({
  choices: {} as Record<string, unknown>,
}));

// Another query, which a call site makes always or never, reads as in the
// app.
vi.mock('@/hooks/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('@/hooks/api')>();
  const { default: useSWR } = await import('swr');
  type Init = { params: { query: { consumer: string } } } | null;
  const readChoices = async (init: Init) => {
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
    models: [SONNET, OPUS],
    truncated: false,
    ...extra,
  };
}

const MISMATCH =
  'claude cannot use connection "openai-team": it serves openai-responses, and claude needs anthropic-messages';

function claudeChoices(extra: Partial<ModelChoices> = {}): ModelChoices {
  return {
    llmConnection: 'anthropic-main',
    llmModel: SONNET.id,
    efforts: ALL_EFFORTS,
    connections: [
      choice('anthropic-main'),
      choice('openai-team', {
        preset: 'openai',
        protocol: undefined,
        disabledReason: MISMATCH,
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
  workspace: 'ops',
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
 * edit goes through applyEdit, and the step is parsed back from the text.
 */
function setup(text: string) {
  const doc = { text, ops: [] as DagEditOp[] };
  function Editor() {
    const [shown, setShown] = useState(doc.text);
    const step = useMemo(() => parseDagDocLenient(shown).steps[0]!, [shown]);
    const onEdit = useCallback((op: DagEditOp) => {
      doc.ops.push(op);
      const result = applyEdit(doc.text, op);
      if (!result.ok) throw new Error(result.message);
      doc.text = result.text;
      setShown(result.text);
    }, []);
    return (
      <ParametersSection
        step={step}
        readOnly={false}
        onEdit={onEdit}
        fieldIssues={{}}
        schema={realSchema!}
        customActions={[]}
        connections={connections}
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
    api.choices.claude = claudeChoices();
    setup(dagText('harness.run', { provider: 'claude', prompt: 'hi' }));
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
    api.choices.claude = claudeChoices();
    const { ops } = setup(
      dagText('agent.run', { provider: 'claude', prompt: 'hi' })
    );

    expect(await picker('Connection')).toHaveTextContent(
      'Project default (anthropic-main)'
    );
    const options = await open('Connection');
    expect(options[0]).toHaveTextContent('Project default (anthropic-main)');
    const unusable = screen.getByRole('option', { name: /^openai-team/ });
    expect(unusable).toHaveAttribute('aria-disabled', 'true');
    expect(unusable).toHaveTextContent(MISMATCH);

    fireEvent.click(unusable);
    await flush();
    expect(ops).toEqual([]);
  });

  it('needs a selection when an agent.run step cannot use the inherited connection', async () => {
    api.choices.codex = claudeChoices({ llmConnection: 'openai-team' });
    setup(dagText('agent.run', { provider: 'codex', prompt: 'hi' }));

    expect(await picker('Connection')).toHaveTextContent('Choose a connection');
    const options = await open('Connection');
    expect(options[0]).not.toHaveTextContent('Project default');
  });

  it("names the CLI's own sign-in on a harness.run step", async () => {
    api.choices.claude = claudeChoices();
    setup(dagText('harness.run', { provider: 'claude', prompt: 'hi' }));

    expect(await picker('Connection')).toHaveTextContent(
      "The CLI's own sign-in"
    );
    // A step on the CLI's own sign-in keeps the model field of its schema.
    expect(screen.queryByRole('button', { name: /^Model/ })).toBeNull();
  });

  it('keeps the fields of the schema for a CLI without an adapter', () => {
    setup(dagText('harness.run', { provider: 'gemini', prompt: 'hi' }));

    expect(screen.queryByRole('button', { name: /^Connection/ })).toBeNull();
  });

  it("suggests the catalog's models by display name and writes the ID", async () => {
    api.choices.claude = claudeChoices();
    const { withValue } = setup(
      dagText('agent.run', {
        provider: 'claude',
        connection: 'anthropic-main',
        prompt: 'hi',
      })
    );

    expect(await picker('Model')).toHaveTextContent(
      'Project default model (claude-sonnet-4-6)'
    );
    await open('Model');
    fireEvent.click(screen.getByRole('option', { name: /^Claude Opus 4\.7/ }));
    await flush();

    expect(withValue()).toMatchObject({ model: OPUS.id });
  });

  it('offers the effort levels of the model', async () => {
    api.choices.claude = claudeChoices();
    setup(
      dagText('agent.run', {
        provider: 'claude',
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

  describe('warnings', () => {
    const shown = async (withBlock: Record<string, unknown>) => {
      setup(
        dagText('agent.run', { provider: 'claude', prompt: 'hi', ...withBlock })
      );
      await picker('Connection');
    };

    it('names the closest catalog ID of a model that the catalog lacks', async () => {
      api.choices.claude = claudeChoices();
      await shown({ connection: 'anthropic-main', model: 'claude-sonet-4-6' });

      expect(
        screen.getByText(
          'claude-sonet-4-6 is not a model of anthropic-main. Did you mean claude-sonnet-4-6?'
        )
      ).toBeVisible();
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
      api.choices.claude = choices;
      await shown({ connection: 'anthropic-main', ...withBlock });

      expect(screen.queryByText(/is not a model of/)).toBeNull();
    });

    it('warns of an effort level that the model lacks', async () => {
      api.choices.claude = claudeChoices();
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
      api.choices.claude = claudeChoices();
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
    const { withValue } = setup(
      [
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      prompt: hi',
        '      provider: openai',
        '      model: gpt-5',
        '      base_url: https://llm.example.com/v1',
        '      api_key_name: LLM_KEY',
        '      thinking:',
        '        enabled: true',
        '',
      ].join('\n')
    );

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
  });
});
