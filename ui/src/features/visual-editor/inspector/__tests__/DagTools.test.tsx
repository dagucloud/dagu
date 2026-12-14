// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { DagEditOp } from '../../contracts';
import {
  applyEdit,
  parseDagDoc,
  parseDagDocLenient,
  resolveStepNames,
} from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
import { ParametersSection } from '../sections/Parameters';
import { realSchema } from './realSchema';

/**
 * A DAGs directory of 150 DAGs, `tool-000` to `tool-149`, then a few whose
 * file names differ from their declared names or share a tool name. The
 * list API serves them 100 at a time, filtered by name, and fails a search
 * for `fail` while it keeps the list of the read before.
 */
const dagsApi = vi.hoisted(() => {
  const dag = (fileName: string, name = fileName) => ({
    fileName,
    dag: { name, description: `Runs ${name}` },
  });
  const all = [
    ...Array.from({ length: 150 }, (_, i) =>
      dag(`tool-${String(i).padStart(3, '0')}`)
    ),
    dag('refund', 'billing'),
    dag('billing', 'refund'),
    dag('ops.refund'),
    dag('ops_refund'),
    dag('payout', 'Customer credit'),
  ];
  const requests: { name?: string; sort?: string }[] = [];
  let last: unknown;
  return {
    requests,
    read(query: { name?: string; perPage: number }) {
      requests.push(query);
      const name = query.name ?? '';
      if (name.includes('fail')) {
        return { data: last, error: new Error('unavailable') };
      }
      const found = all.filter(
        (dag) => dag.fileName.includes(name) || dag.dag.name.includes(name)
      );
      last = {
        dags: found.slice(0, query.perPage),
        errors: [],
        pagination: { hasNextPage: found.length > query.perPage },
      };
      return { data: last, error: undefined };
    },
  };
});

// The built-in CLIs are those of the test fixture.
vi.mock('@/hooks/useCliProviders', async () => {
  const { CLI_PROVIDERS } = await import('@/test/cliProviders');
  return { useCliProviders: () => CLI_PROVIDERS };
});
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

// The list of DAGs answers from dagsApi; the other reads, such as the
// model choices, stay unread.
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: (
    path: string,
    init: { params: { query: { name?: string; perPage: number } } } | null
  ) => ({
    ...(path === '/dags' && init
      ? dagsApi.read(init.params.query)
      : { data: undefined, error: undefined }),
    isLoading: false,
    mutate: vi.fn(),
  }),
}));

const TOOL_KEYS = ['dags', 'tools', 'mcp_servers'];

/** The YAML of a DAG whose one step is action with the `with` lines. */
function dagText(action: string, ...withLines: string[]): string {
  return [
    'steps:',
    '  - name: s',
    `    action: ${action}`,
    '    with:',
    ...withLines.map((line) => `      ${line}`),
    '',
  ].join('\n');
}

const agent = (...lines: string[]) =>
  dagText('agent.run', 'provider: tooled', 'prompt: hi', ...lines);
const chat = (...lines: string[]) =>
  dagText('chat.completion', 'prompt: hi', ...lines);

/**
 * Renders the Tools section of the first step of text as the editor does:
 * each edit goes through an edit session, and the step is parsed back from
 * the text.
 */
function setup(
  text: string,
  options: { readOnly?: boolean; keys?: string[] } = {}
) {
  const doc = { text, session: null as EditSession | null };
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    doc.session = session;
    const onEdit = useCallback((op: DagEditOp) => session.apply(op), [session]);
    return (
      <ParametersSection
        step={model.steps[0]!}
        readOnly={options.readOnly ?? false}
        onEdit={onEdit}
        fieldIssues={{}}
        schema={realSchema!}
        customActions={[]}
        modelDefaults={model.modelDefaults}
        docText={shown}
        candidates={[]}
        keys={options.keys ?? TOOL_KEYS}
      />
    );
  }
  render(<Editor />, { wrapper: MemoryRouter });
  return {
    text: () => doc.text,
    undo: () => act(() => doc.session!.undo()),
    withBlock: () =>
      parseDagDoc(doc.text).steps[0]!.value.with as Record<string, unknown>,
  };
}

