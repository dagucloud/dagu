// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { SkillIssueSeverity } from '@/api/v1/schema';
import { WithNamespacesOn } from '@/test/namespaces';
import type { DagEditOp } from '../../contracts';
import { parseDagDocLenient, resolveStepNames } from '../../doc';
import { catalogSample } from '../../testing/fixtures';
import { useEditSession } from '../../useEditSession';
import { StepInspector } from '../StepInspector';
import { realSchema } from './realSchema';

type SkillSummary = components['schemas']['SkillSummary'];

// The built-in CLIs are those of the test fixture.
vi.mock('@/hooks/useCliProviders', async () => {
  const { CLI_PROVIDERS } = await import('@/test/cliProviders');
  return { useCliProviders: () => CLI_PROVIDERS };
});
vi.mock(
  '@monaco-editor/react',
  async () => (await import('./monacoMock')).monacoModule
);
vi.mock('../monacoSetup', () => ({ monacoTheme: () => 'light' }));
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

/**
 * The reads of the form, below the namespace scoping of `useQuery`. A mount
 * that SWR would read on records the request and reports its outcome,
 * `reads.skills`, which every render of `/skills` shows as the cache.
 * The other reads stay unread.
 */
const reads = vi.hoisted(() => ({
  skills: {} as { data?: unknown; error?: unknown },
  requests: [] as unknown[],
}));
vi.mock('swr-openapi', async () => {
  const { useEffect } = await import('react');
  const mutate = async () => undefined;
  const unread = () => ({ data: undefined, error: undefined, mutate });
  type Config = {
    revalidateOnMount?: boolean;
    onSuccess?: () => void;
    onError?: () => void;
  };
  function useFakeQuery(path: string, init: unknown, config?: Config) {
    const reading = path === '/skills' && init !== null;
    const key = JSON.stringify(init);
    useEffect(() => {
      if (!reading || config?.revalidateOnMount === false) return;
      reads.requests.push(init);
      if (reads.skills.error) config?.onError?.();
      else config?.onSuccess?.();
      // SWR reads on a mount and on a change of key only.
    }, [reading, key]);
    return reading ? { ...unread(), ...reads.skills } : unread();
  }
  return {
    createQueryHook: () => useFakeQuery,
    createImmutableHook: () => unread,
    createInfiniteHook: () => unread,
  };
});

/** Moves the clock of the tests, which the reuse of a read follows. */
const clock = vi.hoisted(() => ({ skew: 0 }));

function skill(name: string, extra: Partial<SkillSummary> = {}): SkillSummary {
  return {
    name,
    description: `About ${name}`,
    hash: `hash-${name}`,
    valid: true,
    errors: [],
    warnings: [],
    fileCount: 1,
    totalBytes: 100,
    bodyLines: 3,
    bodyTokens: 10,
    ...extra,
  };
}

const broken = skill('broken', {
  valid: false,
  errors: [
    {
      severity: SkillIssueSeverity.error,
      rule: 'name-folder',
      message: 'The name must match the folder.',
    },
  ],
});

function listed(skills: SkillSummary[], truncated = false): void {
  reads.skills = { data: { skills, truncated } };
}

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

const chat = (...lines: string[]) =>
  dagText('chat.completion', 'prompt: hi', ...lines);
const agent = (...lines: string[]) =>
  dagText('agent.run', 'provider: tooled', 'prompt: hi', ...lines);

/**
 * Renders the form of the first step of text as the editor does, in the
 * namespace payments: each edit goes through an edit session, and the step
 * is parsed back from the text.
 */
function setup(text: string, readOnly = false) {
  const doc = { text };
  function Editor() {
    const [shown, setShown] = useState(text);
    doc.text = shown;
    const model = useMemo(() => parseDagDocLenient(shown), [shown]);
    const names = useMemo(() => resolveStepNames(model), [model]);
    const session = useEditSession({ text: shown, setText: setShown, names });
    const onEdit = useCallback((op: DagEditOp) => session.apply(op), [session]);
    return (
      <StepInspector
        model={model}
        step="steps[0]"
        schema={realSchema!}
        catalog={catalogSample}
        customActions={[]}
        candidates={[]}
        issues={[]}
        readOnly={readOnly}
        onEdit={onEdit}
        onClose={vi.fn()}
        embedded
      />
    );
  }
  // A new element each time, so that a rerender renders the form again.
  const tree = () => (
    <MemoryRouter>
      <WithNamespacesOn>
        <Editor />
      </WithNamespacesOn>
    </MemoryRouter>
  );
  const view = render(tree());
  return {
    text: () => doc.text,
    unmount: view.unmount,
    rerender: () => view.rerender(tree()),
  };
}

const skills = () =>
  document.querySelector<HTMLElement>('[data-field-path="with.skills"]')!;
const entry = (index: number) =>
  document.querySelector<HTMLElement>(
    `[data-field-path="with.skills[${index}]"]`
  )!;
