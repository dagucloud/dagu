// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { ConnectionTool } from '@/features/dags/components/dag-editor/connectionSchema';
import {
  createIssue,
  openTools,
  ready,
  renderMcpCall,
  tracker,
} from './mcpFixtures';

vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

const issue = (args?: unknown) => ({
  connection: 'tracker',
  tool: 'create_issue',
  ...(args === undefined ? {} : { arguments: args }),
});

const lastArguments = (onChange: ReturnType<typeof vi.fn>) =>
  (onChange.mock.lastCall?.[0] as { arguments?: unknown }).arguments;

/** A tracker whose one server lists tools. */
const trackerWith = (...tools: ConnectionTool[]) =>
  ready([tracker({ state: 'ready', servers: [{ server: '', tools }] })]);

/** A tool with an integer, and lists of integers, objects and any values. */
const batch: ConnectionTool = {
  name: 'batch',
  inputSchema: {
    type: 'object',
    properties: {
      count: { type: 'integer' },
      ids: { type: 'array', items: { type: 'integer' } },
      rows: {
        type: 'array',
        items: {
          type: 'object',
          properties: {
            n: { type: 'integer' },
            kind: { type: 'string', enum: ['a', 'b'] },
            meta: {},
          },
        },
      },
      anys: { type: 'array', items: {} },
      filter: {},
    },
  },
};

const pickTool = (name: string) =>
  fireEvent.click(
    within(openTools()).getByRole('option', { name: new RegExp(`^${name}`) })
  );

