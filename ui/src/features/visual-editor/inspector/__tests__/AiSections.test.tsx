// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState, type ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import type { DagEditOp, ValidationIssue } from '../../contracts';
import {
  applyEdit,
  parseDagDoc,
  parseDagDocLenient,
  resolveStepNames,
} from '../../doc';
import { catalogSample } from '../../testing/fixtures';
import { useEditSession } from '../../useEditSession';
import {
  InspectorViewProvider,
  useInspectorView,
  useInspectorViewState,
  type InspectorView,
} from '../InspectorViewContext';
import { sectionOfPath, StepInspector } from '../StepInspector';
import { findFieldEditor } from './monacoMock';
import { realSchema } from './realSchema';

vi.mock(
  '@monaco-editor/react',
  async () => (await import('./monacoMock')).monacoModule
);
vi.mock('../monacoSetup', () => ({ monacoTheme: () => 'light' }));
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));
// The Model section reads its model choices, which these tests leave unread.
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: () => ({ data: undefined, error: undefined, mutate: vi.fn() }),
}));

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
  dagText('agent.run', 'provider: claude', 'prompt: hi', ...lines);
const chat = (...lines: string[]) =>
  dagText('chat.completion', 'prompt: hi', ...lines);

const issue = (field: string): ValidationIssue => ({
  severity: ValidationIssueSeverity.error,
  source: ValidationIssueSource.build,
  message: `problem in ${field}`,
  stepPath: 'steps[0]',
  fieldPath: `steps[0].${field}`,
});

/** The view of the split form, for a test that drives it from outside. */
const latest: { view: InspectorView | null } = { view: null };

function Split({ children }: { children: ReactNode }) {
  const view = useInspectorViewState();
  return <InspectorViewProvider value={view}>{children}</InspectorViewProvider>;
}

function ViewProbe() {
  latest.view = useInspectorView();
  return null;
}

/**
 * Renders the step form of the first step of text in a split view, as the
 * editor does: each edit goes through an edit session, and the step is
 * parsed back from the text.
 */
function setup(
  text: string,
  options: { readOnly?: boolean; issues?: ValidationIssue[] } = {}
) {
  const doc = { text, undo: () => {} };
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    doc.undo = session.undo;
    const onEdit = useCallback((op: DagEditOp) => session.apply(op), [session]);
    return (
      <StepInspector
        model={model}
        step="steps[0]"
        schema={realSchema!}
        catalog={catalogSample}
        customActions={[]}
        candidates={[]}
        issues={options.issues ?? []}
        readOnly={options.readOnly ?? false}
        onEdit={onEdit}
        onClose={vi.fn()}
        embedded
      />
    );
  }
  render(
    <Split>
      <Editor />
      <ViewProbe />
    </Split>,
    { wrapper: MemoryRouter }
  );
  return {
    text: () => doc.text,
    step: () => parseDagDoc(doc.text).steps[0]!.value,
    undo: () => act(() => doc.undo()),
  };
}

const sectionButton = (title: string) =>
  screen.getByRole('button', { name: new RegExp(`^${title}\\d*$`) });
const sectionOf = (title: string) => sectionButton(title).closest('section')!;

/** The titles of the sections of the parameters part, in their order. */
function sectionTitles(): string[] {
  const part = document.querySelector('[data-segment="parameters"]')!;
  return Array.from(
    part.querySelectorAll<HTMLElement>('section > button[aria-expanded]')
  ).map((button) => button.textContent ?? '');
}

/** The keys of the step that a section shows a field for. */
function keysOf(title: string): string[] {
  const paths = Array.from(
    sectionOf(title).querySelectorAll<HTMLElement>('[data-field-path]')
  ).map((box) => box.dataset.fieldPath!);
  return [
    ...new Set(
      paths.filter((path) => /^(with\.\w+|output_schema)$/.test(path))
    ),
  ].sort();
}

function focusPath(path: string) {
  act(() => latest.view?.setFocusPath(path));
}

beforeEach(() => {
  latest.view = null;
  localStorage.clear();
});

