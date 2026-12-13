// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { stringify } from 'yaml';
import {
  ConnectionProviderName,
  ConnectionStatus,
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type { ConnectionTool } from '@/features/dags/components/dag-editor/connectionSchema';
import type {
  DagEditOp,
  EditorConnections,
  EditorCustomActionHint,
  JSONSchema,
  StepView,
  ValidationIssue,
} from '../../contracts';
import { applyEdit, parseDagDoc, parseDagDocLenient } from '../../doc';
import {
  FORM_CONTROLS,
  PARAMETERS_DEBOUNCE_MS,
  ParametersSection,
} from '../sections/Parameters';
import {
  httpStep,
  httpStepWithHeaders,
  routerStep,
  schemaSample,
} from './fixtures';
import { ready, tracker } from './mcpFixtures';
import { realSchema } from './realSchema';

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

function setup(
  step: StepView,
  options: {
    readOnly?: boolean;
    fieldIssues?: Record<string, ValidationIssue[]>;
    schema?: JSONSchema;
    connections?: EditorConnections;
    customActions?: EditorCustomActionHint[];
  } = {}
) {
  const onEdit = vi.fn();
  const section = (shown: StepView) => (
    <ParametersSection
      step={shown}
      readOnly={options.readOnly ?? false}
      onEdit={onEdit}
      fieldIssues={options.fieldIssues ?? {}}
      schema={options.schema ?? schemaSample}
      customActions={options.customActions ?? []}
      connections={options.connections}
      candidates={[]}
    />
  );
  const view = render(section(step), { wrapper: MemoryRouter });
  // Another step value, as undo or an edit of the YAML gives it.
  const setStep = (next: StepView) => view.rerender(section(next));
  return { ...view, onEdit, setStep };
}

/**
 * Renders the section for the first step of a DAG text, as the editor
 * does: each edit goes through applyEdit, and the step is parsed back from
 * the new text. `setText` replaces the text, as undo or an edit of the
 * YAML does.
 */
function setupYaml(
  initial: string,
  options: {
    schema?: JSONSchema;
    connections?: EditorConnections;
    customActions?: EditorCustomActionHint[];
  } = {}
) {
  const doc = { text: initial, ops: [] as DagEditOp[] };
  let show: (text: string) => void = () => undefined;
  function Editor() {
    const [text, setText] = useState(doc.text);
    show = setText;
    const step = useMemo(() => parseDagDocLenient(text).steps[0]!, [text]);
    const onEdit = useCallback((op: DagEditOp) => {
      doc.ops.push(op);
      const result = applyEdit(doc.text, op);
      if (!result.ok) throw new Error(result.message);
      doc.text = result.text;
      setText(result.text);
    }, []);
    return (
      <ParametersSection
        step={step}
        readOnly={false}
        onEdit={onEdit}
        fieldIssues={{}}
        schema={options.schema ?? schemaSample}
        customActions={options.customActions ?? []}
        connections={options.connections}
        candidates={[]}
      />
    );
  }
  render(<Editor />, { wrapper: MemoryRouter });
  return {
    ops: doc.ops,
    text: () => doc.text,
    /** The `with` block of the step that the text holds. */
    withValue: () => parseDagDoc(doc.text).steps[0]?.value.with,
    setText: (text: string) =>
      act(() => {
        doc.text = text;
        show(text);
      }),
  };
}

const wait = () =>
  act(() => vi.advanceTimersByTime(PARAMETERS_DEBOUNCE_MS + 10));

/** A custom action with a list of objects, each a scalar or a reference. */
const ROWS_ACTION: EditorCustomActionHint = {
  name: 'my.rows',
  inputSchema: {
    type: 'object',
    properties: {
      rows: {
        type: 'array',
        items: {
          type: 'object',
          properties: {
            n: { oneOf: [{ type: 'integer' }, { type: 'string' }] },
            name: { type: 'string' },
          },
        },
      },
    },
  },
};

const PROTO_ROW = '{"__proto__": "p", "name": "r"}';

const rowsStep = (withValue: Record<string, unknown>): StepView => ({
  ...httpStep,
  action: ROWS_ACTION.name,
  value: { name: 'rows', action: ROWS_ACTION.name, with: withValue },
});

describe('ParametersSection', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  // The widgets of the theme set their own heights: the form container pins
  // one height for text, number and select controls.
  it('pins one control height and a gap under group descriptions', () => {
    setup(httpStep);
    const box = document.querySelector('[data-field-path="with"]')!;
    expect(box.className).toContain(FORM_CONTROLS);
    expect(FORM_CONTROLS).toContain(':h-7');
    expect(FORM_CONTROLS).toContain('select-trigger');
    expect(FORM_CONTROLS).toContain('__description');
  });

  it('emits one setStepField for one changed field', () => {
    const { onEdit } = setup(httpStep);
    const url = screen.getByLabelText('url');
    expect(url).toHaveValue('${params.API_URL}');
    fireEvent.change(url, { target: { value: 'https://example.com/items' } });
    expect(onEdit).not.toHaveBeenCalled();
    wait();
    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(onEdit).toHaveBeenCalledWith({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'url'],
      value: 'https://example.com/items',
    });
  });

  it('coalesces several changes of one field', () => {
    const { onEdit } = setup(httpStep);
    const url = screen.getByLabelText('url');
    fireEvent.change(url, { target: { value: 'h' } });
    fireEvent.change(url, { target: { value: 'ht' } });
    wait();
    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(onEdit.mock.calls[0]?.[0]?.value).toBe('ht');
  });

  it('removes a header with an undefined value', () => {
    const { onEdit } = setup(httpStepWithHeaders);
    const headers = screen.getByRole('group', { name: 'headers' });
    const remove = headers.querySelectorAll('button[aria-label="Remove"]');
    fireEvent.click(remove[0]!);
    wait();
    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(onEdit).toHaveBeenCalledWith({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'headers', 'X'],
      value: undefined,
    });
  });

  // rjsf copies the form data key by key, which drops a __proto__ key: an
  // edit of another field leaves it in the step.
  it('keeps a __proto__ key of the step on an edit of another field', () => {
    const { onEdit } = setup({
      ...httpStepWithHeaders,
      value: {
        ...httpStepWithHeaders.value,
        with: {
          method: 'GET',
          url: 'https://example.com',
          headers: JSON.parse('{"__proto__": "x", "X": "a"}'),
        },
      },
    });
    fireEvent.change(screen.getByLabelText('url'), {
      target: { value: 'https://example.com/items' },
    });
    wait();
    expect(onEdit.mock.calls.map(([op]) => op.path)).toEqual([['with', 'url']]);
  });

  // rjsf keeps the items of a list as they are: a list written as a whole,
  // as on Add Item, keeps a __proto__ key of an item.
  it('writes a list with a __proto__ key of an item', () => {
    const { onEdit } = setup(rowsStep({ rows: [JSON.parse(PROTO_ROW)] }), {
      customActions: [ROWS_ACTION],
    });
    fireEvent.change(screen.getByDisplayValue('r'), {
      target: { value: 'rr' },
    });
    wait();
    fireEvent.click(screen.getByRole('button', { name: /add item/i }));
    wait();
    expect(onEdit.mock.calls.map(([op]) => op.path)).toEqual([
      ['with', 'rows', 0, 'name'],
      ['with', 'rows'],
    ]);
    const [row] = onEdit.mock.lastCall?.[0]?.value as unknown[];
    expect(Object.getOwnPropertyDescriptor(row, '__proto__')?.value).toBe('p');
  });

  // rjsf stores a value cleared in a list item as null: the field keeps its
  // reference box through the write and its echo. A value from outside
  // that comes before the write wins, and gives the field its control.
  it('keeps a reference cleared in a list item until a value from outside', () => {
    const at = (n: unknown) =>
      stringify({
        steps: [
          { name: 'rows', action: ROWS_ACTION.name, with: { rows: [{ n }] } },
        ],
      });
    const view = setupYaml(at('${c.d}'), { customActions: [ROWS_ACTION] });
    const n = screen.getByDisplayValue('${c.d}');
    act(() => n.focus());
    fireEvent.change(n, { target: { value: '' } });
    wait();
    expect(view.withValue()).toEqual({ rows: [{ n: null }] });
    expect(n).toBeInTheDocument();
    expect(n).toHaveFocus();

    fireEvent.change(n, { target: { value: '${e.f}' } });
    view.setText(at(5));
    wait();
    expect(screen.getByDisplayValue('5')).toHaveAttribute('type', 'number');
    expect(view.ops).toHaveLength(1);
  });

  it('emits nothing on mount and unmount', () => {
    const { onEdit, unmount } = setup(httpStepWithHeaders);
    wait();
    unmount();
    expect(onEdit).not.toHaveBeenCalled();
  });

  it('sends a pending change on unmount', () => {
    const { onEdit, unmount } = setup(httpStep);
    fireEvent.change(screen.getByLabelText('url'), { target: { value: 'u' } });
    unmount();
    expect(onEdit).toHaveBeenCalledTimes(1);
  });

  it('emits nothing when read-only', () => {
    const { onEdit, unmount } = setup(httpStep, { readOnly: true });
    expect(screen.getByLabelText('url')).toBeDisabled();
    fireEvent.change(screen.getByLabelText('url'), { target: { value: 'u' } });
    wait();
    unmount();
    expect(onEdit).not.toHaveBeenCalled();
  });

  it('lists the keys that the schema does not know and keeps them', () => {
    const { onEdit } = setup(httpStepWithHeaders);
    const other = screen.getByTestId('ve-other-keys');
    expect(other).toHaveTextContent('legacy_key');
    expect(other).toHaveTextContent('"kept"');
    fireEvent.change(screen.getByLabelText('url'), { target: { value: 'u' } });
    wait();
    expect(onEdit.mock.calls.map((call) => call[0].path)).toEqual([
      ['with', 'url'],
    ]);
  });

  it('shows a field issue next to its field', () => {
    const issue: ValidationIssue = {
      severity: ValidationIssueSeverity.error,
      source: ValidationIssueSource.build,
      message: 'url must use https',
      fieldPath: 'steps[0].with.url',
    };
    setup(httpStep, { fieldIssues: { 'with.url': [issue] } });
    const message = screen.getByText('url must use https');
    const url = screen.getByLabelText('url');
    const timeout = document.querySelector('input[type="number"]')!;
    // The message sits between the url input and the next field.
    const after = Node.DOCUMENT_POSITION_FOLLOWING;
    expect(url.compareDocumentPosition(message) & after).toBeTruthy();
    expect(message.compareDocumentPosition(timeout) & after).toBeTruthy();
  });

  it('shows the essential fields of a large action', () => {
    setup({
      ...httpStep,
      action: 'k8s.run',
      value: {
        action: 'k8s.run',
        with: { image: 'alpine', pod: { restart_policy: 'Never' } },
      },
    });
    expect(
      screen.getByText('Edit the other fields in YAML')
    ).toBeInTheDocument();
    expect(screen.getByLabelText('image')).toHaveValue('alpine');
    expect(screen.queryByText('pod')).toBeNull();
    expect(screen.queryByTestId('ve-other-keys')).toBeNull();
  });

  it('edits the routes of a router step', () => {
    const { onEdit } = setup(routerStep);
    expect(screen.getByLabelText('value')).toHaveValue('${CODE}');
    fireEvent.click(screen.getByRole('button', { name: 'Remove route 200' }));
    expect(onEdit).toHaveBeenCalledWith({
      kind: 'setRouteTargets',
      step: 'steps[3]',
      pattern: '200',
      targets: [],
    });
    expect(screen.queryByTestId('ve-other-keys')).toBeNull();
  });

  it('explains when the action has no parameter form', () => {
    setup({
      ...httpStep,
      action: 'noop',
      value: { action: 'noop', with: { a: 1 } },
    });
    expect(
      screen.getByText(
        'No form for the parameters of this action. Edit them in the YAML section.'
      )
    ).toBeInTheDocument();
    expect(screen.getByTestId('ve-other-keys')).toHaveTextContent('a');
  });
});

