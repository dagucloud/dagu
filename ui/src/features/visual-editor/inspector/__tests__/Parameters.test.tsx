// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionProviderName,
  ConnectionStatus,
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import type {
  EditorConnections,
  EditorCustomActionHint,
  JSONSchema,
  StepView,
  ValidationIssue,
} from '../../contracts';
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
    const at = (n: unknown) => rowsStep({ rows: [{ n, name: 'r' }] });
    const { onEdit, setStep } = setup(at('${c.d}'), {
      customActions: [ROWS_ACTION],
    });
    const n = screen.getByDisplayValue('${c.d}');
    act(() => n.focus());
    fireEvent.change(n, { target: { value: '' } });
    wait();
    expect(onEdit).toHaveBeenCalledWith(
      expect.objectContaining({ path: ['with', 'rows', 0, 'n'], value: null })
    );
    setStep(at(null));
    expect(n).toBeInTheDocument();
    expect(n).toHaveFocus();

    fireEvent.change(n, { target: { value: '${e.f}' } });
    setStep(at(5));
    wait();
    expect(screen.getByDisplayValue('5')).toHaveAttribute('type', 'number');
    expect(onEdit).toHaveBeenCalledTimes(1);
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
});