describe.skipIf(!realSchema)('AI step sections', () => {
  it('shows each key of agent.run in its section', () => {
    setup(agent());

    expect(sectionTitles()).toEqual([
      'General',
      'What it does',
      'Model',
      'System message',
      'Prompt',
      'Tools',
      'Skills',
      'Limits',
      'Output',
    ]);
    expect(keysOf('Model')).toEqual([
      'with.connection',
      'with.effort',
      'with.model',
      'with.provider',
    ]);
    expect(keysOf('System message')).toEqual(['with.system']);
    expect(keysOf('Prompt')).toEqual(['with.prompt']);
    expect(keysOf('Tools')).toEqual([
      'with.dags',
      'with.mcp_servers',
      'with.tools',
    ]);
    expect(keysOf('Skills')).toEqual(['with.skills']);
    expect(keysOf('Limits')).toEqual([
      'with.max_tool_calls',
      'with.max_tool_iterations',
      'with.sandbox',
    ]);
    expect(keysOf('Output')).toEqual(['output_schema']);
    // The MCP servers carry the label of their kind.
    expect(
      within(sectionOf('Tools')).getByText('MCP', { selector: 'span' })
    ).toBeVisible();
  });

  it('shows each key of chat.completion in its section', () => {
    setup(chat());

    expect(sectionTitles()).toEqual([
      'General',
      'What it does',
      'Model',
      'System message',
      'Prompt',
      'Tools',
      'Skills',
      'Limits',
      'Options',
      'Output',
    ]);
    expect(keysOf('Model')).toEqual([
      'with.connection',
      'with.model',
      'with.provider',
    ]);
    expect(keysOf('System message')).toEqual(['with.system']);
    expect(keysOf('Prompt')).toEqual([
      'with.files',
      'with.max_file_chars',
      'with.messages',
      'with.prompt',
    ]);
    // The list form of tools, which a chat step alone takes, shows only
    // when the step has it.
    expect(keysOf('Tools')).toEqual(['with.dags', 'with.mcp_servers']);
    expect(keysOf('Skills')).toEqual(['with.skills']);
    expect(keysOf('Limits')).toEqual([
      'with.max_tool_iterations',
      'with.max_tools',
      'with.tool_result_max_bytes',
    ]);
    expect(keysOf('Options')).toEqual([
      'with.max_tokens',
      'with.temperature',
      'with.top_p',
    ]);
    expect(keysOf('Output')).toEqual(['output_schema']);
  });

  // Each section writes its own keys, and the other keys stay as written.
  it('writes a key of one section and keeps the rest of the step', () => {
    const { text } = setup(chat('temperature: 0.2 # steady'));

    const system = within(sectionOf('System message')).getByRole('textbox');
    fireEvent.change(system, { target: { value: 'Be brief.' } });
    fireEvent.blur(system);

    expect(text()).toBe(
      [
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      prompt: hi',
        '      temperature: 0.2 # steady',
        '      system: Be brief.',
        '',
      ].join('\n')
    );
  });

  it('turns the sandbox on and off', () => {
    const { step } = setup(agent());
    const sandbox = within(sectionOf('Limits')).getByRole('switch', {
      name: 'sandbox',
    });
    expect(sandbox).toHaveAttribute('aria-checked', 'false');

    fireEvent.click(sandbox);
    fireEvent.blur(sandbox);
    expect(step().with).toMatchObject({ sandbox: true });
    expect(sandbox).toHaveAttribute('aria-checked', 'true');

    fireEvent.click(sandbox);
    fireEvent.blur(sandbox);
    expect(step().with).toMatchObject({ sandbox: false });
  });

  // Off overrides the sandbox that a merge key also gives.
  it('leaves a sandbox that a merge key gives to the YAML editor', () => {
    setup(
      [
        'x-sandboxed: &sandboxed',
        '  sandbox: true',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      <<: *sandboxed',
        '      provider: claude',
        '      prompt: hi',
        '',
      ].join('\n')
    );
    const limits = sectionOf('Limits');
    expect(within(limits).queryByRole('switch')).toBeNull();
    expect(within(limits).getByText('Edit this in YAML')).toBeVisible();
  });

  it('turns off a sandbox that a merge key gives', () => {
    const { step, text } = setup(
      [
        'x-sandboxed: &sandboxed',
        '  sandbox: true',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      <<: *sandboxed',
        '      provider: claude',
        '      prompt: hi',
        '      sandbox: true',
        '',
      ].join('\n')
    );
    const sandbox = within(sectionOf('Limits')).getByRole('switch', {
      name: 'sandbox',
    });
    expect(sandbox).toHaveAttribute('aria-checked', 'true');

    fireEvent.click(sandbox);
    fireEvent.blur(sandbox);
    expect(step().with).toMatchObject({ sandbox: false });
    expect(text()).toContain('      <<: *sandboxed\n');
  });

  it('edits output_schema of the step', async () => {
    const { step } = setup(agent());
    const output = sectionOf('Output');
    const toggle = within(output).getByRole('switch', {
      name: 'Require a specific output format',
    });

    fireEvent.click(toggle);
    expect(step().output_schema).toEqual({
      type: 'object',
      properties: { answer: { type: 'string' } },
      required: ['answer'],
      additionalProperties: false,
    });

    const editor = await findFieldEditor();
    fireEvent.change(editor, { target: { value: 'type: [' } });
    fireEvent.blur(editor);
    expect(within(output).getByRole('alert')).toBeVisible();
    expect(step().output_schema).toMatchObject({
      properties: { answer: { type: 'string' } },
    });

    const schema = [
      'type: object',
      'properties:',
      '  score: { type: number }',
      'additionalProperties: false',
    ].join('\n');
    fireEvent.change(editor, { target: { value: schema } });
    fireEvent.blur(editor);
    expect(step().output_schema).toEqual({
      type: 'object',
      properties: { score: { type: 'number' } },
      additionalProperties: false,
    });

    fireEvent.click(toggle);
    expect(step()).not.toHaveProperty('output_schema');
  });

  // The comments of the schema, and those typed in the field, stay.
  it('keeps the comments of output_schema', async () => {
    const { text } = setup(
      [
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with: { provider: claude, prompt: hi }',
        '    output_schema:',
        '      type: object',
        '      properties:',
        '        score:',
        '          type: number # from 0 to 1',
        '        note:',
        '          type: string',
        '      additionalProperties: false',
        '',
      ].join('\n')
    );
    const editor = await findFieldEditor();
    expect(editor).toHaveValue(
      [
        'type: object',
        'properties:',
        '  score:',
        '    type: number # from 0 to 1',
        '  note:',
        '    type: string',
        'additionalProperties: false',
      ].join('\n')
    );

    fireEvent.change(editor, {
      target: {
        value: [
          '# The verdict of the review.',
          '',
          'type: object',
          'properties:',
          '  score:',
          '    type: number # from 0 to 1',
          '  note:',
          '    type: string # one line',
          'additionalProperties: false',
          '# No other keys.',
        ].join('\n'),
      },
    });
    fireEvent.blur(editor);

    for (const comment of [
      '# The verdict of the review.',
      'type: number # from 0 to 1\n',
      'type: string # one line\n',
      '# No other keys.',
    ]) {
      expect(text()).toContain(comment);
    }
    // The field reads its comments back.
    expect((editor as HTMLTextAreaElement).value).toContain(
      '# The verdict of the review.'
    );
    expect((editor as HTMLTextAreaElement).value).toContain('# No other keys.');
  });

  // An integer past the precision of a float stays as written.
  it('shows the integers of output_schema exactly', async () => {
    setup(
      agent() +
        [
          '    output_schema:',
          '      type: object',
          '      properties:',
          '        id: { const: 9007199254740993 }',
          '',
        ].join('\n')
    );
    expect(((await findFieldEditor()) as HTMLTextAreaElement).value).toContain(
      '9007199254740993'
    );
  });

  // A property named '<<' is not a merge key.
  it('edits a schema with a quoted << property', async () => {
    setup(
      agent() +
        [
          '    output_schema:',
          '      type: object',
          '      properties:',
          "        '<<': { type: string }",
          '',
        ].join('\n')
    );
    expect(await findFieldEditor()).toBeEnabled();
    expect(
      within(sectionOf('Output')).queryByText('Edit this in YAML')
    ).toBeNull();
  });

  it('clears the error of a failed commit on undo', async () => {
    const { step, undo } = setup(agent());
    const output = sectionOf('Output');
    // Edits in one task make one undo step.
    const nextTask = () =>
      act(() => new Promise((done) => setTimeout(done, 0)));
    fireEvent.click(
      within(output).getByRole('switch', {
        name: 'Require a specific output format',
      })
    );
    await nextTask();
    const editor = await findFieldEditor();
    fireEvent.change(editor, {
      target: { value: 'type: object\nproperties: { n: { type: number } }' },
    });
    fireEvent.blur(editor);
    await nextTask();
    fireEvent.change(editor, { target: { value: 'type: [' } });
    fireEvent.blur(editor);
    expect(within(output).getByRole('alert')).toBeVisible();

    undo();
    expect(step().output_schema).toMatchObject({
      properties: { answer: { type: 'string' } },
    });
    expect(within(output).queryByRole('alert')).toBeNull();
  });

  // The edit itself refuses YAML that would tie the field to other nodes.
  it('refuses a field text with an alias in the edit', () => {
    const text = [
      'x-schema: &existing',
      '  answer: { type: string }',
      'steps:',
      '  - name: s',
      '    action: agent.run',
      '    with: { provider: claude, prompt: hi }',
      '',
    ].join('\n');
    const result = applyEdit(text, {
      kind: 'setStepFieldYaml',
      step: 'steps[0]',
      path: ['output_schema'],
      yaml: 'type: object\nproperties: *existing',
    });
    expect(result.ok).toBe(false);
  });

  it('refuses an alias in output_schema', async () => {
    const before = agent();
    const { text } = setup(before);
    fireEvent.click(
      within(sectionOf('Output')).getByRole('switch', {
        name: 'Require a specific output format',
      })
    );
    const written = text();
    expect(written).not.toBe(before);

    const editor = await findFieldEditor();
    fireEvent.change(editor, {
      target: { value: 'type: object\nproperties: *missing' },
    });
    fireEvent.blur(editor);

    expect(within(sectionOf('Output')).getByRole('alert')).toHaveTextContent(
      'Edit the anchors and aliases of the output format in YAML.'
    );
    expect(text()).toBe(written);
  });

  // A schema added to an anchored step would reach the steps that merge it.
  it('leaves output_schema of a shared step to the YAML editor', () => {
    setup(
      [
        'steps:',
        '  - &base',
        '    name: s',
        '    action: agent.run',
        '    with: { provider: claude, prompt: hi }',
        '  - <<: *base',
        '    name: t',
        '',
      ].join('\n')
    );
    const output = sectionOf('Output');

    expect(
      within(output).getByRole('switch', {
        name: 'Require a specific output format',
      })
    ).toBeDisabled();
    expect(within(output).getByText('Edit this in YAML')).toBeVisible();
  });

  it('counts the issues of each section', () => {
    setup(agent('sandbox: maybe', 'colour: red'), {
      issues: [
        issue('with.sandbox'),
        issue('with'),
        issue('output_schema'),
        issue('with.colour'),
      ],
    });

    expect(sectionButton('Limits')).toHaveTextContent(/^Limits1$/);
    expect(sectionButton('Prompt')).toHaveTextContent(/^Prompt1$/);
    expect(sectionButton('Output')).toHaveTextContent(/^Output1$/);
    expect(sectionButton('Model')).toHaveTextContent(/^Model$/);
    expect(
      screen.getByRole('button', { name: /^Parameters/, pressed: true })
    ).toHaveTextContent('4');
    // A key that the schema lacks shows read-only with its issue.
    const other = screen.getByTestId('ve-other-keys');
    expect(other).toHaveTextContent('colour');
    expect(other.parentElement).toHaveTextContent('problem in with.colour');
  });

  it('opens the section of a focus path and focuses its field', async () => {
    setup(chat());
    for (const title of ['Options', 'Output']) {
      fireEvent.click(sectionButton(title));
      expect(sectionButton(title)).toHaveAttribute('aria-expanded', 'false');
    }

    focusPath('with.top_p');
    expect(sectionButton('Options')).toHaveAttribute('aria-expanded', 'true');
    expect(
      sectionOf('Options').querySelector('[data-field-path="with.top_p"]')
    ).toContainElement(document.activeElement as HTMLElement);

    focusPath('output_schema');
    expect(sectionButton('Output')).toHaveAttribute('aria-expanded', 'true');
    expect(document.activeElement).toHaveRole('switch');
  });

  it('focuses an issue path from Settings', async () => {
    setup(
      agent('colour: red') +
        [
          '    output_schema:',
          '      type: object',
          '      properties: { tool_calls: { type: string } }',
          '',
        ].join('\n')
    );
    const segment = (name: RegExp) =>
      within(
        screen.getByRole('group', { name: 'Part of the form to show' })
      ).getByRole('button', { name });

    fireEvent.click(segment(/^Settings/));
    focusPath('with.colour');
    expect(segment(/^Parameters/)).toHaveAttribute('aria-pressed', 'true');
    expect(document.activeElement).toHaveAttribute(
      'data-field-path',
      'with.colour'
    );

    fireEvent.click(segment(/^Settings/));
    focusPath('output_schema.properties.tool_calls');
    expect(segment(/^Parameters/)).toHaveAttribute('aria-pressed', 'true');
    expect(document.activeElement).toBe(await findFieldEditor());
  });

  it('routes the paths of an AI step to its sections', () => {
    expect(sectionOfPath('with.sandbox', 'agent.run')).toBe('limits');
    expect(sectionOfPath('with.dags[0].name', 'agent.run')).toBe('tools');
    expect(sectionOfPath('with.max_tools', 'chat.completion')).toBe('limits');
    expect(sectionOfPath('with.messages[1]', 'chat.completion')).toBe('prompt');
    expect(sectionOfPath('with', 'chat.completion')).toBe('prompt');
    expect(sectionOfPath('output_schema', 'agent.run')).toBe('output');
    expect(sectionOfPath('with.colour', 'agent.run')).toBe('parameters');
    expect(sectionOfPath('name', 'agent.run')).toBe('general');
    expect(sectionOfPath('with.url')).toBe('parameters');
  });

  it('shows the sections read-only', () => {
    setup(agent('sandbox: true', 'system: Be brief.'), { readOnly: true });

    expect(
      within(sectionOf('Limits')).getByRole('switch', { name: 'sandbox' })
    ).toBeDisabled();
    expect(
      within(sectionOf('System message')).getByRole('textbox')
    ).toBeDisabled();
    expect(
      within(sectionOf('Output')).getByRole('switch', {
        name: 'Require a specific output format',
      })
    ).toBeDisabled();
  });
});