const dagTools = () =>
  document.querySelector<HTMLElement>('[data-field-path="with.dags"]')!;
const addPicker = () => screen.queryByRole('button', { name: 'Add a DAG' });
const removeButton = (name: string) =>
  screen.getByRole('button', { name: `Remove ${name}` });

/** Opens the picker and types query. */
function openSearch(query: string) {
  fireEvent.click(addPicker()!);
  fireEvent.change(screen.getByRole('combobox', { name: 'Search DAGs' }), {
    target: { value: query },
  });
  return act(() => new Promise((done) => setTimeout(done, 300)));
}

/** Opens the picker, types query, and picks the DAG name. */
async function pick(name: string, query = '') {
  fireEvent.click(addPicker()!);
  if (query) {
    fireEvent.change(screen.getByRole('combobox', { name: 'Search DAGs' }), {
      target: { value: query },
    });
  }
  fireEvent.click(
    await screen.findByRole('option', { name: new RegExp(`^${name}`) })
  );
}

beforeEach(() => {
  dagsApi.requests.length = 0;
});

describe.skipIf(!realSchema)('DAG tools', () => {
  it('lists the entries of dags under the DAG label', () => {
    setup(agent('dags:', '  - name: lookup', '  - name: refund'));

    const block = dagTools();
    expect(within(block).getByText('DAG', { selector: 'span' })).toBeVisible();
    expect(
      Array.from(block.querySelectorAll('li[data-field-path]')).map((item) =>
        item.getAttribute('data-field-path')
      )
    ).toEqual(['with.dags[0]', 'with.dags[1]']);
    expect(within(block).getByText('lookup')).toBeVisible();
    expect(within(block).getByText('refund')).toBeVisible();
    // A focus of the block, as from the Tools slot of the canvas, lands
    // on the picker.
    expect(within(block).getAllByRole('button')[0]).toBe(addPicker());
    // The form has no field of its own for dags.
    expect(
      document.querySelectorAll('[data-field-path="with.dags"]')
    ).toHaveLength(1);
  });

  it('adds a DAG picked from the list of DAGs', async () => {
    const { text } = setup(
      agent('dags:', '  # The order desk.', '  - name: lookup')
    );

    // The list is read only once the picker opens.
    expect(dagsApi.requests).toEqual([]);
    await pick('tool-001');

    expect(text()).toBe(
      agent(
        'dags:',
        '  # The order desk.',
        '  - name: lookup',
        '  - name: tool-001'
      )
    );
    // A DAG that the step names cannot be picked again.
    fireEvent.click(addPicker()!);
    expect(screen.getByRole('option', { name: /^tool-001/ })).toHaveAttribute(
      'aria-disabled',
      'true'
    );
    expect(screen.getByRole('option', { name: /^tool-002/ })).toBeEnabled();
  });

  // A run by name never reads its latest runs before the page.
  it('reads the DAGs sorted by name', async () => {
    setup(agent());

    await pick('tool-000');

    expect(dagsApi.requests[0]).toMatchObject({ sort: 'name', perPage: 100 });
  });

  // The loader takes a DAG of the same file before one of the directory,
  // by the name that a step writes: the file name of a directory DAG.
  it('leaves out a directory DAG that a DAG of the same file shadows', async () => {
    setup(
      agent() +
        ['---', 'name: refund', 'steps:', '  - run: echo hi', ''].join('\n')
    );
    const search = (text: string) =>
      fireEvent.change(screen.getByRole('combobox', { name: 'Search DAGs' }), {
        target: { value: text },
      });

    fireEvent.click(addPicker()!);
    search('refund');
    expect(
      await screen.findByRole('option', { name: /^ops\.refund/ })
    ).toBeVisible();
    expect(screen.queryByRole('option', { name: /^refund/ })).toBeNull();
    // A directory DAG whose declared name is refund is named by its file.
    search('bill');
    expect(
      await screen.findByRole('option', { name: /^billing/ })
    ).toBeVisible();
  });

  it('leaves out a directory DAG that an alias names in the same file', async () => {
    setup(
      agent() +
        [
          '---',
          'description: &id refund',
          'name: *id',
          'steps:',
          '  - run: echo hi',
          '',
        ].join('\n')
    );

    await openSearch('refund');

    expect(
      await screen.findByRole('option', { name: /^ops\.refund/ })
    ).toBeVisible();
    expect(screen.queryByRole('option', { name: /^refund/ })).toBeNull();
  });

  // The declared name finds a DAG; the step names it by its file.
  it('finds a DAG by its declared name', async () => {
    const { withBlock } = setup(agent());

    await pick('payout', 'Customer');

    expect(withBlock().dags).toEqual([{ name: 'payout' }]);
  });

  it('shows a failed read in place of the list of the read before', async () => {
    setup(agent());

    await openSearch('fail');

    expect(screen.getByText("Couldn't load the DAGs.")).toBeVisible();
    expect(screen.queryAllByRole('option')).toHaveLength(0);
  });

  // The loader trims a name and writes each character outside
  // [A-Za-z0-9_-] as an underscore: two such names are one tool name.
  it('cannot pick a DAG whose tool name an entry has', async () => {
    const before = agent('dags:', '  - name: ops.refund');
    const { text } = setup(before);

    fireEvent.click(addPicker()!);
    fireEvent.change(screen.getByRole('combobox', { name: 'Search DAGs' }), {
      target: { value: 'refund' },
    });
    const twin = await screen.findByRole('option', { name: /^ops_refund/ });
    expect(twin).toHaveAttribute('aria-disabled', 'true');
    fireEvent.click(twin);

    expect(text()).toBe(before);
  });

  // NEL is space to the loader, though not to String.prototype.trim.
  it('trims a name as the loader does', async () => {
    setup(agent('dags:', '  - name: "\\u0085ops.refund"'));

    await openSearch('refund');

    expect(
      await screen.findByRole('option', { name: /^ops_refund/ })
    ).toHaveAttribute('aria-disabled', 'true');
  });

  it('writes the first DAG of a step under dags', async () => {
    const { withBlock } = setup(chat());

    await pick('tool-000');

    expect(withBlock().dags).toEqual([{ name: 'tool-000' }]);
  });

  // The API gives 100 DAGs at a time: a search asks the server.
  it('finds a DAG past the first read by its name', async () => {
    const { withBlock } = setup(agent());
    fireEvent.click(addPicker()!);
    expect(screen.getAllByRole('option')).toHaveLength(100);
    expect(screen.getByText('Type to find more DAGs.')).toBeVisible();
    fireEvent.click(addPicker()!);

    await pick('tool-142', 'tool-14');

    expect(dagsApi.requests[dagsApi.requests.length - 1]).toMatchObject({
      name: 'tool-14',
    });
    expect(withBlock().dags).toEqual([{ name: 'tool-142' }]);
  });

  it('removes an entry and keeps the comments of the others', () => {
    const { text } = setup(
      agent(
        'dags:',
        '  - name: lookup # first',
        '  # The refunds.',
        '  - name: refund',
        "  - name: '${TOOL_DAG}' # chosen at run time"
      )
    );

    fireEvent.click(removeButton('refund'));
    expect(text()).toBe(
      agent(
        'dags:',
        '  - name: lookup # first',
        "  - name: '${TOOL_DAG}' # chosen at run time"
      )
    );

    // A reference names a DAG only when the step runs; it stays as written.
    expect(within(dagTools()).getByText('${TOOL_DAG}')).toBeVisible();
    fireEvent.click(removeButton('lookup'));
    fireEvent.click(removeButton('${TOOL_DAG}'));
    expect(text()).toBe(agent());
  });

  it('shows the params of an entry read-only', () => {
    setup(
      agent(
        'dags:',
        '  - name: refund',
        '    params:',
        '      currency: EUR',
        '      amount: { from_ai: true }',
        '  - colour: red'
      )
    );

    const refund = document.querySelector<HTMLElement>(
      '[data-field-path="with.dags[0]"]'
    )!;
    expect(within(refund).getByText('currency')).toBeVisible();
    expect(within(refund).getByText('EUR')).toBeVisible();
    expect(within(refund).getByText('Set by the model')).toBeVisible();
    expect(within(refund).getByText('Edit this in YAML')).toBeVisible();
    expect(within(refund).queryByRole('textbox')).toBeNull();
    // An item that is no entry is named by its place.
    const other = document.querySelector<HTMLElement>(
      '[data-field-path="with.dags[1]"]'
    )!;
    expect(within(other).getByText('Entry 2')).toBeVisible();
    expect(within(other).getByText('Edit this in YAML')).toBeVisible();
  });

  // Spec 090: the list form shows a note and becomes dags on its first
  // edit, with the names as written.
  it('rewrites the list form of tools as dags on the first edit', async () => {
    const before = chat(
      '# The DAGs the model calls.',
      'tools:',
      '  - lookup # first',
      '  # Refunds need approval.',
      "  - '0x10'",
      'temperature: 0.2'
    );
    const { text, undo } = setup(before);
    expect(
      screen.getByText(
        'The list form of tools is deprecated. A change here rewrites it as dags.'
      )
    ).toBeVisible();
    expect(within(dagTools()).getByText('lookup')).toBeVisible();
    expect(within(dagTools()).getByText('0x10')).toBeVisible();

    await pick('tool-003');

    expect(text()).toBe(
      chat(
        '# The DAGs the model calls.',
        'dags:',
        '  - name: lookup # first',
        '  # Refunds need approval.',
        "  - name: '0x10'",
        '  - name: tool-003',
        'temperature: 0.2'
      )
    );
    expect(
      screen.queryByText(
        'The list form of tools is deprecated. A change here rewrites it as dags.'
      )
    ).toBeNull();

    // The rewrite and the pick are one undo step.
    undo();
    expect(text()).toBe(before);
  });

  // An existing dags key keeps its place and its comments.
  it('writes the list form into an empty dags key', async () => {
    const { text } = setup(
      chat('tools: [lookup]', '# The tools.', 'dags: null # keep this note')
    );

    await pick('tool-003');

    expect(text()).toBe(
      chat(
        '# The tools.',
        'dags:',
        '  # keep this note',
        '  - name: lookup',
        '  - name: tool-003'
      )
    );
  });

  // Only an add or a remove of a DAG tool rewrites the list form.
  it('keeps the list form on an edit of the prompt', () => {
    const { text } = setup(chat('tools: [lookup]'), {
      keys: ['prompt', ...TOOL_KEYS],
    });
    const prompt = within(
      document.querySelector<HTMLElement>('[data-field-path="with.prompt"]')!
    ).getByRole('textbox');

    fireEvent.change(prompt, { target: { value: 'bye' } });
    fireEvent.blur(prompt);

    expect(text()).toBe(
      dagText('chat.completion', 'prompt: bye', 'tools: [lookup]')
    );
  });

  // Removing the own dags would bring back those that the merge gives.
  it('leaves DAG tools that a merge key also gives to the YAML editor', () => {
    setup(
      [
        'x-defaults: &defaults',
        '  dags:',
        '    - name: inherited',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      <<: *defaults',
        '      provider: tooled',
        '      prompt: hi',
        '      dags:',
        '        - name: current',
        '',
      ].join('\n')
    );

    expect(
      screen.getByText(
        'These DAG tools share YAML through an anchor, alias or merge key. Edit them in YAML.'
      )
    ).toBeVisible();
    expect(removeButton('current')).toBeDisabled();
    expect(addPicker()).toBeNull();
  });

  it('edits dags beside a merge key that gives other keys', () => {
    const { text, withBlock } = setup(
      [
        'x-defaults: &defaults',
        '  prompt: hi',
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      <<: *defaults',
        '      dags:',
        '        - name: lookup',
        '        - name: refund',
        '',
      ].join('\n')
    );

    expect(addPicker()).toBeEnabled();
    fireEvent.click(removeButton('lookup'));
    expect(withBlock().dags).toEqual([{ name: 'refund' }]);
    expect(text()).toContain('      <<: *defaults\n');
  });

  // An alias of the key would read dags after the rewrite.
  it('leaves an anchored tools key to the YAML editor', () => {
    setup(chat('&key tools: [lookup]', 'system: *key'));

    expect(removeButton('lookup')).toBeDisabled();
    expect(addPicker()).toBeNull();
  });

  // The built-in tools show the issues of tools of an agent step.
  it('gives the tools of an agent step one focus target', () => {
    setup(agent('tools: [lookup]'));

    expect(
      document.querySelectorAll('[data-field-path="with.tools"]')
    ).toHaveLength(1);
  });

  // The rewrite would change the other step that the anchor reaches.
  it('refuses to rewrite the list form of an anchored with', () => {
    const result = applyEdit(
      [
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with: &shared',
        '      prompt: hi',
        '      tools: [lookup]',
        '  - name: t',
        '    action: chat.completion',
        '    with: *shared',
        '',
      ].join('\n'),
      { kind: 'convertToolsListForm', step: 'steps[0]', fields: [] }
    );

    expect(result.ok).toBe(false);
  });

  it('removes an item of the list form', () => {
    const { withBlock } = setup(chat('tools: [lookup, refund]'));

    fireEvent.click(removeButton('lookup'));

    expect(withBlock()).toEqual({ prompt: 'hi', dags: [{ name: 'refund' }] });
  });

  // The list form beside dags is an error that the first edit resolves.
  it('puts the list form in front of the entries of dags', () => {
    const result = applyEdit(
      chat('# Old tools.', 'tools: [lookup]', 'dags:', '  - name: refund'),
      { kind: 'convertToolsListForm', step: 'steps[0]', fields: [] }
    );

    expect(result.ok && result.text).toBe(
      chat('dags:', '  # Old tools.', '  - name: lookup', '  - name: refund')
    );
  });

  // The comment of an empty flow list stays where it is.
  it('writes the list form into an empty flow list of dags', () => {
    const result = applyEdit(chat('tools: [lookup]', 'dags: [] # note'), {
      kind: 'convertToolsListForm',
      step: 'steps[0]',
      fields: [],
    });

    expect(result.ok && result.text).toBe(
      chat('dags: [{name: lookup}] # note')
    );
  });

  // An alias of an anchored key would read the new name.
  it('refuses to rewrite an anchored tools key', () => {
    const text = chat('&key tools: [lookup]', 'system: *key');

    const result = applyEdit(text, {
      kind: 'convertToolsListForm',
      step: 'steps[0]',
      fields: [{ path: ['with', 'dags', 1], value: { name: 'refund' } }],
    });

    expect(result).toMatchObject({ ok: false, code: 'anchoredKey' });
  });

  it('leaves DAG tools that share YAML to the YAML editor', () => {
    setup(
      [
        'x-tools: &tools',
        '  - name: lookup',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      provider: tooled',
        '      prompt: hi',
        '      dags: *tools',
        '',
      ].join('\n')
    );

    expect(
      screen.getByText(
        'These DAG tools share YAML through an anchor, alias or merge key. Edit them in YAML.'
      )
    ).toBeVisible();
    expect(removeButton('lookup')).toBeDisabled();
    expect(addPicker()).toBeNull();
  });

  it('shows the DAG tools read-only', () => {
    setup(agent('dags:', '  - name: lookup'), { readOnly: true });

    expect(removeButton('lookup')).toBeDisabled();
    expect(addPicker()).toBeDisabled();
  });
});
