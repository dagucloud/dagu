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
import type { ApiStep, DagEditOp, ValidationIssue } from '../../contracts';
import { parseDagDocLenient, resolveStepNames } from '../../doc';
import { useEditSession, type EditSession } from '../../useEditSession';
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
  /** The step as the server built it, with the base configs of the DAG. */
  serverStep?: ApiStep;
}

/**
 * Renders the section Where it runs of a step of text as the editor does:
 * each edit goes through an edit session, and the step is parsed back
 * from the text.
 */
function setup(text: string, options: Options = {}) {
  const doc = { text, session: null as EditSession | null };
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
        schema={realSchema!}
        readOnly={options.readOnly ?? false}
        onEdit={onEdit}
        fieldIssues={options.fieldIssues ?? {}}
        candidates={[]}
        serverStep={options.serverStep}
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
const excluded = () =>
  screen.getByRole<HTMLSelectElement>('combobox', {
    name: 'Excluded folders',
  });
const labels = (select: HTMLSelectElement) =>
  Array.from(select.options).map((item) => item.textContent);

/** A DAG of one step, build, with lines below its name, after top lines. */
const dagOf = (step: string[], top: string[] = []) =>
  [
    ...top,
    'steps:',
    '  - name: build',
    ...step.map((line) => `    ${line}`),
    '',
  ].join('\n');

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
    // The defaults belong to the host that runs the step, which the form
    // does not know.
    expect(screen.getByLabelText('Image')).toHaveAttribute(
      'placeholder',
      'The default of the host that runs the step'
    );

    commit('Image', 'python:3.13');
    choose(network(), 'Only these destinations');
    // The document is never wider than the choice: no destination yet.
    expect(text()).toContain(
      '    sandbox:\n      image: python:3.13\n      network: []\n'
    );
    expect(network().value).toBe('list');
    commit('Destinations', 'pypi.org\nfiles.pythonhosted.org');
    fireEvent.click(screen.getByText('More settings'));
    expect(screen.getByLabelText('CPUs')).toHaveAttribute(
      'placeholder',
      'Host default'
    );
    commit('Memory', '8GiB');
    pickName('Use the name dev', 'dev');
    // A named sandbox that exists keeps its size.
    expect(screen.getByLabelText('CPUs')).toHaveAttribute(
      'placeholder',
      'Unchanged'
    );
    expect(
      screen.getByText(
        'An empty size keeps the one that the sandbox has. A new sandbox gets the default of the host that runs the step.'
      )
    ).toBeVisible();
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

    // The row says whose settings a pick takes.
    fireEvent.click(screen.getByRole('button', { name: /^Name/ }));
    expect(screen.getByRole('option', { name: /^dev/ })).toHaveTextContent(
      'Settings of the step setup'
    );
    fireEvent.click(screen.getByRole('option', { name: /^dev/ }));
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

  // The short form takes a literal name only.
  it('writes a name with a reference as an object', () => {
    const { text } = setup(
      [
        'steps:',
        '  - name: setup',
        '    run: npm ci',
        '    sandbox: { name: "dev-${ENV}" }',
        '  - name: test',
        '    run: npm test',
        '    sandbox: true',
        '',
      ].join('\n'),
      { step: 'test' }
    );

    pickName(/dev-\$\{ENV\}/, 'dev-${ENV}');
    expect(text()).toContain('    sandbox:\n      name: dev-${ENV}\n');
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
      ].join('\n'),
      { serverStep: { name: 'build', dagSandboxDefault: true } }
    );

    expect(
      Array.from(whereItRuns().options).map((item) => item.textContent)
    ).toEqual([
      "In the workflow's sandbox (work)",
      'In a sandbox that the step describes',
      'On the host',
    ]);
    expect(whereItRuns().value).toBe('absent');

    choose(whereItRuns(), 'On the host');
    expect(text()).toContain('    run: make\n    sandbox: false\n');
    choose(whereItRuns(), "In the workflow's sandbox (work)");
    expect(text()).not.toContain('sandbox: false');
  });

  // A base config can run the step on another host, which only the server
  // reads.
  it('names the sandbox of the DAG only once the server built the step', () => {
    setup(dagOf(['run: make'], ['sandbox: { name: work }']));

    expect(labels(whereItRuns())).toEqual([
      'As the workflow decides',
      'In a sandbox that the step describes',
      'On the host',
    ]);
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
      screen.getByText(
        'Only run, harness.run, and agent.run steps can run in a sandbox.'
      )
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

  // The forms of a command and of an agent step that the server sandboxes.
  it.each([
    [
      'a harness.run step',
      ['action: harness.run', 'with: { provider: claude, prompt: hi }'],
    ],
    [
      'an agent.run step',
      ['action: agent.run', 'with: { provider: codex, prompt: hi }'],
    ],
    ['an exec step', ['action: exec', 'with: { command: ls }']],
    [
      'a legacy harness step',
      ['type: harness', 'with: { provider: claude }', 'command: hi'],
    ],
    ['a legacy command step', ['type: command', 'command: make']],
  ])('offers a sandbox to %s', (_, step) => {
    const { text } = setup(dagOf([...step, 'sandbox: true']));

    expect(labels(whereItRuns())).toEqual(['On the host', 'In a sandbox']);
    expect(whereItRuns().value).toBe('own');
    choose(whereItRuns(), 'On the host');
    expect(text()).toBe(dagOf(step));
  });

  // Under a sandbox of the DAG, none of these says that it runs there. The
  // last rows take their host from a base config, as the server built them.
  it.each<[string, string[], string[], string, ApiStep?]>([
    [
      'redis.hset',
      ['action: redis.hset'],
      [],
      'Only run, harness.run, and agent.run steps can run in a sandbox.',
    ],
    [
      'a remote action',
      ['action: checkout@v1'],
      [],
      'Only run, harness.run, and agent.run steps can run in a sandbox.',
    ],
    [
      'a legacy http step',
      ['type: http', 'command: GET https://example.com'],
      [],
      'Only run, harness.run, and agent.run steps can run in a sandbox.',
    ],
    [
      'a step with nodes',
      ['run: make', 'nodes: web'],
      [],
      'A step with nodes runs on other hosts, so it cannot run in a sandbox.',
    ],
    [
      'a run step of a DAG with ssh',
      ['run: make'],
      ['ssh: { user: deploy, host: web1 }'],
      "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.",
    ],
    [
      'a run step of a DAG with redis',
      ['run: GET key'],
      ['redis: { host: cache }'],
      "The workflow's redis makes this command a Redis command, so it cannot run in a sandbox.",
    ],
    [
      'a run step of a DAG bound to a node',
      ['run: make'],
      ['node: required'],
      'This command runs on the node that the run is bound to, so it cannot run in a sandbox.',
    ],
    [
      'a harness.run step of a remote agent',
      ['action: harness.run', 'with: { provider: remote, prompt: hi }'],
      [
        'harnesses:',
        '  remote: { protocol: acp, transport: websocket, url: wss://agent.example.com, cwd: /work }',
      ],
      'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.',
    ],
    [
      'an agent.run step of a remote agent',
      ['action: agent.run', 'with: { provider: remote, prompt: hi }'],
      [
        'harnesses:',
        '  remote: { protocol: acp, transport: websocket, url: wss://agent.example.com, cwd: /work }',
      ],
      'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.',
    ],
    [
      'a harness.run step whose DAG names a remote agent as fallback',
      ['action: harness.run', 'with: { prompt: hi }'],
      [
        'harness: { provider: claude, fallback: [{ provider: remote }] }',
        'harnesses:',
        '  remote: { protocol: acp, transport: websocket, url: wss://agent.example.com, cwd: /work }',
      ],
      'Its provider or a fallback entry is a remote agent, which runs on another host, so it cannot run in a sandbox.',
    ],
    [
      'a run step under the ssh of a base config',
      ['run: make'],
      [],
      "The workflow's ssh runs this command on another host, so it cannot run in a sandbox.",
      {
        name: 'build',
        executorConfig: { type: 'ssh' },
        dagSandboxDefault: false,
      },
    ],
    [
      'a run step under the container of a base config',
      ['run: make'],
      [],
      'The steps of a workflow with a container cannot run in a sandbox.',
      {
        name: 'build',
        executorConfig: { type: 'container' },
        dagSandboxDefault: false,
      },
    ],
    [
      'a harness.run step of a remote agent of a base config',
      ['action: harness.run', 'with: { provider: remote, prompt: hi }'],
      [],
      'A base config of the workflow runs this step on another host, so it cannot run in a sandbox.',
      {
        name: 'build',
        executorConfig: { type: 'harness' },
        dagSandboxDefault: false,
      },
    ],
  ])('refuses %s as the server does', (_, step, top, reason, serverStep) => {
    setup(dagOf(step, ['sandbox: { name: work }', ...top]), { serverStep });

    expect(screen.getByText(reason)).toBeVisible();
    expect(
      screen.queryByRole('combobox', { name: 'Where it runs' })
    ).toBeNull();
  });

  // The harness block of the DAG gives an agent.run step no provider and no
  // fallback.
  it('offers the sandbox of the DAG to agent.run under a remote fallback of the DAG', () => {
    setup(
      dagOf(
        ['action: agent.run', 'with: { provider: codex, prompt: hi }'],
        [
          'sandbox: { name: work }',
          'harness: { provider: claude, fallback: [{ provider: remote }] }',
          'harnesses:',
          '  remote: { protocol: acp, transport: websocket, url: wss://agent.example.com, cwd: /work }',
        ]
      ),
      { serverStep: { name: 'build', dagSandboxDefault: true } }
    );

    expect(labels(whereItRuns())[0]).toBe("In the workflow's sandbox (work)");
  });

  // A transport of the DAG takes no step that names its type.
  it('offers a sandbox to a typed command of a DAG with ssh', () => {
    setup(dagOf(['type: command', 'command: make'], ['ssh: { host: web1 }']));

    expect(labels(whereItRuns())).toEqual(['On the host', 'In a sandbox']);
  });

  it('leaves where a custom action runs to the action', () => {
    const { text } = setup(
      dagOf(
        ['action: deploy.site', 'sandbox: false'],
        [
          'sandbox: true',
          'actions:',
          '  deploy.site:',
          '    input_schema: { type: object }',
          '    template: { run: make deploy }',
        ]
      )
    );

    expect(labels(whereItRuns())).toEqual([
      'As its action decides',
      'In a sandbox',
      'Without a sandbox',
    ]);
    expect(whereItRuns().value).toBe('false');
    choose(whereItRuns(), 'In a sandbox');
    expect(text()).toContain('    action: deploy.site\n    sandbox: true\n');
  });

  it('reads a sandbox that a merge key gives, and edits it in YAML only', () => {
    const text = [
      'sandbox: { name: work }',
      'steps:',
      '  - &base',
      '    name: lint',
      '    run: make lint',
      '    sandbox: { name: dev, network: [] }',
      '  - <<: *base',
      '    name: build',
      '',
    ].join('\n');
    setup(text, { step: 'build' });

    expect(
      screen.getByText(
        'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.'
      )
    ).toBeVisible();
    expect(whereItRuns().value).toBe('own');
    expect(whereItRuns()).toBeDisabled();
    expect(screen.getByRole('button', { name: /^Name/ })).toHaveTextContent(
      'dev'
    );
    expect(network().value).toBe('empty');
    expect(network()).toBeDisabled();
  });

  it.each(['deploy', 'check'])(
    'reads the false that %s takes from other YAML',
    (step) => {
      setup(
        [
          'sandbox: { name: work }',
          'steps:',
          '  - &host',
          '    name: test',
          '    run: make test',
          '    sandbox: &off false',
          '  - <<: *host',
          '    name: deploy',
          '    run: make deploy',
          '  - name: check',
          '    run: make check',
          '    sandbox: *off',
          '',
        ].join('\n'),
        { step }
      );

      expect(whereItRuns().value).toBe('false');
      expect(whereItRuns()).toBeDisabled();
    }
  );

  it('keeps the comment of each destination with it', () => {
    const lines = (...entries: string[]) =>
      dagOf([
        'run: make',
        'sandbox:',
        '  network:',
        ...entries.map((entry) => `    - ${entry}`),
      ]);
    const { text } = setup(
      lines('registry.npmjs.org # npm', 'github.com # git')
    );

    commit('Destinations', 'registry.npmjs.org\ngithub.com\npypi.org');
    expect(text()).toBe(
      lines('registry.npmjs.org # npm', 'github.com # git', 'pypi.org')
    );
    // The first entry goes with its comment; the others keep theirs.
    commit('Destinations', 'github.com\npypi.org\nfiles.pythonhosted.org');
    expect(text()).toBe(
      lines('github.com # git', 'pypi.org', 'files.pythonhosted.org')
    );
    commit('Destinations', 'pypi.org');
    expect(text()).toBe(lines('pypi.org'));
  });

  it('shows and writes a sandbox that excludes no folder', () => {
    const { text } = setup(dagOf(['run: make', 'sandbox:', '  exclude: []']));

    expect(excluded().value).toBe('empty');
    expect(
      screen.getByText(
        'The sandbox shares every folder of the working directory with the host.'
      )
    ).toBeVisible();

    choose(
      excluded(),
      'The default of the host (macOS: node_modules, .venv; Linux: none)'
    );
    expect(text()).toBe(dagOf(['run: make', 'sandbox: true']));
    choose(excluded(), 'These folders');
    expect(text()).toBe(
      dagOf([
        'run: make',
        'sandbox:',
        '  exclude:',
        '    - node_modules',
        '    - .venv',
      ])
    );
    // A list without entries leaves the default.
    commit('Folders', '');
    expect(text()).toBe(dagOf(['run: make', 'sandbox: true']));
    choose(excluded(), 'None');
    expect(text()).toBe(dagOf(['run: make', 'sandbox:', '  exclude: []']));
  });

  // The sandbox runs each distinct text of setup once, so the form writes it
  // as it is typed, and a text of white space only removes the key.
  it('writes a setup as it is typed, and removes a blank one', () => {
    const { text } = setup(dagOf(['run: make', 'sandbox: true']));
    expect(screen.getByLabelText('Setup script')).toHaveAttribute(
      'placeholder',
      'apt-get update\napt-get install -y ripgrep'
    );

    commit('Setup script', 'apt-get update\napt-get install -y ripgrep\n');
    expect(text()).toBe(
      dagOf([
        'run: make',
        'sandbox:',
        '  setup: |',
        '    apt-get update',
        '    apt-get install -y ripgrep',
      ])
    );
    commit('Setup script', ' \n');
    expect(text()).toBe(dagOf(['run: make', 'sandbox: true']));
  });

  it('reads the sandboxes of the server for a step that names its own', () => {
    setup(dagOf(['run: make', 'sandbox: { name: cache }']));

    expect(sandboxesApi.reads).toContainEqual({
      params: { query: { remoteNode: 'local' } },
    });
    expect(screen.getByLabelText('Image')).toHaveAttribute(
      'placeholder',
      'python:3.13'
    );
  });

  it('reads a foreach body that holds its own step', () => {
    setup(
      [
        'steps:',
        '  - &loop',
        '    name: build',
        '    foreach:',
        '      items: [1]',
        '      steps: [*loop]',
        '',
      ].join('\n')
    );

    expect(
      screen.getByText(
        'Only run, harness.run, and agent.run steps can run in a sandbox.'
      )
    ).toBeVisible();
  });
});
