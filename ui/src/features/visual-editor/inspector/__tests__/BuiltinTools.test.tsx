// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import {
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import { CLI_PROVIDERS } from '@/test/cliProviders';
import { readAiFacts } from '../../canvas/aiFacts';
import type { DagEditOp, ValidationIssue } from '../../contracts';
import { parseDagDoc, parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
import { ParametersSection } from '../sections/Parameters';
import { realSchema } from './realSchema';

// The built-in CLIs are those of the test fixture.
vi.mock('@/hooks/useCliProviders', async () => {
  const { CLI_PROVIDERS } = await import('@/test/cliProviders');
  return { useCliProviders: () => CLI_PROVIDERS };
});
// The Model section of a step reads its model choices, which these tests
// leave unread.
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: () => ({ data: undefined, error: undefined, mutate: vi.fn() }),
}));

/** The YAML of a DAG with one agent.run step of provider and `with` lines. */
function agent(provider: string, ...lines: string[]): string {
  return [
    'steps:',
    '  - name: s',
    '    action: agent.run',
    '    with:',
    `      provider: ${provider}`,
    '      prompt: hi',
    ...lines.map((line) => `      ${line}`),
    '',
  ].join('\n');
}

const issue = (field: string, message: string): ValidationIssue => ({
  severity: ValidationIssueSeverity.error,
  source: ValidationIssueSource.build,
  message,
  stepPath: 'steps[0]',
  fieldPath: `steps[0].${field}`,
});

/**
 * Renders the Tools section of the first step of text as the editor does:
 * each edit goes through an edit session, and the step is parsed back from
 * the text.
 */
function setup(
  text: string,
  options: {
    readOnly?: boolean;
    fieldIssues?: Record<string, ValidationIssue[]>;
  } = {}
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
        fieldIssues={options.fieldIssues ?? {}}
        schema={realSchema!}
        customActions={[]}
        modelDefaults={model.modelDefaults}
        docText={shown}
        candidates={[]}
        keys={['dags', 'tools', 'mcp_servers']}
      />
    );
  }
  render(<Editor />, { wrapper: MemoryRouter });
  return {
    text: () => doc.text,
    tools: () =>
      (parseDagDoc(doc.text).steps[0]?.value.with as Record<string, unknown>)
        .tools,
    apply: (op: DagEditOp) => act(() => void doc.session!.apply(op)),
  };
}

const block = () =>
  document.querySelector<HTMLElement>('[data-field-path="with.tools"]')!;
const box = (tool: string) =>
  within(block()).getByRole('checkbox', { name: tool });
const input = (name: string) => within(block()).getByRole('textbox', { name });

function addPattern(list: 'allowed' | 'denied', pattern: string) {
  fireEvent.change(input(`New ${list} command`), {
    target: { value: pattern },
  });
  fireEvent.keyDown(input(`New ${list} command`), { key: 'Enter' });
}

