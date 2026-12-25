// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import type { DagEditOp, ValidationIssue } from '../../contracts';
import { parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
import { buildActionCatalog } from '../catalog';
import { SandboxSection } from '../sections/sandbox/SandboxSection';
import { realSchema } from './realSchema';

/** The named sandboxes of the server, and the reads of the list. */
const sandboxesApi = vi.hoisted(() => ({
  reads: [] as unknown[],
  sandboxes: [
    { namespace: 'default', name: 'cache', image: 'python:3.13' },
    { namespace: 'team', name: 'other-team', image: 'node:22' },
  ],
}));

vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: (path: string, init: unknown) => {
    if (path === '/sandboxes' && init) sandboxesApi.reads.push(init);
    return {
      data:
        path === '/sandboxes' && init
          ? { sandboxes: sandboxesApi.sandboxes }
          : undefined,
      error: undefined,
      isLoading: false,
      mutate: vi.fn(),
    };
  },
}));

interface Options {
  /** The step to show, by its name; the first step without it. */
  step?: string;
  readOnly?: boolean;
  fieldIssues?: Record<string, ValidationIssue[]>;
  sandboxSupported?: boolean;
}

/**
 * Renders the section Where it runs of a step of text as the editor does:
 * each edit goes through an edit session, and the step is parsed back
 * from the text.
 */
function setup(text: string, options: Options = {}) {
  const doc = { text, session: null as EditSession | null };
  const catalog = buildActionCatalog(realSchema!, []);
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    doc.session = session;
    const onEdit = useCallback((op: DagEditOp) => session.apply(op), [session]);
    const step = options.step
      ? model.steps.find((item) => item.explicitName === options.step)!
      : model.steps[0]!;
    return (
      <SandboxSection
        step={step}
        model={model}
        catalog={catalog}
        schema={realSchema!}
        readOnly={options.readOnly ?? false}
        onEdit={onEdit}
        fieldIssues={options.fieldIssues ?? {}}
        candidates={[]}
      />
    );
  }
  const config = {
    sandboxSupported: options.sandboxSupported ?? true,
  } as Config;
  render(
    <ConfigContext.Provider value={config}>
      <Editor />
    </ConfigContext.Provider>
  );
  return {
    text: () => doc.text,
    undo: () => act(() => doc.session!.undo()),
  };
}

const whereItRuns = () =>
  screen.getByRole<HTMLSelectElement>('combobox', { name: 'Where it runs' });
const choose = (select: HTMLSelectElement, label: string) => {
  const option = Array.from(select.options).find(
    (item) => item.textContent === label
  )!;
  fireEvent.change(select, { target: { value: option.value } });
};
const network = () =>
  screen.getByRole<HTMLSelectElement>('combobox', { name: 'Network' });

/** Types text into the field with label and leaves it. */
function commit(label: string, text: string) {
  const field = screen.getByLabelText(label);
  fireEvent.change(field, { target: { value: text } });
  fireEvent.blur(field);
}

/** Opens the list of names, types query, and picks the row with name. */
function pickName(name: string | RegExp, query = '') {
  fireEvent.click(screen.getByRole('button', { name: /^Name/ }));
  if (query) {
    fireEvent.change(
      screen.getByRole('combobox', { name: 'Search sandboxes' }),
      { target: { value: query } }
    );
  }
  fireEvent.click(screen.getByRole('option', { name }));
}

const issue = (message: string): ValidationIssue => ({
  severity: ValidationIssueSeverity.error,
  source: ValidationIssueSource.build,
  message,
});

beforeEach(() => {
  sandboxesApi.reads.length = 0;
});

