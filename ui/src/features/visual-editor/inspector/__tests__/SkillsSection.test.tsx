// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { useCallback, useMemo, useState } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { SkillIssueSeverity } from '@/api/v1/schema';
import type { DagEditOp } from '../../contracts';
import { parseDagDocLenient, resolveStepNames } from '../../doc';
import { catalogSample } from '../../testing/fixtures';
import { useEditSession } from '../../useEditSession';
import { StepInspector } from '../StepInspector';
import { realSchema } from './realSchema';

type SkillSummary = components['schemas']['SkillSummary'];

vi.mock(
  '@monaco-editor/react',
  async () => (await import('./monacoMock')).monacoModule
);
vi.mock('../monacoSetup', () => ({ monacoTheme: () => 'light' }));
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: true }),
}));

/** The answer of `GET /skills`; the other reads of the form stay unread. */
const skillsRead = vi.hoisted(() => ({
  current: {} as { data?: unknown; error?: unknown },
}));
vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: (path: string) => ({
    ...(path === '/skills' ? skillsRead.current : {}),
    mutate: vi.fn(),
  }),
}));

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

function listed(skills: SkillSummary[], truncated = false): void {
  skillsRead.current = { data: { skills, truncated } };
}

/** The YAML of a DAG whose one step is a chat step with the `with` lines. */
function chat(...withLines: string[]): string {
  return [
    'steps:',
    '  - name: s',
    '    action: chat.completion',
    '    with:',
    '      prompt: hi',
    ...withLines.map((line) => `      ${line}`),
    '',
  ].join('\n');
}

/**
 * Renders the form of the first step of text as the editor does: each edit
 * goes through an edit session, and the step is parsed back from the text.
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
  render(<Editor />, { wrapper: MemoryRouter });
  return { text: () => doc.text };
}

const skills = () =>
  document.querySelector<HTMLElement>('[data-field-path="with.skills"]')!;
const entry = (index: number) =>
  document.querySelector<HTMLElement>(
    `[data-field-path="with.skills[${index}]"]`
  )!;

function openPicker() {
  fireEvent.click(
    within(skills()).getByRole('button', { name: 'Add a skill' })
  );
}

beforeEach(() => {
  skillsRead.current = {};
});

describe.skipIf(!realSchema)('Skills section', () => {
  // A pick appends the name and keeps the comments of the other names.
  it('adds a picked skill', () => {
    listed([skill('refund-policy'), skill('tone')]);
    const { text } = setup(chat('skills:', '  - tone # voice'));

    expect(entry(0)).toHaveTextContent('About tone');
    openPicker();
    // A named skill is not offered again.
    expect(screen.queryByRole('option', { name: /^tone/ })).toBeNull();
    fireEvent.click(screen.getByRole('option', { name: /^refund-policy/ }));

    expect(text()).toBe(
      chat('skills:', '  - tone # voice', '  - refund-policy')
    );
  });

  it('creates the list with the first pick', () => {
    listed([skill('tone')]);
    const { text } = setup(chat());

    openPicker();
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
    listed([broken, skill('tone')]);
    const { text } = setup(chat('skills:', '  - broken'));

    expect(entry(0)).toHaveTextContent('Refused');
    expect(entry(0)).toHaveTextContent('The name must match the folder.');

    fireEvent.click(within(entry(0)).getByRole('button', { name: /^Remove/ }));
    openPicker();
    const option = screen.getByRole('option', { name: /^broken/ });
    expect(option).toHaveAttribute('aria-disabled', 'true');
    expect(option).toHaveTextContent('The name must match the folder.');
    fireEvent.click(option);
    expect(text()).toBe(chat());
  });

  it('flags a name that the list lacks', () => {
    listed([skill('tone')]);
    setup(chat('skills:', '  - gone'));

    expect(entry(0)).toHaveTextContent('This project has no skill named gone.');
  });

  // A partial list cannot tell a missing skill, and a skill past it can
  // still be named.
  it('takes a name past a truncated list', () => {
    listed([skill('tone')], true);
    const { text } = setup(chat('skills:', '  - later'));

    expect(entry(0)).not.toHaveTextContent('no skill named');
    expect(skills()).toHaveTextContent('Only the first 1 skills are listed.');
    const field = within(skills()).getByRole('textbox', { name: 'Skill name' });
    fireEvent.change(field, { target: { value: ' beyond ' } });
    fireEvent.keyDown(field, { key: 'Enter' });

    expect(text()).toBe(chat('skills:', '  - later', '  - beyond'));
  });

  it('takes a name as text when the list cannot be read', () => {
    skillsRead.current = { error: new Error('down') };
    const { text } = setup(chat('skills:', '  - tone'));

    expect(skills()).toHaveTextContent("Couldn't load the skills");
    expect(entry(0)).not.toHaveTextContent('no skill named');
    const add = within(skills()).getByRole('button', { name: 'Add' });
    const field = within(skills()).getByRole('textbox', { name: 'Skill name' });
    // A name that the step has is not added again.
    fireEvent.change(field, { target: { value: 'tone' } });
    expect(add).toBeDisabled();
    fireEvent.change(field, { target: { value: 'refund-policy' } });
    fireEvent.click(add);

    expect(text()).toBe(chat('skills:', '  - tone', '  - refund-policy'));
  });

  it('leaves skills that share YAML nodes to the YAML editor', () => {
    listed([skill('tone')]);
    setup(chat('skills: &shared', '  - tone'));

    expect(skills()).toHaveTextContent(
      'These skills share YAML through an anchor or alias. Edit them in YAML.'
    );
    expect(within(skills()).queryAllByRole('button')).toEqual([]);
  });
});