describe.skipIf(!realSchema)('built-in tools of an agent step', () => {
  it('offers the tools of tooled under the Built-in label', () => {
    setup(agent('tooled'));

    expect(within(block()).getByText('Built-in tools')).toBeVisible();
    expect(
      within(block()).getByText('Built-in', { selector: 'span' })
    ).toBeVisible();
    for (const tool of ['read', 'write', 'edit', 'search']) {
      expect(box(tool)).not.toBeChecked();
    }
    expect(input('New allowed command')).toBeVisible();
    expect(input('New denied command')).toBeVisible();
  });

  it.each(['read', 'write', 'edit', 'search'])(
    'writes %s: true and removes it again',
    (tool) => {
      const { text, tools } = setup(agent('tooled'));

      fireEvent.click(box(tool));
      expect(tools()).toEqual({ builtin: { [tool]: true } });
      expect(box(tool)).toBeChecked();

      // The maps that the removal empties go with it.
      fireEvent.click(box(tool));
      expect(text()).toBe(agent('tooled'));
    }
  );

  it('writes the command patterns of shell', () => {
    const { text, tools } = setup(agent('tooled'));

    addPattern('allowed', ' git diff * ');
    addPattern('allowed', 'go test *');
    addPattern('denied', 'git push');
    expect(tools()).toEqual({
      builtin: {
        shell: { allow: ['git diff *', 'go test *'], deny: ['git push'] },
      },
    });

    fireEvent.click(
      within(block()).getByRole('button', { name: 'Remove git diff *' })
    );
    expect(tools()).toEqual({
      builtin: { shell: { allow: ['go test *'], deny: ['git push'] } },
    });

    fireEvent.click(
      within(block()).getByRole('button', { name: 'Remove git push' })
    );
    fireEvent.click(
      within(block()).getByRole('button', { name: 'Remove go test *' })
    );
    expect(text()).toBe(agent('tooled'));
  });

  it('refuses a pattern that matches every command', () => {
    const { tools } = setup(agent('tooled'));

    fireEvent.change(input('New allowed command'), { target: { value: '*' } });
    const add = within(block()).getByRole('button', {
      name: 'Add allowed command',
    });
    expect(add).toBeDisabled();
    expect(
      within(block()).getByText(
        '* matches every command. Write a command prefix.'
      )
    ).toBeVisible();

    fireEvent.change(input('New allowed command'), { target: { value: ' ' } });
    expect(add).toBeDisabled();
    fireEvent.keyDown(input('New allowed command'), { key: 'Enter' });
    expect(tools()).toBeUndefined();
  });

  // The loader needs a non-empty allow list beside any deny list.
  it('waits for an allowed command before a denied one', () => {
    const { tools } = setup(agent('tooled'));

    addPattern('denied', 'git push');
    expect(tools()).toBeUndefined();
    expect(
      within(block()).getByRole('button', { name: 'Add denied command' })
    ).toBeDisabled();
    expect(
      within(block()).getByText('Add an allowed command before a denied one.')
    ).toBeVisible();
  });

  it('keeps the last allowed command while denied ones remain', () => {
    const before = agent(
      'tooled',
      'tools: { builtin: { shell: { allow: [git *], deny: [git push] } } }'
    );
    const { text } = setup(before);

    const remove = within(block()).getByRole('button', {
      name: 'Remove git *',
    });
    expect(remove).toBeDisabled();
    expect(
      within(block()).getByText(
        'Remove the denied commands before the last allowed one.'
      )
    ).toBeVisible();
    fireEvent.click(remove);
    expect(text()).toBe(before);
  });

  it('removes the shell with its last allowed command', () => {
    const { tools } = setup(
      agent(
        'tooled',
        'tools:',
        '  builtin:',
        '    read: true',
        '    shell: { allow: [git *], deny: [] }'
      )
    );

    fireEvent.click(
      within(block()).getByRole('button', { name: 'Remove git *' })
    );
    expect(tools()).toEqual({ builtin: { read: true } });
  });

  it.each([
    ['allow', '{ allow: null }'],
    ['deny', '{ allow: [git *], deny: null }'],
  ])('leaves %s: null to the YAML editor, with its error', (list, shell) => {
    const field = `with.tools.builtin.shell.${list}`;
    const message = `${list} must be a list of command patterns`;
    setup(agent('tooled', `tools: { builtin: { shell: ${shell} } }`), {
      fieldIssues: { [field]: [issue(field, message)] },
    });

    const box = block().querySelector<HTMLElement>(
      `[data-field-path="${field}"]`
    )!;
    expect(within(box).getByText('Edit this in YAML')).toBeVisible();
    expect(within(box).getByRole('alert')).toHaveTextContent(message);
    expect(within(box).queryByRole('textbox')).toBeNull();
  });

  // Without its local tool map, the step would take the merged one.
  it('leaves a local tool map over merged tools to the YAML editor', () => {
    const before = [
      'x-defaults: &defaults',
      '  tools: { builtin: { write: true } }',
      'steps:',
      '  - name: s',
      '    action: agent.run',
      '    with:',
      '      <<: *defaults',
      '      provider: tooled',
      '      prompt: hi',
      '      tools: { builtin: { read: true } }',
      '',
    ].join('\n');
    const { text } = setup(before);

    expect(
      within(block()).getByText(
        'These built-in tools share YAML through an anchor or alias. Edit them in YAML.'
      )
    ).toBeVisible();
    expect(
      within(block()).queryByRole('checkbox', { name: 'read' })
    ).toBeNull();
    expect(text()).toBe(before);
  });

  // An edit applies only when the loader takes the shell that it leaves.
  it.each([
    ['denied', "{ allow: ['*'] }"],
    ['allowed', '{ allow: [git *], deny: null }'],
  ])('adds no %s command to a shell the loader rejects', (list, shell) => {
    const before = agent('tooled', `tools: { builtin: { shell: ${shell} } }`);
    const { text } = setup(before);

    addPattern(list as 'allowed' | 'denied', 'go test *');
    expect(text()).toBe(before);
    expect(
      within(block()).getByRole('button', { name: `Add ${list} command` })
    ).toBeDisabled();
  });

  // A removal of the shell would drop the key that the form does not know.
  it('leaves a shell with an unknown key to the YAML editor', () => {
    setup(
      agent(
        'tooled',
        'tools: { builtin: { shell: { allow: [echo ok], denny: [echo no] } } }'
      )
    );

    const shell = block().querySelector<HTMLElement>(
      '[data-field-path="with.tools.builtin.shell"]'
    )!;
    expect(within(shell).getByText('Edit this in YAML')).toBeVisible();
    expect(within(shell).queryByRole('button')).toBeNull();
  });

  // The loader trims with Go's white space, which has U+0085.
  it('trims a pattern as the loader does', () => {
    const { tools } = setup(agent('tooled'));

    fireEvent.change(input('New allowed command'), {
      target: { value: '\u0085*\u0085' },
    });
    expect(
      within(block()).getByRole('button', { name: 'Add allowed command' })
    ).toBeDisabled();

    addPattern('allowed', '\u0085git diff *\u00a0');
    expect(tools()).toEqual({
      builtin: { shell: { allow: ['git diff *'] } },
    });
  });

  // Each edit touches its own key: comments and other keys stay.
  it('keeps comments and the rest of the tool map', () => {
    const before = agent(
      'tooled',
      '# The tools of the CLI.',
      'tools:',
      '  builtin:',
      '    read: true # always',
      '    shell:',
      '      allow:',
      '        - git diff * # review only'
    );
    const { text } = setup(before);

    fireEvent.click(box('search'));
    addPattern('allowed', 'go test *');

    expect(text()).toBe(
      agent(
        'tooled',
        '# The tools of the CLI.',
        'tools:',
        '  builtin:',
        '    read: true # always',
        '    shell:',
        '      allow:',
        '        - git diff * # review only',
        '        - go test *',
        '    search: true'
      )
    );
  });

  it('follows a switch of the provider', () => {
    const { apply } = setup(
      agent('tooled', 'tools: { builtin: { read: true } }')
    );
    expect(box('read')).toBeChecked();

    apply({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'provider'],
      value: 'prose',
    });
    expect(
      within(block()).getByText('The agent CLI prose has no built-in tools.')
    ).toBeVisible();
    expect(within(block()).queryByRole('checkbox')).toBeNull();
    expect(within(block()).queryByRole('textbox')).toBeNull();

    apply({
      kind: 'setStepField',
      step: 'steps[0]',
      path: ['with', 'provider'],
      value: ' tooled ',
    });
    expect(box('read')).toBeChecked();
  });

  it('says that prose has no built-in tools, with the error of a pick', () => {
    setup(agent('prose', 'tools: { builtin: { read: true } }'), {
      fieldIssues: {
        'with.tools': [
          issue(
            'with.tools',
            'the provider "prose" lacks control of its built-in tools, which tools needs'
          ),
        ],
      },
    });

    expect(
      within(block()).getByText('The agent CLI prose has no built-in tools.')
    ).toBeVisible();
    expect(within(block()).getByRole('alert')).toHaveTextContent(
      'the provider "prose" lacks control of its built-in tools, which tools needs'
    );
  });

  // The CLI paired of the fixture turns on write and edit only together.
  it('turns on and off together the tools that the CLI joins', () => {
    const { text, tools } = setup(agent('paired'));
    expect(
      within(block()).queryByRole('checkbox', { name: 'read' })
    ).toBeNull();

    fireEvent.click(box('write'));
    expect(tools()).toEqual({ builtin: { write: true, edit: true } });
    expect(box('edit')).toBeChecked();

    fireEvent.click(box('edit'));
    expect(text()).toBe(agent('paired'));
  });

  // A value that the server rejects shows its error at its place.
  it.each([
    ["'*'", 'with.tools.builtin.shell.allow[0]'],
    ['""', 'with.tools.builtin.shell.allow[0]'],
  ])('shows the error of the pattern %s', (pattern, field) => {
    const message =
      'a command pattern must be a command prefix; an empty pattern and * are not valid';
    setup(
      agent('tooled', `tools: { builtin: { shell: { allow: [${pattern}] } } }`),
      { fieldIssues: { [field]: [issue(field, message)] } }
    );

    const allow = block().querySelector<HTMLElement>(
      '[data-field-path="with.tools.builtin.shell.allow"]'
    )!;
    expect(within(allow).getByRole('alert')).toHaveTextContent(message);
    expect(allow.querySelector(`[data-field-path="${field}"]`)).not.toBeNull();
  });

  it('leaves shell: true to the YAML editor, with its error', () => {
    const field = 'with.tools.builtin.shell';
    const message =
      'shell must be an object with allow and deny; the value true is not valid because it allows every command';
    setup(agent('tooled', 'tools: { builtin: { read: true, shell: true } }'), {
      fieldIssues: { [field]: [issue(field, message)] },
    });

    const shell = block().querySelector<HTMLElement>(
      `[data-field-path="${field}"]`
    )!;
    expect(within(shell).getByText('Edit this in YAML')).toBeVisible();
    expect(within(shell).getByRole('alert')).toHaveTextContent(message);
    expect(within(shell).queryByRole('textbox')).toBeNull();
    expect(box('read')).toBeChecked();
  });

  it('leaves a tool map that shares YAML to the YAML editor', () => {
    setup(
      [
        'x-tools: &tools',
        '  builtin: { read: true }',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      provider: tooled',
        '      prompt: hi',
        '      tools: *tools',
        '',
      ].join('\n')
    );

    expect(
      within(block()).getByText(
        'These built-in tools share YAML through an anchor or alias. Edit them in YAML.'
      )
    ).toBeVisible();
    expect(within(block()).queryByRole('checkbox')).toBeNull();
  });

  // A key of a merge source can be an alias that names `tools`.
  it('leaves a local tool map over an aliased merged key to YAML', () => {
    setup(
      [
        'x-key: &toolKey tools',
        'x-defaults: &defaults',
        '  *toolKey : { builtin: { write: true } }',
        'steps:',
        '  - name: s',
        '    action: agent.run',
        '    with:',
        '      <<: *defaults',
        '      provider: tooled',
        '      prompt: hi',
        '      tools: { builtin: { read: true } }',
        '',
      ].join('\n')
    );

    expect(
      within(block()).queryByRole('checkbox', { name: 'read' })
    ).toBeNull();
  });

  // A custom harness that takes the name of a built-in CLI runs in its
  // place, so neither the form nor the canvas offers what the CLI has.
  it('offers nothing of a built-in CLI that a custom harness shadows', () => {
    const text = [
      'llm: { connection: anthropic-main, model: m }',
      'harnesses:',
      '  tooled:',
      '    binary: my-tooled',
      agent(
        'tooled',
        'tools: { builtin: { read: true } }',
        'mcp_servers: [docs]'
      ),
    ].join('\n');
    setup(text);

    expect(
      within(block()).getByText(
        'Choose an agent CLI to pick its built-in tools.'
      )
    ).toBeVisible();
    expect(
      screen.getByText('This agent CLI cannot use MCP servers.')
    ).toBeVisible();

    const model = parseDagDoc(text);
    const facts = readAiFacts(
      model.steps[0]!,
      model.modelDefaults,
      CLI_PROVIDERS,
      text
    );
    expect(facts?.model).toMatchObject({ via: 'tooled' });
    expect(facts?.tools).not.toContainEqual(
      expect.objectContaining({ kind: 'builtin', name: 'read' })
    );
    expect(facts?.tools).not.toContainEqual(
      expect.objectContaining({ kind: 'mcp', name: 'docs' })
    );
  });

  it('shows the tools read-only', () => {
    setup(
      agent(
        'tooled',
        'tools: { builtin: { read: true, shell: { allow: [git diff *] } } }'
      ),
      { readOnly: true }
    );

    expect(box('read')).toBeDisabled();
    expect(box('read')).toBeChecked();
    expect(within(block()).getByText('git diff *')).toBeVisible();
    expect(within(block()).queryByRole('textbox')).toBeNull();
    expect(within(block()).queryByRole('button')).toBeNull();
  });
});