describe.skipIf(!realSchema)('ParametersSection connection field', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  const connections: EditorConnections = {
    state: 'ready',
    workspace: 'global',
    list: [
      connectionHint({
        name: 'github',
        provider: ConnectionProviderName.oauth2,
        status: ConnectionStatus.connected,
        tools: { state: 'none' },
      }),
      connectionHint({
        name: 'gitlab',
        provider: ConnectionProviderName.oauth2,
        status: ConnectionStatus.connected,
        tools: { state: 'none' },
      }),
    ],
    refresh: vi.fn(),
    readTools: vi.fn(),
  };
  const step = (connection: string): StepView => ({
    ...httpStep,
    value: {
      ...httpStep.value,
      with: { method: 'GET', url: 'https://api.github.com', connection },
    },
  });
  const show = (name: string) =>
    setup(step(name), { schema: realSchema!, connections });
  const trigger = () => screen.getByRole('button', { name: /^connection/ });

  it('sets the picked connection in the step', () => {
    const { onEdit } = show('github');
    fireEvent.click(trigger());
    fireEvent.click(screen.getByRole('option', { name: /^gitlab/ }));
    wait();

    expect(onEdit).toHaveBeenCalledWith({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'connection'],
      value: 'gitlab',
    });
  });

  it('removes the key from the step when cleared', () => {
    const { onEdit } = show('github');
    fireEvent.click(
      screen.getByRole('button', { name: 'Clear the connection' })
    );
    wait();

    expect(onEdit).toHaveBeenCalledTimes(1);
    expect(onEdit).toHaveBeenCalledWith({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'connection'],
      value: undefined,
    });
  });

  it('shows the issue of the connection under the field', () => {
    const issue: ValidationIssue = {
      severity: ValidationIssueSeverity.warning,
      source: ValidationIssueSource.connection,
      message: 'connection "gone" is not in workspace "ops"',
      fieldPath: 'steps[0].with.connection',
    };
    setup(step('gone'), {
      schema: realSchema!,
      connections,
      fieldIssues: { 'with.connection': [issue] },
    });

    const box = document.querySelector(
      '[data-field-path="with.connection"]'
    ) as HTMLElement;
    expect(box).toHaveTextContent('Unknown connection');
    expect(box).toHaveTextContent(issue.message);
  });
});