const nameField = () =>
  within(skills()).getByRole('textbox', { name: 'Skill name' });
const addButton = () =>
  within(skills()).queryByRole('button', { name: 'Add a skill' });

beforeEach(() => {
  reads.skills = {};
  reads.requests = [];
  // Each test starts past the reuse of the reads of the last one.
  clock.skew += 120_000;
  const now = Date.now.bind(Date);
  vi.spyOn(Date, 'now').mockImplementation(() => now() + clock.skew);
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe.skipIf(!realSchema)('Skills section', () => {
  it('opens the namespace skills in a new tab without leaving the draft', () => {
    setup(agent());
    const link = within(skills()).getByRole('link', { name: 'Manage skills' });
    expect(link).toHaveAttribute('href', '/skills?namespace=payments');
    expect(link).toHaveAttribute('target', '_blank');
    expect(reads.requests).toHaveLength(0);
  });

  // A pick appends the name and keeps the comments of the other names.
  it('adds a picked skill', () => {
    listed([skill('refund-policy'), skill('tone')]);
    const { text } = setup(chat('skills:', '  - tone # voice'));

    expect(entry(0)).toHaveTextContent('About tone');
    // The canvas focuses the first control of the section: Add.
    expect(within(skills()).getAllByRole('button')[0]).toBe(addButton());
    fireEvent.click(addButton()!);
    // A named skill is not offered again.
    expect(screen.queryByRole('option', { name: /^tone/ })).toBeNull();
    fireEvent.click(screen.getByRole('option', { name: /^refund-policy/ }));

    expect(text()).toBe(
      chat('skills:', '  - tone # voice', '  - refund-policy')
    );
  });

  it('reads the skills of the namespace for an agent step', () => {
    listed([skill('tone')]);
    setup(agent('skills: [tone]'));

    expect(entry(0)).toHaveTextContent('About tone');
    expect(reads.requests[reads.requests.length - 1]).toEqual({
      params: { query: { remoteNode: 'local', namespace: 'payments' } },
    });
  });

  // A step with no skill reads the list only when Add asks for it, and
  // the picker then opens.
  it('creates the list with the first pick', () => {
    listed([skill('tone')]);
    const { text } = setup(chat());

    expect(reads.requests).toEqual([]);
    fireEvent.click(addButton()!);
    expect(reads.requests).not.toEqual([]);
    fireEvent.click(screen.getByRole('option', { name: /^tone/ }));

    expect(text()).toBe(chat('skills:', '  - tone'));
  });

  it('removes a skill, and the key with the last one', () => {
    listed([skill('refund-policy'), skill('tone')]);
    const { text } = setup(
      chat('skills:', '  - refund-policy', '  - tone # voice', 'top_p: 0.5')
    );

    fireEvent.click(
      within(entry(0)).getByRole('button', { name: 'Remove refund-policy' })
    );
    expect(text()).toBe(chat('skills:', '  - tone # voice', 'top_p: 0.5'));

    fireEvent.click(
      within(entry(0)).getByRole('button', { name: 'Remove tone' })
    );
    expect(text()).toBe(chat('top_p: 0.5'));
  });

  it('shows a skill with an error as unusable, with the reason', () => {
    listed([broken, skill('tone')]);
    const { text } = setup(chat('skills:', '  - broken'));

    expect(entry(0)).toHaveTextContent('Refused');
    expect(entry(0)).toHaveTextContent('The name must match the folder.');

    fireEvent.click(within(entry(0)).getByRole('button', { name: /^Remove/ }));
    fireEvent.click(addButton()!);
    const option = screen.getByRole('option', { name: /^broken/ });
    expect(option).toHaveAttribute('aria-disabled', 'true');
    expect(option).toHaveTextContent('The name must match the folder.');
    fireEvent.click(option);
    expect(text()).toBe(chat());
  });

  it('flags a name that the list lacks', () => {
    listed([skill('tone')]);
    setup(chat('skills:', '  - gone'));

    expect(entry(0)).toHaveTextContent(
      'This namespace has no skill named gone.'
    );
  });

  // A partial list cannot tell a missing skill, and a skill past it can
  // still be named, but not a skill that the list marks as refused.
  it('takes a name past a truncated list', () => {
    listed([broken, skill('tone')], true);
    const { text } = setup(chat('skills:', '  - later'));

    expect(entry(0)).not.toHaveTextContent('no skill named');
    expect(skills()).toHaveTextContent('Only the first 2 skills are listed.');
    const add = within(skills()).getByRole('button', { name: 'Add' });
    fireEvent.change(nameField(), { target: { value: 'broken' } });
    expect(add).toBeDisabled();
    expect(skills()).toHaveTextContent('The name must match the folder.');

    fireEvent.change(nameField(), { target: { value: ' beyond ' } });
    fireEvent.keyDown(nameField(), { key: 'Enter' });
    expect(text()).toBe(chat('skills:', '  - later', '  - beyond'));
  });

  it('takes a name as text when the list cannot be read', () => {
    reads.skills = { error: new Error('down') };
    const { text } = setup(chat('skills:', '  - tone'));

    expect(skills()).toHaveTextContent("Couldn't load the skills");
    const add = within(skills()).getByRole('button', { name: 'Add' });
    // A name that the step has is not added again, and a name follows the
    // name rule of Spec 096.
    fireEvent.change(nameField(), { target: { value: 'tone' } });
    expect(add).toBeDisabled();
    fireEvent.change(nameField(), { target: { value: 'Refund Policy' } });
    expect(add).toBeDisabled();
    expect(skills()).toHaveTextContent(
      'Use lower case letters and digits, joined by single hyphens.'
    );
    fireEvent.change(nameField(), { target: { value: 'refund-policy' } });
    fireEvent.click(add);

    expect(text()).toBe(chat('skills:', '  - tone', '  - refund-policy'));
  });

  // After a good list, a failed read of it again shows the failure, not
  // the old list.
  it('shows a failed refresh over a cached list', () => {
    reads.skills = {
      data: { skills: [skill('tone')], truncated: false },
      error: new Error('down'),
    };
    setup(agent('skills: [new-one]'));

    expect(skills()).toHaveTextContent("Couldn't load the skills");
    expect(entry(0)).not.toHaveTextContent('no skill named');
    expect(nameField()).toBeVisible();
    fireEvent.click(addButton()!);
    const list = screen.getByRole('listbox', { name: 'Skills' });
    expect(within(list).queryAllByRole('option')).toEqual([]);
  });

  // The editor reads the list at most once a minute for a namespace and
  // node, also after a failed read.
  it('reuses a read of the last minute', () => {
    reads.skills = { error: new Error('down') };
    const first = setup(chat('skills: [tone]'));
    expect(reads.requests).toHaveLength(1);
    first.unmount();

    listed([skill('tone')]);
    const second = setup(chat('skills: [tone]'));
    expect(reads.requests).toHaveLength(1);
    second.unmount();

    clock.skew += 61_000;
    setup(chat('skills: [tone]'));
    expect(reads.requests).toHaveLength(2);
  });

  // The inspector focuses the first control of the section, also while
  // the list loads, and the focus stays there when the list arrives.
  it('keeps the focus on Add while the list loads', () => {
    const view = setup(chat('skills: [tone]'));
    const first = skills().querySelector<HTMLElement>(
      'button:not([disabled]), input:not([disabled])'
    );
    expect(first).toBe(addButton());
    first!.focus();

    reads.skills = { error: new Error('down') };
    view.rerender();
    expect(document.activeElement).toBe(addButton());
    expect(nameField()).toBeVisible();

    listed([skill('refund-policy'), skill('tone')]);
    view.rerender();
    expect(document.activeElement).toBe(addButton());
    fireEvent.click(addButton()!);
    expect(
      screen.getByRole('option', { name: /^refund-policy/ })
    ).toBeVisible();
  });

  it('stops adding at the limit of a step', () => {
    listed([skill('tone')]);
    const twenty = Array.from({ length: 20 }, (_, i) => `  - s${i}`);
    setup(chat('skills:', ...twenty));

    expect(skills()).toHaveTextContent('A step can use at most 20 skills.');
    expect(addButton()).toBeNull();
  });

  it('reads nothing for a read-only form', () => {
    setup(chat('skills: [tone]'), true);

    expect(entry(0)).toHaveTextContent('tone');
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
    expect(reads.requests).toEqual([]);
  });

  it('leaves skills that share YAML nodes to the YAML editor', () => {
    setup(chat('skills: &shared', '  - tone'));

    expect(skills()).toHaveTextContent(
      'These skills share YAML through an anchor or alias. Edit them in YAML.'
    );
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
    expect(reads.requests).toEqual([]);
  });

  // Removing the step's own list would bring back the merged one.
  it('leaves skills that a merge key also gives to the YAML editor', () => {
    setup(
      [
        'x-defaults: &defaults',
        '  skills: [other]',
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        '    with:',
        '      <<: *defaults',
        '      prompt: hi',
        '      skills: [tone]',
        '',
      ].join('\n')
    );

    expect(skills()).toHaveTextContent(
      'These skills share YAML through an anchor or alias. Edit them in YAML.'
    );
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
  });

  it.each(['with: []', 'with: foo'])('leaves %s to the YAML editor', (line) => {
    setup(
      [
        'steps:',
        '  - name: s',
        '    action: chat.completion',
        `    ${line}`,
        '',
      ].join('\n')
    );

    expect(skills()).toHaveTextContent('Edit this in YAML');
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
    expect(reads.requests).toEqual([]);
  });

  it('leaves an explicit null to the YAML editor', () => {
    setup(chat('skills: null'));

    expect(skills()).toHaveTextContent('Edit this in YAML');
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
    expect(reads.requests).toEqual([]);
  });
});