describe('McpArgumentsField', () => {
  it('takes each input of the tool in a field', () => {
    renderMcpCall(issue());

    // Required inputs are marked, and the descriptions are shown.
    expect(screen.getByLabelText('title*')).toBeInTheDocument();
    expect(screen.getByText('priority').parentElement).toHaveTextContent(
      /^priority \*$/
    );
    expect(screen.getByText('estimate').parentElement).toHaveTextContent(
      /^estimate$/
    );
    expect(screen.getByText('The title of the issue.')).toBeInTheDocument();
    expect(screen.getByText('Points.')).toBeInTheDocument();
    expect(screen.getByText('Who owns the issue.')).toBeInTheDocument();
    const priority = screen.getByRole('combobox', { name: 'priority' });
    expect(
      within(priority)
        .getAllByRole('option')
        .map((option) => option.textContent)
    ).toEqual(['Not set', 'low', 'high']);
    expect(screen.getByRole('switch', { name: 'urgent' })).toBeInTheDocument();
    expect(
      screen.getByRole('spinbutton', { name: 'estimate' })
    ).toBeInTheDocument();
    expect(screen.getByLabelText('team')).toBeInTheDocument();
    expect(screen.getByLabelText('due')).toBeInTheDocument();
    // An input that the form cannot render takes a value or a reference.
    expect(screen.getByRole('textbox', { name: 'filter' })).toBeInTheDocument();
  });

  it('writes the arguments that the fields take', () => {
    const { onChange } = renderMcpCall(issue({ labels: ['bug'] }));

    fireEvent.change(screen.getByLabelText(/^title/), {
      target: { value: 'Crash' },
    });
    fireEvent.change(screen.getByRole('combobox', { name: 'priority' }), {
      target: { value: '1' },
    });
    fireEvent.change(screen.getByLabelText('team'), {
      target: { value: 'core' },
    });
    expect(lastArguments(onChange)).toEqual({
      labels: ['bug'],
      title: 'Crash',
      priority: 'high',
      owner: { team: 'core' },
    });
  });

  // A reference resolves to text when the step runs, which the field says
  // for an input of another type.
  it('takes a reference in a field of any type', () => {
    const { onChange } = renderMcpCall(issue());
    const estimate = screen.getByRole('spinbutton', { name: 'estimate' });
    const group = estimate.parentElement!.parentElement!.parentElement!;
    fireEvent.click(within(group).getByRole('button', { name: 'Reference' }));
    fireEvent.change(within(group).getByRole('textbox'), {
      target: { value: '${steps.size.outputs.points}' },
    });

    expect(lastArguments(onChange)).toEqual({
      estimate: '${steps.size.outputs.points}',
    });
    expect(group).toHaveTextContent('A reference is sent as text.');
  });

  // A free-form input takes JSON of its type, not a string of it.
  it('takes JSON in an input that has no fields', () => {
    const { onChange } = renderMcpCall(issue());
    const filter = screen.getByRole('textbox', { name: 'filter' });
    const group = filter.parentElement!.parentElement!;
    fireEvent.click(within(group).getByRole('button', { name: 'JSON' }));
    const json = within(group).getByRole('textbox', { name: 'filter' });

    fireEvent.change(json, { target: { value: '{"state": "open"' } });
    expect(json).toHaveAttribute('aria-invalid', 'true');
    expect(within(group).getByText('Not valid JSON')).toBeInTheDocument();
    expect(onChange).not.toHaveBeenCalled();

    fireEvent.change(json, { target: { value: '{"state": "open"}' } });
    expect(lastArguments(onChange)).toEqual({ filter: { state: 'open' } });
    expect(json).toHaveValue('{"state": "open"}');
  });

  it('takes the whole arguments as a reference', () => {
    const { onChange } = renderMcpCall(issue('${steps.plan.outputs.args}'));

    const input = screen.getByRole('textbox', { name: 'arguments' });
    expect(input).toHaveValue('${steps.plan.outputs.args}');
    expect(screen.queryByLabelText(/^title/)).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Fields' }));
    fireEvent.change(screen.getByLabelText(/^title/), {
      target: { value: 'Crash' },
    });
    expect(lastArguments(onChange)).toEqual({ title: 'Crash' });
  });

  // The input schema takes other keys: they are edited in place.
  it('keeps the arguments that the tool does not list, to remove them', () => {
    const { onChange } = renderMcpCall(issue({ title: 'Crash', board: 7 }));

    expect(screen.getByText('Not in the inputs of create_issue')).toBeVisible();
    expect(screen.getByRole('textbox', { name: 'board' })).toHaveValue('7');

    fireEvent.click(screen.getByRole('button', { name: 'Remove board' }));
    expect(lastArguments(onChange)).toEqual({ title: 'Crash' });
    expect(screen.queryByText('Not in the inputs of create_issue')).toBeNull();
  });

  it('adds an argument that the tool does not list', () => {
    const { onChange } = renderMcpCall(issue());
    fireEvent.click(screen.getByRole('button', { name: 'Add an argument' }));
    const name = screen.getByRole('textbox', { name: 'Argument name' });
    // An input of the tool has its own field.
    fireEvent.change(name, { target: { value: 'title' } });
    expect(screen.getByRole('button', { name: 'Add' })).toBeDisabled();

    fireEvent.change(name, { target: { value: 'board' } });
    fireEvent.keyDown(name, { key: 'Enter' });
    const board = screen.getByRole('textbox', { name: 'board' });
    expect(board).toHaveFocus();
    fireEvent.change(board, { target: { value: 'core' } });
    expect(lastArguments(onChange)).toEqual({ board: 'core' });
  });

  it('moves the focus back to its button when a new name is dropped', () => {
    renderMcpCall(issue());
    fireEvent.click(screen.getByRole('button', { name: 'Add an argument' }));
    const name = screen.getByRole('textbox', { name: 'Argument name' });
    expect(name).toHaveFocus();

    fireEvent.keyDown(name, { key: 'Escape' });
    expect(
      screen.getByRole('button', { name: 'Add an argument' })
    ).toHaveFocus();
  });

  // rjsf keeps a cleared key without a value: the row stays under the
  // cursor, so that another value can be typed in it.
  it('keeps the row of an argument whose value is cleared', () => {
    const { onChange } = renderMcpCall(issue({ board: 7 }));
    const board = screen.getByRole('textbox', { name: 'board' });
    act(() => board.focus());
    fireEvent.change(board, { target: { value: '' } });
    expect(screen.getByRole('textbox', { name: 'board' })).toBe(board);
    expect(board).toHaveFocus();
    fireEvent.change(board, { target: { value: '8' } });
    expect(lastArguments(onChange)).toEqual({ board: 8 });

    fireEvent.click(screen.getByRole('button', { name: 'Add an argument' }));
    const name = screen.getByRole('textbox', { name: 'Argument name' });
    fireEvent.change(name, { target: { value: 'lane' } });
    fireEvent.keyDown(name, { key: 'Enter' });
    const lane = screen.getByRole('textbox', { name: 'lane' });
    fireEvent.change(lane, { target: { value: 'c' } });
    fireEvent.change(lane, { target: { value: '' } });
    expect(screen.getByRole('textbox', { name: 'lane' })).toBe(lane);
    expect(lane).toHaveFocus();
  });

  // additionalProperties: false allows no other key, which shows as it is.
  it('adds no argument to an input that takes no other key', () => {
    renderMcpCall(
      { connection: 'tracker', tool: 'strict', arguments: { board: 7 } },
      {
        connections: trackerWith({
          name: 'strict',
          inputSchema: {
            type: 'object',
            properties: { title: { type: 'string' } },
            additionalProperties: false,
          },
        }),
      }
    );

    expect(screen.getByText('7')).toBeInTheDocument();
    expect(screen.queryByRole('textbox', { name: 'board' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Remove board' })).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Add an argument' })
    ).toBeNull();
  });

  // The focus stays in the field when the entry under it goes.
  it('moves the focus to the next argument after a removal', () => {
    renderMcpCall(issue({ board: 7, lane: 2 }));
    const board = screen.getByRole('button', { name: 'Remove board' });
    act(() => board.focus());

    fireEvent.click(board);
    const lane = screen.getByRole('button', { name: 'Remove lane' });
    expect(lane).toHaveFocus();

    fireEvent.click(lane);
    expect(screen.getByRole('group', { name: 'arguments' })).toContainElement(
      document.activeElement as HTMLElement
    );
  });

  // rjsf sets a value with lodash set, which refuses these keys.
  it('leaves an input that the form cannot set to YAML', () => {
    renderMcpCall(
      { connection: 'tracker', tool: 'odd', arguments: { constructor: 'x' } },
      {
        connections: trackerWith({
          name: 'odd',
          inputSchema: {
            type: 'object',
            properties: {
              constructor: { type: 'string' },
              title: { type: 'string' },
            },
          },
        }),
      }
    );

    expect(screen.getByLabelText('title')).toBeInTheDocument();
    expect(screen.queryByLabelText('constructor')).toBeNull();
    expect(screen.getByText('"x"')).toBeInTheDocument();
    expect(screen.getByText('Edit this field in YAML')).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Remove constructor' })
    ).toBeNull();
  });

  // A tool change changes no argument: an input of the new tool shows its
  // value, and the others stay apart until removed.
  it('keeps the arguments when the tool changes', () => {
    const { onChange } = renderMcpCall({
      connection: 'tracker',
      tool: 'list_issues',
      arguments: { title: 'Crash', limit: 5 },
    });
    expect(screen.getByLabelText('title')).toHaveValue('Crash');

    fireEvent.click(screen.getByRole('button', { name: /^tool/ }));
    fireEvent.click(screen.getByRole('option', { name: /^create_issue/ }));

    expect(onChange.mock.lastCall?.[0]).toEqual({
      connection: 'tracker',
      tool: 'create_issue',
      arguments: { title: 'Crash', limit: 5 },
    });
    expect(screen.getByLabelText(/^title/)).toHaveValue('Crash');
    expect(screen.getByText('Not in the inputs of create_issue')).toBeVisible();
    expect(screen.getByText('limit')).toBeInTheDocument();
  });

  // A press on a button that then unmounts sends no blur: the next tool
  // still shows its own inputs.
  it('shows the inputs of the next tool after a focused control goes', () => {
    renderMcpCall(issue({ title: 'Crash', board: 7 }));
    const remove = screen.getByRole('button', { name: 'Remove board' });
    act(() => remove.focus());
    fireEvent.click(remove);

    pickTool('list_issues');
    expect(screen.getByRole('spinbutton', { name: 'limit' })).toBeVisible();
    expect(screen.queryByRole('combobox', { name: 'priority' })).toBeNull();
  });

  // Tools that share an input of listed values: a value that the next tool
  // does not list shows as it is.
  it('shows a kept value that the next tool does not list', () => {
    const format = (name: string, values: string[]): ConnectionTool => ({
      name,
      inputSchema: {
        type: 'object',
        properties: { format: { type: 'string', enum: values } },
      },
    });
    renderMcpCall(
      {
        connection: 'tracker',
        tool: 'export',
        arguments: { format: 'json' },
      },
      {
        connections: trackerWith(
          format('export', ['json', 'xml']),
          format('render', ['text', 'html'])
        ),
      }
    );
    expect(screen.getByRole('combobox', { name: 'format' })).toHaveDisplayValue(
      'json'
    );

    pickTool('render');
    expect(screen.getByRole('textbox', { name: 'format' })).toHaveValue('json');
  });

  // A value of another shape than its input is shown as it is, never
  // dropped: text stays editable as text, anything else as JSON.
  it('shows a value that does not fit its input as it is', () => {
    const { onChange } = renderMcpCall(
      issue({ labels: '${steps.tags.outputs.list}', owner: { id: 3 } })
    );

    expect(screen.getByRole('textbox', { name: 'labels' })).toHaveValue(
      '${steps.tags.outputs.list}'
    );
    expect(screen.getAllByText('A reference is sent as text.')).toHaveLength(1);
    expect(screen.queryByLabelText('team')).toBeNull();
    const owner = screen.getByRole('textbox', { name: 'owner' });
    expect(owner).toHaveValue('{\n  "id": 3\n}');

    fireEvent.change(owner, { target: { value: '{"id": 4}' } });
    expect(lastArguments(onChange)).toMatchObject({ owner: { id: 4 } });
  });

  // The kinds of the fields follow the values once the focus leaves the
  // arguments, so a value that starts to fit keeps its control meanwhile.
  it('keeps a control while its value starts to fit its input', () => {
    const { onChange } = renderMcpCall(
      issue({ labels: '${steps.tags.outputs.list}', owner: { id: 3 } })
    );
    const labels = screen.getByRole('textbox', { name: 'labels' });
    act(() => labels.focus());
    fireEvent.change(labels, { target: { value: '' } });
    expect(screen.getByRole('textbox', { name: 'labels' })).toBe(labels);
    expect(labels).toHaveFocus();
    fireEvent.change(labels, { target: { value: '${steps.b.outputs.list}' } });
    expect(lastArguments(onChange)).toMatchObject({
      labels: '${steps.b.outputs.list}',
    });

    const owner = screen.getByRole('textbox', { name: 'owner' });
    act(() => owner.focus());
    fireEvent.change(owner, { target: { value: '{}' } });
    expect(screen.getByRole('textbox', { name: 'owner' })).toBe(owner);
    expect(owner).toHaveFocus();

    act(() => owner.blur());
    expect(screen.getByLabelText('team')).toBeInTheDocument();
  });

  // Text in place of JSON is the user's choice: it shows an empty text box
  // and sends the text that the user enters.
  it('takes text in place of a JSON value on request', () => {
    const { onChange } = renderMcpCall(
      issue({ board: 7, filter: { state: 'open' } })
    );
    for (const name of ['board', 'filter']) {
      const editor = screen
        .getByRole('textbox', { name })
        .closest<HTMLElement>('.space-y-1')!;
      fireEvent.click(within(editor).getByRole('button', { name: 'Text' }));
      expect(
        within(editor).getByRole('button', { name: 'Text' })
      ).toHaveAttribute('aria-pressed', 'true');
      const text = screen.getByRole('textbox', { name });
      expect(text).toHaveValue('');
      fireEvent.change(text, { target: { value: '${steps.a.outputs.b}' } });
      expect(lastArguments(onChange)).toMatchObject({
        [name]: '${steps.a.outputs.b}',
      });
    }
  });

  // A value from outside, as by undo, gives each field the control that it
  // calls for though the focus is in the arguments: no control shows one
  // value while the step holds another.
  it('follows a value from outside while the focus is in the arguments', () => {
    const view = renderMcpCall(issue({ labels: ['x'], estimate: 3, board: 7 }));
    act(() => screen.getByRole('switch', { name: 'urgent' }).focus());

    view.setFormData(
      issue({
        labels: '${steps.tags.outputs.list}',
        estimate: '${steps.a.outputs.n}',
        board: 8,
      })
    );
    expect(screen.getByRole('textbox', { name: 'labels' })).toHaveValue(
      '${steps.tags.outputs.list}'
    );
    expect(screen.getByRole('textbox', { name: 'estimate' })).toHaveValue(
      '${steps.a.outputs.n}'
    );
    expect(screen.getByRole('textbox', { name: 'board' })).toHaveValue('8');
  });

  // The editor that keeps a value that the user wrote gives way to another
  // value from outside, focus or not.
  it('follows a value from outside after the user wrote one', () => {
    const view = renderMcpCall(issue({ labels: '${steps.tags.outputs.list}' }));
    const labels = screen.getByRole('textbox', { name: 'labels' });
    act(() => labels.focus());
    fireEvent.change(labels, { target: { value: '' } });
    expect(screen.getByRole('textbox', { name: 'labels' })).toBe(labels);

    view.setFormData(issue({ labels: ['x'] }));
    expect(screen.queryByRole('textbox', { name: 'labels' })).toBeNull();
    expect(screen.getByDisplayValue('x')).toBeVisible();
  });

  // A value from outside also ends the user's choice of a mode.
  it('drops a picked mode for a value from outside', () => {
    const view = renderMcpCall(issue({ board: 7 }));
    const editor = screen
      .getByRole('textbox', { name: 'board' })
      .closest<HTMLElement>('.space-y-1')!;
    fireEvent.click(within(editor).getByRole('button', { name: 'Text' }));
    expect(screen.getByRole('textbox', { name: 'board' })).toHaveValue('');

    view.setFormData(issue({ board: 8 }));
    expect(
      within(editor).getByRole('button', { name: 'JSON' })
    ).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('textbox', { name: 'board' })).toHaveValue('8');
  });

  it('follows arguments that become a reference from outside', () => {
    const view = renderMcpCall(issue({ title: 'Crash' }));
    view.setFormData(issue('${steps.a.outputs.args}'));

    expect(screen.getByRole('button', { name: 'Reference' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );
    expect(screen.getByRole('textbox', { name: 'arguments' })).toHaveValue(
      '${steps.a.outputs.args}'
    );
  });

  // Arguments that are not an object take JSON, which keeps its editor
  // while the user writes an object in it.
  it('keeps the JSON of the arguments while the user writes an object', () => {
    renderMcpCall(issue([1]));
    const json = screen.getByRole('textbox', { name: 'arguments' });
    act(() => json.focus());
    fireEvent.change(json, { target: { value: '{}' } });
    expect(screen.getByRole('textbox', { name: 'arguments' })).toBe(json);

    act(() => json.blur());
    expect(screen.getByRole('button', { name: 'Fields' })).toBeVisible();
  });

  // A written editor gives way once its key takes a value from outside,
  // and does not come back for a later value that equals the written one.
  it('drops a written editor for a value from outside', () => {
    const view = renderMcpCall(
      issue({ labels: '${steps.tags.outputs.list}', title: 't' })
    );
    const labels = screen.getByRole('textbox', { name: 'labels' });
    act(() => labels.focus());
    fireEvent.change(labels, { target: { value: '' } });
    act(() => screen.getByLabelText(/^title/).focus());

    view.setFormData(issue({ labels: ['x'], title: 't' }));
    view.setFormData(issue({ title: 't2' }));
    expect(screen.queryByRole('textbox', { name: 'labels' })).toBeNull();
  });

  // rjsf stores a value cleared in a list as null, in an item and in an
  // object of an item, and leaves out one cleared beside the lists. The
  // field takes either for its own clear, keeps its control and the focus,
  // and still follows a value from outside.
  it.each([false, true])(
    'keeps the control of a value cleared in a list (strict: %s)',
    (strict) => {
      const view = renderMcpCall(
        {
          connection: 'tracker',
          tool: 'batch',
          arguments: {
            count: '${a.b}',
            ids: ['${x.y}'],
            rows: [{ n: '${c.d}', kind: '${k.k}', meta: 'text' }],
            anys: ['plain'],
          },
        },
        { connections: trackerWith(batch), strict }
      );
      const shown = ['${a.b}', '${x.y}', '${c.d}', '${k.k}', 'text', 'plain'];
      for (const value of shown) {
        const input = screen.getByDisplayValue(value);
        act(() => input.focus());
        fireEvent.change(input, { target: { value: '' } });
        expect(input).toBeInTheDocument();
        expect(input).toHaveFocus();
      }
      expect(lastArguments(view.onChange)).toEqual({
        count: undefined,
        ids: [null],
        rows: [{ n: null, kind: null, meta: null }],
        anys: [null],
      });

      view.setFormData({
        connection: 'tracker',
        tool: 'batch',
        arguments: {
          count: 4,
          ids: [5],
          rows: [{ n: 6, kind: 'a' }],
          anys: [{}],
        },
      });
      expect(screen.getByDisplayValue('4')).toHaveAttribute('type', 'number');
      expect(screen.getByDisplayValue('5')).toHaveAttribute('type', 'number');
      expect(screen.getByDisplayValue('6')).toHaveAttribute('type', 'number');
      expect(screen.getByDisplayValue('{}').tagName).toBe('TEXTAREA');
    }
  );

  // An emptied JSON editor stays empty, though rjsf stores null for an
  // item of a list, and takes the next JSON as typed.
  it('empties the JSON of an input and of a list item', () => {
    const view = renderMcpCall(
      {
        connection: 'tracker',
        tool: 'batch',
        arguments: { filter: { state: 'open' }, anys: [{ a: 1 }] },
      },
      { connections: trackerWith(batch) }
    );
    const filter = screen.getByRole('textbox', { name: 'filter' });
    // The query reads the JSON with its whitespace collapsed.
    const item = screen.getByDisplayValue('{ "a": 1 }');
    for (const json of [filter, item]) {
      act(() => json.focus());
      fireEvent.change(json, { target: { value: '' } });
      expect(json).toHaveValue('');
      expect(json).toHaveFocus();
      expect(json).not.toHaveAttribute('aria-invalid');
      fireEvent.change(json, { target: { value: '[1]' } });
    }
    expect(lastArguments(view.onChange)).toEqual({
      filter: [1],
      anys: [[1]],
    });
  });

  // JSON of another type than the input's is sent as typed, and marked.
  it('marks JSON of another type than its input', () => {
    const { onChange } = renderMcpCall(
      { connection: 'tracker', tool: 'store' },
      {
        connections: trackerWith({
          name: 'store',
          inputSchema: {
            type: 'object',
            properties: { data: { type: 'object' } },
          },
        }),
      }
    );
    const data = screen.getByRole('textbox', { name: 'data' });

    fireEvent.change(data, { target: { value: '5' } });
    expect(lastArguments(onChange)).toEqual({ data: 5 });
    expect(data).toHaveAttribute('aria-invalid', 'true');
    expect(data).toHaveAccessibleDescription('Expected type: object');

    fireEvent.change(data, { target: { value: '{"a": 1}' } });
    expect(lastArguments(onChange)).toEqual({ data: { a: 1 } });
    expect(data).not.toHaveAttribute('aria-invalid');
  });

  // An input past the bounds of the form says so; the inputs after it keep
  // their controls.
  it('says which input is too large to show as fields', () => {
    const keys = Array.from({ length: 600 }, (_, i) => [
      `k${i}`,
      { type: 'string' },
    ]);
    renderMcpCall(
      { connection: 'tracker', tool: 'wide' },
      {
        connections: trackerWith({
          name: 'wide',
          inputSchema: {
            type: 'object',
            properties: {
              record: {
                type: 'object',
                properties: Object.fromEntries(keys),
              },
              labels: { type: 'array', items: { type: 'string' } },
              limit: { type: 'integer' },
            },
          },
        }),
      }
    );

    const record = screen.getByRole('textbox', { name: 'record' });
    expect(record.parentElement).toHaveTextContent(
      'The schema of this input is too large to show as fields.'
    );
    expect(screen.getByRole('spinbutton', { name: 'limit' })).toBeVisible();
    expect(screen.queryByRole('textbox', { name: 'labels' })).toBeNull();
    expect(
      screen.getAllByText(
        'The schema of this input is too large to show as fields.'
      )
    ).toHaveLength(1);
  });

  it('says that a tool without inputs lists none', () => {
    renderMcpCall({ connection: 'tracker', tool: 'ping' });

    expect(screen.getByText('ping lists no inputs.')).toBeInTheDocument();
    // The arguments stay text or keys and values.
    expect(screen.getByRole('button', { name: 'Key/value' })).toBeVisible();
  });

  it('takes text or keys and values without a list of tools', () => {
    renderMcpCall(issue({ title: 'Crash' }), {
      connections: { state: 'unavailable' },
    });

    expect(screen.getByRole('button', { name: 'Key/value' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );
    expect(screen.getByDisplayValue('Crash')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Fields' })).toBeNull();
  });

  it('shows the arguments of a read-only form', () => {
    renderMcpCall(issue({ title: 'Crash', board: 7 }), { disabled: true });

    expect(screen.getByLabelText(/^title/)).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Fields' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Remove board' })).toBeNull();
  });

  // Tools that arrive while the user types in the arguments wait until the
  // focus leaves them, so the inputs do not change under the cursor.
  it('keeps the inputs while the user types in them', () => {
    const view = renderMcpCall(issue({ title: 'Crash' }), {
      connections: ready([tracker({ state: 'loading' })]),
    });
    const input = screen.getByDisplayValue('Crash');
    act(() => input.focus());

    view.setConnections(ready([tracker()]));
    expect(screen.getByDisplayValue('Crash')).toBe(input);

    act(() => input.blur());
    expect(screen.getByLabelText(/^title/)).toHaveValue('Crash');
    expect(screen.getByRole('button', { name: 'Fields' })).toBeVisible();
  });

  // A listing read again, as after a reconnect, waits the same way.
  it('keeps the inputs of a tool listed again while one has the focus', () => {
    const view = renderMcpCall(issue({ title: 'Crash' }));
    const title = screen.getByLabelText(/^title/);
    act(() => title.focus());

    // The server drops the estimate input.
    const properties = Object.fromEntries(
      Object.entries(
        (createIssue.inputSchema as { properties: Record<string, unknown> })
          .properties
      ).filter(([key]) => key !== 'estimate')
    );
    view.setConnections(
      trackerWith({
        ...createIssue,
        inputSchema: { type: 'object', properties },
      })
    );
    expect(screen.getByLabelText(/^title/)).toBe(title);
    expect(screen.getByRole('spinbutton', { name: 'estimate' })).toBeVisible();

    act(() => title.blur());
    expect(screen.queryByRole('spinbutton', { name: 'estimate' })).toBeNull();
  });
});