describe.skipIf(!realSchema)('ParametersSection mcp.call', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  const step = (withBlock: Record<string, unknown>): StepView => ({
    ...httpStep,
    action: 'mcp.call',
    value: { name: 'file', action: 'mcp.call', with: withBlock },
  });

  // The tool, then an input of its form, end in the step as two edits.
  it('sets the picked tool and its arguments in the step', () => {
    const { onEdit } = setup(step({ connection: 'tracker' }), {
      schema: realSchema!,
      connections: ready([tracker()]),
    });
    fireEvent.click(screen.getByRole('button', { name: /^tool/ }));
    fireEvent.click(screen.getByRole('option', { name: /^create_issue/ }));
    fireEvent.change(screen.getByLabelText('title*'), {
      target: { value: 'Crash' },
    });
    wait();

    expect(onEdit.mock.calls.map(([op]) => op)).toEqual([
      {
        kind: 'setStepField',
        step: 'steps[0]',
        path: ['with', 'tool'],
        value: 'create_issue',
      },
      {
        kind: 'setStepField',
        step: 'steps[0]',
        path: ['with', 'arguments'],
        value: { title: 'Crash' },
      },
    ]);
  });

  // Undo on a control that is not a text box changes the step while the
  // focus stays in the arguments: the fields follow the step at once.
  it('shows a reference that undo restores while a switch has the focus', () => {
    const call = (labels: unknown) =>
      step({
        connection: 'tracker',
        tool: 'create_issue',
        arguments: { labels },
      });
    const { setStep } = setup(call(['x']), {
      schema: realSchema!,
      connections: ready([tracker()]),
    });
    act(() => screen.getByRole('switch', { name: 'urgent' }).focus());

    setStep(call('${steps.tags.outputs.list}'));
    expect(screen.getByRole('textbox', { name: 'labels' })).toHaveValue(
      '${steps.tags.outputs.list}'
    );
    expect(screen.getByRole('switch', { name: 'urgent' })).toHaveFocus();
  });

  /** A tool with inputs of any value, an object, and lists. */
  const query: ConnectionTool = {
    name: 'query',
    inputSchema: {
      type: 'object',
      properties: {
        filter: {},
        data: { type: 'object' },
        anys: { type: 'array', items: {} },
        rows: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              n: { type: 'integer' },
              kind: { type: 'string', enum: ['a', 'b'] },
            },
          },
        },
        owner: { type: 'object', properties: { count: { type: 'integer' } } },
      },
    },
  };
  const queryText = (args: Record<string, unknown>) =>
    stringify({
      steps: [
        {
          name: 'q',
          action: 'mcp.call',
          with: { connection: 'tracker', tool: 'query', arguments: args },
        },
      ],
    });
  const onQuery = (args: Record<string, unknown>) => {
    const view = setupYaml(queryText(args), {
      schema: realSchema!,
      connections: ready([
        tracker({ state: 'ready', servers: [{ server: '', tools: [query] }] }),
      ]),
    });
    const argumentsOf = () =>
      (view.withValue() as { arguments?: unknown } | undefined)?.arguments;
    return { ...view, argumentsOf };
  };

  const AND = { and: [{ status: 'open' }, { label: 'bug' }] };
  const RENAMED = { and: [{ state: 'open' }, { label: 'bug' }] };
  const LIST = { anys: [{ a: 1 }, { c: 3 }] };
  // A JSON editor owns its value: the step takes it as one write at the
  // editor's path, so it holds what the editor shows, {} included, and the
  // editor keeps the text and the focus.
  it.each([
    ['an input', 'filter', { filter: { state: 'open' } }, {}, ['filter']],
    ['an object input', 'data', { data: { state: 'open' } }, {}, ['data']],
    ['a list item', 'anys-0', LIST, { b: 1 }, ['anys', 0]],
    ['an emptied list item', 'anys-0', LIST, {}, ['anys', 0]],
    ['a renamed key', 'filter', { filter: AND }, RENAMED, ['filter']],
    ['an extra argument', 'extra', { extra: { a: 1 } }, {}, ['extra']],
  ])('writes the JSON of %s whole', (_, name, args, value, path) => {
    const view = onQuery(args);
    const json = screen.getByRole('textbox', { name });
    const typed = JSON.stringify(value);
    act(() => json.focus());
    fireEvent.change(json, { target: { value: typed } });
    wait();

    const [key, index] = path as [string, number?];
    const items = (args as Record<string, unknown>)[key] as unknown[];
    expect(view.argumentsOf()).toEqual({
      ...args,
      [key]:
        index === undefined
          ? value
          : items.map((item, at) => (at === index ? value : item)),
    });
    expect(json).toBeInTheDocument();
    expect(json).toHaveFocus();
    expect(json).toHaveValue(typed);
    expect(view.ops).toEqual([
      expect.objectContaining({ path: ['with', 'arguments', ...path], value }),
    ]);
  });

  // An emptied JSON editor stays empty, though the step stores null for an
  // item of a list, and takes the next JSON as typed.
  it('empties the JSON of an input and of a list item', () => {
    const view = onQuery({ filter: { state: 'open' }, anys: [{ a: 1 }] });
    for (const name of ['filter', 'anys-0']) {
      const json = screen.getByRole('textbox', { name });
      act(() => json.focus());
      fireEvent.change(json, { target: { value: '' } });
      wait();
      expect(json).toHaveValue('');
      expect(json).toHaveFocus();
      expect(json).not.toHaveAttribute('aria-invalid');
      fireEvent.change(json, { target: { value: '[1]' } });
    }
    wait();
    expect(view.argumentsOf()).toEqual({ filter: [1], anys: [[1]] });
  });

  // A move by the list's buttons is written key by key: items with other
  // keys keep their places, and their keys stay with them.
  it.each([
    ['JSON items', 'anys', [{ a: 1 }, { b: 2 }, { c: 3 }]],
    ['items shown as fields', 'rows', [{ n: 1 }, { kind: 'a' }, { n: 3 }]],
  ])('moves %s with other keys down', (_, key, items) => {
    const view = onQuery({ [key]: items });
    const list = document.querySelector<HTMLElement>(
      `[data-field-path="with.arguments.${key}"]`
    )!;
    const [down] = within(list).getAllByRole('button', { name: /move down/i });
    fireEvent.click(down!);
    wait();
    expect(view.argumentsOf()).toEqual({
      [key]: [items[1], items[0], items[2]],
    });
  });

  // The step stores two own writes in another shape: an item added without
  // a value as null, and an object that its fields emptied not at all. The
  // form takes them as values from outside, which leaves each control, its
  // value and the focus as they were.
  it('keeps the controls through writes stored in another shape', () => {
    const view = onQuery({ anys: ['x'], owner: { count: '${o.c}' } });
    const anys = document.querySelector<HTMLElement>(
      '[data-field-path="with.arguments.anys"]'
    )!;
    fireEvent.click(within(anys).getByRole('button', { name: /add item/i }));
    wait();
    expect(view.argumentsOf()).toEqual({
      anys: ['x', null],
      owner: { count: '${o.c}' },
    });
    const added = screen.getByRole('textbox', { name: 'anys-1' });
    expect(added.tagName).toBe('INPUT');
    expect(added).toHaveValue('');

    const count = screen.getByDisplayValue('${o.c}');
    act(() => count.focus());
    fireEvent.change(count, { target: { value: '' } });
    wait();
    expect(view.argumentsOf()).toEqual({ anys: ['x', null] });
    expect(count).toBeInTheDocument();
    expect(count).toHaveFocus();
    expect(screen.getByRole('textbox', { name: 'anys-1' })).toBe(added);
  });
});