describe.skipIf(!realSchema)('Where it runs', () => {
  it('writes each choice as a person writes it in YAML', async () => {
    const { text, undo } = setup(
      ['steps:', '  - name: build', '    run: make', ''].join('\n')
    );
    expect(whereItRuns().value).toBe('absent');

    choose(whereItRuns(), 'In a sandbox');
    expect(text()).toBe(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    sandbox: true',
        '',
      ].join('\n')
    );
    expect(
      screen.getByText('Without a name, the sandbox lasts for this run only.')
    ).toBeVisible();
    expect(screen.getByLabelText('Image')).toHaveAttribute(
      'placeholder',
      'node:26'
    );

    commit('Image', 'python:3.13');
    choose(network(), 'Only these destinations');
    // A choice of a list writes nothing until it has an entry.
    expect(text()).toContain('    sandbox:\n      image: python:3.13\n');
    commit('Destinations', 'pypi.org\nfiles.pythonhosted.org');
    fireEvent.click(screen.getByText('More settings'));
    commit('Memory', '8GiB');
    pickName('Use the name dev', 'dev');
    expect(text()).toBe(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    sandbox:',
        '      image: python:3.13',
        '      network:',
        '        - pypi.org',
        '        - files.pythonhosted.org',
        '      memory: 8GiB',
        '      name: dev',
        '',
      ].join('\n')
    );

    choose(network(), 'No network');
    expect(text()).toContain('      network: []\n');
    // Edits of one task make one undo step: the next starts after it.
    await act(async () => {});
    choose(network(), 'The Internet');
    expect(text()).not.toContain('network');

    // Each change is one undo step.
    undo();
    expect(text()).toContain('      network: []\n');

    choose(whereItRuns(), 'On the host');
    expect(text()).toBe(
      ['steps:', '  - name: build', '    run: make', ''].join('\n')
    );
  });

  it('keeps the short form of a sandbox that another step describes', () => {
    const { text } = setup(
      [
        'steps:',
        '  - name: setup',
        '    run: npm ci',
        '    sandbox:',
        '      name: dev',
        '      image: node:22',
        '  - name: test',
        '    run: npm test',
        '    sandbox: true',
        '',
      ].join('\n'),
      { step: 'test' }
    );

    pickName(/^dev/);
    expect(text()).toContain(
      '  - name: test\n    run: npm test\n    sandbox: dev\n'
    );
    expect(
      screen.getByText('The step setup describes dev and its settings.')
    ).toBeVisible();
    // The settings belong to the step that describes them.
    expect(screen.queryByLabelText('Image')).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Clear the name' }));
    expect(text()).toContain('    run: npm test\n    sandbox: true\n');
  });

  it('keeps comments and references', () => {
    const before = [
      'steps:',
      '  - name: build',
      '    run: make',
      '    # Shared with the release DAG.',
      '    sandbox:',
      '      name: ${SANDBOX} # from params',
      '      image: ${IMAGE}',
      '',
    ].join('\n');
    const { text } = setup(before);

    expect(screen.getByRole('button', { name: /^Name/ })).toHaveTextContent(
      '${SANDBOX}'
    );
    expect(screen.getByLabelText('Image')).toHaveValue('${IMAGE}');

    choose(network(), 'No network');
    expect(text()).toBe(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    # Shared with the release DAG.',
        '    sandbox:',
        '      name: ${SANDBOX} # from params',
        '      image: ${IMAGE}',
        '      network: []',
        '',
      ].join('\n')
    );
  });

  it('shows a value that it does not edit and keeps it', () => {
    const before = [
      'steps:',
      '  - name: build',
      '    run: make',
      '    sandbox:',
      '      network: github.com',
      '      gpus: 1',
      '',
    ].join('\n');
    const { text } = setup(before, {
      fieldIssues: { 'sandbox.gpus': [issue('unknown key')] },
    });

    expect(network().value).toBe('other');
    expect(screen.getByText('"github.com"')).toBeVisible();
    // The issue of a key that the form has no field for shows under the choice.
    expect(screen.getByText('unknown key')).toBeVisible();

    commit('Image', 'node:22');
    expect(text()).toContain('      network: github.com\n      gpus: 1\n');
  });

  it('shows the sandbox of the DAG as the first choice', () => {
    const { text } = setup(
      [
        'sandbox:',
        '  name: work',
        'steps:',
        '  - name: build',
        '    run: make',
        '',
      ].join('\n')
    );

    expect(
      Array.from(whereItRuns().options).map((item) => item.textContent)
    ).toEqual([
      "In the workflow's sandbox (work)",
      'In another sandbox',
      'On the host',
    ]);
    expect(whereItRuns().value).toBe('absent');

    choose(whereItRuns(), 'On the host');
    expect(text()).toContain('    run: make\n    sandbox: false\n');
    choose(whereItRuns(), "In the workflow's sandbox (work)");
    expect(text()).not.toContain('sandbox: false');
  });

  it('says why a step cannot have a sandbox', () => {
    const text = [
      'sandbox: true',
      'steps:',
      '  - name: fetch',
      '    action: http.request',
      '    with:',
      '      url: https://example.com',
      '',
    ].join('\n');
    const refused = issue(
      'step "fetch" cannot run in a sandbox; set sandbox: false on the step'
    );
    const view = setup(text, { fieldIssues: { sandbox: [refused] } });

    expect(
      screen.getByText('Only run and harness.run steps can run in a sandbox.')
    ).toBeVisible();
    expect(
      screen.queryByRole('combobox', { name: 'Where it runs' })
    ).toBeNull();
    expect(screen.getByText(refused.message)).toBeVisible();

    fireEvent.click(screen.getByRole('button', { name: 'Run on the host' }));
    expect(view.text()).toContain(
      '      url: https://example.com\n    sandbox: false\n'
    );
  });

  it('removes a sandbox that a step cannot have', () => {
    const { text } = setup(
      [
        'steps:',
        '  - name: fetch',
        '    action: http.request',
        '    sandbox: true',
        '',
      ].join('\n')
    );

    fireEvent.click(screen.getByRole('button', { name: 'Remove the sandbox' }));
    expect(text()).toBe(
      ['steps:', '  - name: fetch', '    action: http.request', ''].join('\n')
    );
  });

  it('offers the sandboxes of the server, read when the list opens', () => {
    const { text } = setup(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    sandbox: true',
        '',
      ].join('\n')
    );
    expect(sandboxesApi.reads).toEqual([]);

    fireEvent.click(screen.getByRole('button', { name: /^Name/ }));
    expect(sandboxesApi.reads).toContainEqual({
      params: { query: { remoteNode: 'local' } },
    });
    // Only those of the namespace of the page.
    expect(screen.queryByRole('option', { name: /other-team/ })).toBeNull();
    fireEvent.click(screen.getByRole('option', { name: /^cache/ }));

    expect(text()).toContain('    sandbox:\n      name: cache\n');
    expect(screen.getByLabelText('Image')).toHaveAttribute(
      'placeholder',
      'python:3.13'
    );
    expect(
      screen.getByText('A named sandbox keeps the image that it was made from.')
    ).toBeVisible();
  });

  it('tells that a worker runs the step on a server that cannot', () => {
    setup(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    sandbox: true',
        '',
      ].join('\n'),
      { sandboxSupported: false }
    );

    expect(
      screen.getByText(
        'This server cannot run a sandbox, so a worker that can must run this workflow.'
      )
    ).toBeVisible();
    expect(whereItRuns()).toBeEnabled();
  });

  it('shows the sandbox without edits when read-only', () => {
    setup(
      [
        'steps:',
        '  - name: build',
        '    run: make',
        '    sandbox:',
        '      name: dev',
        '',
      ].join('\n'),
      { readOnly: true }
    );

    expect(whereItRuns()).toBeDisabled();
    expect(screen.getByRole('button', { name: /^Name/ })).toBeDisabled();
    expect(screen.getByLabelText('Image')).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Clear the name' })).toBeNull();
  });
});
