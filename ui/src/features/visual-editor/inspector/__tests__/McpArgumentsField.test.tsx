// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { ready, renderMcpCall, tracker } from './mcpFixtures';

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

  // A reference resolves when the step runs, whatever the input's type.
  it('takes a reference in a field of any type', () => {
    const { onChange } = renderMcpCall(issue());
    const estimate = screen.getByRole('spinbutton', { name: 'estimate' });
    const group = estimate.parentElement!.parentElement!;
    fireEvent.click(within(group).getByRole('button', { name: 'Reference' }));
    fireEvent.change(within(group).getByRole('textbox'), {
      target: { value: '${steps.size.outputs.points}' },
    });

    expect(lastArguments(onChange)).toEqual({
      estimate: '${steps.size.outputs.points}',
    });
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

  it('keeps the arguments that the tool does not list, to remove them', () => {
    const { onChange } = renderMcpCall(issue({ title: 'Crash', board: 7 }));

    expect(screen.getByText('Not in the inputs of create_issue')).toBeVisible();
    expect(screen.getByText('board')).toBeInTheDocument();
    expect(screen.getByText('7')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Remove board' }));
    expect(lastArguments(onChange)).toEqual({ title: 'Crash' });
    expect(screen.queryByText('Not in the inputs of create_issue')).toBeNull();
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

  // A value of another shape than its input is shown as it is, never
  // dropped: text stays editable, and anything else is edited in YAML.
  it('shows a value that does not fit its input as it is', () => {
    renderMcpCall(
      issue({ labels: '${steps.tags.outputs.list}', owner: { id: 3 } })
    );

    expect(screen.getByRole('textbox', { name: 'labels' })).toHaveValue(
      '${steps.tags.outputs.list}'
    );
    expect(screen.queryByLabelText('team')).toBeNull();
    expect(screen.getByText(/"id": 3/)).toBeInTheDocument();
    expect(screen.getByText('Edit this field in YAML')).toBeInTheDocument();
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
    fireEvent.focus(input);

    view.setConnections(ready([tracker()]));
    expect(screen.getByDisplayValue('Crash')).toBe(input);

    fireEvent.blur(input);
    expect(screen.getByLabelText(/^title/)).toHaveValue('Crash');
    expect(screen.getByRole('button', { name: 'Fields' })).toBeVisible();
  });
});