// The server reads an empty map as one that is set, so a field cleared in
// the form must not leave its object behind.
describe.skipIf(!realSchema)('ParametersSection cleared objects', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it.each<[string, string, Record<string, unknown>, string]>([
    [
      'push_back',
      'human.task',
      { prompt: 'Check the build', push_back: { rewind_to: 'build' } },
      'build',
    ],
    [
      'password',
      'ssh.run',
      { host: 'h', command: 'uptime', password: { secret: 'prod/pass' } },
      'prod/pass',
    ],
    [
      'bastion',
      'ssh.run',
      { host: 'h', command: 'uptime', bastion: { host: 'jump.example.com' } },
      'jump.example.com',
    ],
  ])('removes %s of %s with its last field', (key, action, value, shown) => {
    const view = setupYaml(
      stringify({ steps: [{ name: 'a', action, with: value }] }),
      { schema: realSchema! }
    );
    const field = screen.getByDisplayValue(shown);
    act(() => field.focus());
    fireEvent.change(field, { target: { value: '' } });
    wait();

    expect(view.withValue()).toEqual(
      Object.fromEntries(Object.entries(value).filter(([k]) => k !== key))
    );
  });
});

// Removing the last row of a map removes the map's key from the step, and
// the maps that the removal empties, up to a list item, as before #4996.
describe.skipIf(!realSchema)('ParametersSection map rows', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  type Path = (string | number)[];

  const INTS = { type: 'object', additionalProperties: { type: 'integer' } };
  /** A custom action with a map of rows in each place that rjsf shows one. */
  const MAPS: EditorCustomActionHint = {
    name: 'my.maps',
    inputSchema: {
      type: 'object',
      properties: {
        message: { type: 'string' },
        codes: INTS,
        anyv: { type: 'object', additionalProperties: true },
        mixed: {
          type: 'object',
          properties: { name: { type: 'string' } },
          additionalProperties: { type: 'integer' },
        },
        holder: {
          type: 'object',
          properties: { codes: INTS, label: { type: 'string' } },
        },
        groups: { type: 'object', additionalProperties: INTS },
        byname: {
          type: 'object',
          additionalProperties: {
            type: 'object',
            properties: { name: { type: 'string' }, codes: INTS },
          },
        },
        rows: {
          type: 'array',
          items: {
            type: 'object',
            properties: { label: { type: 'string' }, codes: INTS },
          },
        },
        maps: { type: 'array', items: INTS },
      },
    },
  };
  const REQUIRED_MAP: EditorCustomActionHint = {
    name: 'my.required',
    inputSchema: {
      type: 'object',
      required: ['codes'],
      properties: { message: { type: 'string' }, codes: INTS },
    },
  };

  const open = (action: string, value: Record<string, unknown>) =>
    setupYaml(stringify({ steps: [{ name: 'a', action, with: value }] }), {
      schema: realSchema!,
      customActions: [MAPS, REQUIRED_MAP],
    });
  /** The id that rjsf gives the field at path of the form. */
  const idOf = (path: Path) => ['root', ...path].join('_');
  const click = (id: string) => fireEvent.click(document.getElementById(id)!);
  const removeRow = (...path: Path) => click(`${idOf(path)}__remove`);
  const addRow = (...path: Path) => click(`${idOf(path)}__add`);
  const type = (path: Path, text: string) => {
    const input = document.getElementById(idOf(path))!;
    act(() => input.focus());
    fireEvent.change(input, { target: { value: text } });
  };
  /** Gives the map row at path a new name, as leaving its key box does. */
  const rename = (path: Path, name: string) => {
    const input = document.getElementById(`${idOf(path)}-key`)!;
    act(() => input.focus());
    fireEvent.blur(input, { target: { value: name } });
  };
  /** Runs each edit, each sent on its own. */
  const run = (edits: (() => void)[]) => {
    for (const edit of edits) {
      edit();
      wait();
    }
  };

  it.each<[string, Record<string, unknown>, (() => void)[], unknown]>([
    ['the only row', { codes: { a: 1 } }, [() => removeRow('codes', 'a')], {}],
    [
      'two rows, a then b',
      { codes: { a: 1, b: 2 } },
      [() => removeRow('codes', 'a'), () => removeRow('codes', 'b')],
      {},
    ],
    [
      'two rows, b then a',
      { codes: { a: 1, b: 2 } },
      [() => removeRow('codes', 'b'), () => removeRow('codes', 'a')],
      {},
    ],
    [
      'two rows in one send',
      { codes: { a: 1, b: 2 } },
      [
        () => {
          removeRow('codes', 'a');
          removeRow('codes', 'b');
        },
      ],
      {},
    ],
    [
      'the old row after a new row is filled',
      { codes: { a: 1 } },
      [
        () => addRow('codes'),
        () => type(['codes', 'newKey'], '5'),
        () => removeRow('codes', 'a'),
      ],
      { codes: { newKey: 5 } },
    ],
    [
      'the first of two new rows',
      {},
      [
        () => addRow('codes'),
        () => addRow('codes'),
        () => removeRow('codes', 'newKey'),
      ],
      { codes: { 'newKey-1': 'New Value' } },
    ],
    [
      'the only row, a new row, and the new row in one send',
      { codes: { a: 1 } },
      [
        () => {
          removeRow('codes', 'a');
          addRow('codes');
          removeRow('codes', 'newKey');
        },
      ],
      {},
    ],
    [
      'the only row, a new row, and the new row',
      { codes: { a: 1 } },
      [
        () => removeRow('codes', 'a'),
        () => addRow('codes'),
        () => removeRow('codes', 'newKey'),
      ],
      {},
    ],
    [
      'the only row, then a new row',
      { codes: { a: 1 } },
      [
        () => removeRow('codes', 'a'),
        () => addRow('codes'),
        () => type(['codes', 'newKey'], '9'),
      ],
      { codes: { newKey: 9 } },
    ],
    [
      'a row added in the same send',
      {},
      [
        () => {
          addRow('codes');
          removeRow('codes', 'newKey');
        },
        () => type(['message'], 'yo'),
      ],
      { message: 'yo' },
    ],
    [
      'a row added to a null map in the same send',
      { codes: null },
      [
        () => {
          addRow('codes');
          removeRow('codes', 'newKey');
        },
        () => type(['message'], 'yo'),
      ],
      { message: 'yo', codes: null },
    ],
    [
      'the only row of a map of any value',
      { anyv: { k: 'v' } },
      [() => removeRow('anyv', 'k')],
      {},
    ],
    [
      'the only row of an object with a field',
      { mixed: { extra: 1 } },
      [() => removeRow('mixed', 'extra')],
      {},
    ],
    [
      'the only row of an object whose field is set',
      { mixed: { extra: 1 } },
      [() => type(['mixed', 'name'], 'n'), () => removeRow('mixed', 'extra')],
      { mixed: { name: 'n' } },
    ],
    [
      'the only row of a map in an object',
      { holder: { codes: { a: 1 } } },
      [() => removeRow('holder', 'codes', 'a')],
      {},
    ],
    [
      'the only row of a map in an object with a field',
      { holder: { codes: { a: 1 }, label: 'l' } },
      [() => removeRow('holder', 'codes', 'a')],
      { holder: { label: 'l' } },
    ],
    [
      'the only row of a map in a row of a map',
      { groups: { g: { x: 1 } } },
      [() => removeRow('groups', 'g', 'x')],
      {},
    ],
    [
      'the only row of a map beside another row of a map',
      { groups: { g: { x: 1 }, h: { y: 2 } } },
      [() => removeRow('groups', 'g', 'x')],
      { groups: { h: { y: 2 } } },
    ],
    [
      'the only row of a map in an object in a row of a map',
      { byname: { n1: { name: 'a', codes: { x: 1 } } } },
      [() => removeRow('byname', 'n1', 'codes', 'x')],
      { byname: { n1: { name: 'a' } } },
    ],
    [
      'the only row of a map in a list item',
      { rows: [{ label: 'l', codes: { x: 1 } }] },
      [() => removeRow('rows', 0, 'codes', 'x')],
      { rows: [{ label: 'l' }] },
    ],
    [
      'the only row of the only map of a list item',
      { rows: [{ codes: { x: 1 } }, { label: 'z' }] },
      [() => removeRow('rows', 0, 'codes', 'x')],
      { rows: [{}, { label: 'z' }] },
    ],
    // A list item stays, so the items after it keep their places.
    [
      'the only row of a list item that is a map',
      { maps: [{ x: 1 }, { y: 2 }] },
      [() => removeRow('maps', 0, 'x')],
      { maps: [{}, { y: 2 }] },
    ],
  ])('removes %s', (_, value, edits, expected) => {
    const view = open(MAPS.name, { message: 'hi', ...value });
    run(edits);
    expect(view.withValue()).toEqual({
      message: 'hi',
      ...(expected as object),
    });
  });

  // A move in the same send gives the path of the emptied map to another
  // item, whose own empty map stays.
  it('keeps the empty map of an item moved with a row removal', () => {
    const view = open(MAPS.name, {
      rows: [
        { label: 'a', codes: { x: 1 } },
        { label: 'b', codes: {} },
      ],
    });
    const list = document.querySelector<HTMLElement>(
      '[data-field-path="with.rows"]'
    )!;
    run([
      () => {
        removeRow('rows', 0, 'codes', 'x');
        const [down] = within(list).getAllByRole('button', {
          name: /move down/i,
        });
        fireEvent.click(down!);
      },
    ]);
    const { rows } = view.withValue() as { rows: unknown[] };
    expect(rows[0]).toEqual({ label: 'b', codes: {} });
  });

  // A removal that leaves rows in its map, and a later change at the
  // map's path, end what the form knows of the removal: a new {} at the
  // path is written.
  it.each<[string, Record<string, unknown>, (() => void)[], unknown]>([
    [
      'a row added to it in the same send',
      { g: { x: 1 }, h: { y: 2 } },
      [
        () => {
          removeRow('groups', 'g', 'x');
          addRow('groups', 'g');
        },
        () => removeRow('groups', 'g'),
        () => addRow('groups'),
        () => rename(['groups', 'newKey'], 'g'),
      ],
      { h: { y: 2 }, g: {} },
    ],
    [
      'a row left',
      { g: { x: 1, z: 2 }, h: { y: 2 } },
      [
        () => removeRow('groups', 'g', 'x'),
        () => removeRow('groups', 'g'),
        () => addRow('groups'),
        () => rename(['groups', 'newKey'], 'g'),
      ],
      { h: { y: 2 }, g: {} },
    ],
    [
      'a rename onto its name',
      { a: { x: 1, y: 2 }, b: {} },
      [
        () => removeRow('groups', 'a', 'x'),
        () => rename(['groups', 'a'], 'c'),
        () => rename(['groups', 'b'], 'a'),
      ],
      { c: { y: 2 }, a: {} },
    ],
  ])(
    'keeps a new empty map where a row was removed, %s',
    (_, groups, edits, expected) => {
      const view = open(MAPS.name, { message: 'hi', groups });
      run(edits);
      expect(view.withValue()).toEqual({ message: 'hi', groups: expected });
    }
  );

  // The action changes and keeps the parameters, and the map is a JSON
  // editor there: an emptied editor writes {}.
  it('writes {} from a JSON editor where rows were removed', () => {
    const ARGS: EditorCustomActionHint = {
      name: 'my.args',
      inputSchema: {
        type: 'object',
        properties: {
          connection: { type: 'string' },
          tool: { type: 'string' },
          arguments: { type: 'object', properties: { data: INTS } },
        },
      },
    };
    const text = stringify({
      steps: [
        {
          name: 'a',
          action: ARGS.name,
          with: {
            connection: 'tracker',
            tool: 'query',
            arguments: { data: { a: 1, b: 2 } },
          },
        },
      ],
    });
    const tool: ConnectionTool = {
      name: 'query',
      inputSchema: { type: 'object', properties: { data: { type: 'object' } } },
    };
    const view = setupYaml(text, {
      schema: realSchema!,
      customActions: [ARGS],
      connections: ready([
        tracker({ state: 'ready', servers: [{ server: '', tools: [tool] }] }),
      ]),
    });
    run([() => removeRow('arguments', 'data', 'a')]);
    view.setText(view.text().replace(ARGS.name, 'mcp.call'));
    run([
      () =>
        fireEvent.change(screen.getByRole('textbox', { name: 'data' }), {
          target: { value: '{}' },
        }),
    ]);
    expect(view.withValue()).toMatchObject({ arguments: { data: {} } });
  });

  it('removes a required map with its only row', () => {
    const view = open(REQUIRED_MAP.name, { message: 'hi', codes: { a: 1 } });
    run([() => removeRow('codes', 'a')]);
    expect(view.withValue()).toEqual({ message: 'hi' });
  });

  it('removes the params of a DAG of agent.run and keeps the DAG', () => {
    const view = setupYaml(
      [
        'steps:',
        '  - name: a',
        '    action: agent.run',
        '    with:',
        '      prompt: p',
        '      dags:',
        '        - name: child',
        '          params:',
        '            region: us',
        '',
      ].join('\n'),
      { schema: realSchema! }
    );
    run([() => removeRow('dags', 0, 'params', 'region')]);
    expect(view.text()).toBe(
      [
        'steps:',
        '  - name: a',
        '    action: agent.run',
        '    with:',
        '      prompt: p',
        '      dags:',
        '        - name: child',
        '',
      ].join('\n')
    );
  });

  it.each([
    ['top down', ['Status', 'Owner']],
    ['bottom up', ['Owner', 'Status']],
  ])('removes the set of xlsx.update_rows row by row, %s', (_, order) => {
    const head = [
      'steps:',
      '  - name: a',
      '    action: xlsx.update_rows',
      '    with:',
      '      path: a.xlsx',
      '      key: ID',
      '      rows: ${rows}',
    ];
    const view = setupYaml(
      [
        ...head,
        '      set:',
        '        Status: status',
        '        Owner: owner',
        '',
      ].join('\n'),
      { schema: realSchema! }
    );
    run(order.map((key) => () => removeRow('set', key)));
    expect(view.text()).toBe([...head, ''].join('\n'));
  });

  /**
   * A built-in map that the form shows with rows: its path, the value of a
   * row, the value of a new row, and the text typed into a new row with
   * the value it gives, where the row has one text box.
   */
  const BUILTIN_MAPS: [string, Path, unknown, unknown, [string, unknown]?][] = [
    ['xlsx.update_rows', ['set'], 'v', {}],
    ['xlsx.append', ['set'], 'v', {}],
    ['xlsx.append', ['cells'], 'v', {}],
    ['xlsx.append', ['allowed'], ['a'], []],
    ['http.request', ['status_exit_codes'], 1, 'New Value', ['5', 5]],
    ['clickhouse.query', ['params'], 7, 'New Value', ['x', 'x']],
    ['clickhouse.query', ['settings'], true, 'New Value', ['x', 'x']],
    ['container.run', ['container'], 7, 'New Value', ['x', 'x']],
    ['container.run', ['host'], 7, 'New Value', ['x', 'x']],
    ['container.run', ['network'], 7, 'New Value', ['x', 'x']],
    ['container.run', ['exec'], 7, 'New Value', ['x', 'x']],
    ['data.filter', ['where'], {}, {}],
    ['decision.evaluate', ['questions'], {}, {}],
    [
      'decision.evaluate',
      ['questions', 'r1', 'criteria'],
      'v',
      'New Value',
      ['x', 'x'],
    ],
    ['human.task', ['form', 'properties'], {}, {}],
    ['human.task', ['push_back', 'form', 'properties'], {}, {}],
    ['agent.run', ['dags', 0, 'params'], 7, 'New Value', ['x', 'x']],
    ['chat.completion', ['dags', 0, 'params'], 7, 'New Value', ['x', 'x']],
  ];
  /** The value that holds leaf at path. */
  const nest = (path: Path, leaf: unknown): unknown =>
    path.reduceRight<unknown>(
      (value, part) => (typeof part === 'number' ? [value] : { [part]: value }),
      leaf
    );
  /** The with block that the step holds once the map at path is removed. */
  const without = (path: Path): unknown => {
    const item = path.findIndex((part) => typeof part === 'number');
    return item < 0 ? undefined : nest(path.slice(0, item + 1), {});
  };

  describe.each(BUILTIN_MAPS)('%s %j', (action, path, row, added, fill) => {
    const openMap = (rows: Record<string, unknown>) =>
      open(action, nest(path, rows) as Record<string, unknown>);

    it('removes the map with its only row', () => {
      const view = openMap({ k1: row });
      run([() => removeRow(...path, 'k1')]);
      expect(view.withValue()).toEqual(without(path));
    });

    it('keeps a new row when the old row is removed', () => {
      const view = openMap({ k1: row });
      const [text, filled] = fill ?? [];
      run([
        () => addRow(...path),
        () => text !== undefined && type([...path, 'newKey'], text),
        () => removeRow(...path, 'k1'),
      ]);
      expect(view.withValue()).toEqual(
        nest(path, { newKey: fill ? filled : added })
      );
    });

    it('keeps two new rows when the old row is removed', () => {
      const view = openMap({ k1: row });
      run([
        () => addRow(...path),
        () => addRow(...path),
        () => removeRow(...path, 'k1'),
      ]);
      expect(view.withValue()).toEqual(
        nest(path, { newKey: added, 'newKey-1': added })
      );
    });
  });
});
