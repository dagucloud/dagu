// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useState } from 'react';
import { describe, expect, it } from 'vitest';
import {
  ValidationIssueSeverity,
  ValidationIssueSource,
} from '@/api/v1/schema';
import { type Config, ConfigContext } from '@/contexts/ConfigContext';
import type { ValidationIssue } from '../../contracts';
import { applyEdit, parseDagDoc } from '../../doc';
import { WaitFor } from '../sections/flow/WaitFor';

/** The form of the first step, or of the first handler, over a real document. */
function Editor({
  initial,
  issues = {},
}: {
  initial: string;
  issues?: Record<string, ValidationIssue[]>;
}) {
  const [text, setText] = useState(initial);
  const model = parseDagDoc(text);
  return (
    <ConfigContext.Provider value={{ tz: 'UTC' } as Config}>
      <WaitFor
        step={model.handlers[0] ?? model.steps[0]!}
        readOnly={false}
        onEdit={(op) => {
          const result = applyEdit(text, op);
          if (!result.ok) throw new Error(result.message);
          setText(result.text);
        }}
        fieldIssues={issues}
        candidates={[]}
        docText={text}
        waitDefaults={model.waitDefaults}
      />
      <pre data-testid="yaml">{text}</pre>
    </ConfigContext.Provider>
  );
}

const show = (yaml: string) => render(<Editor initial={yaml} />);
const yaml = () => screen.getByTestId('yaml').textContent;
const click = (name: string) =>
  fireEvent.click(screen.getByRole('button', { name }));
const type = (label: string, value: string) => {
  const input = screen.getByLabelText(label);
  fireEvent.change(input, { target: { value } });
  fireEvent.blur(input);
};

const STEP = `steps:
  - id: upload
    run: ./upload.sh
`;

describe('WaitFor', () => {
  it('writes one condition as a text and several as a list', () => {
    show(STEP);
    click('Internet');
    expect(yaml()).toBe(`${STEP}    wait_for: internet\n`);
    expect(screen.queryByRole('button', { name: 'Internet' })).toBeNull();

    click('Service');
    expect(screen.getByLabelText('Service')).toHaveFocus();
    type('Service', 'tcp://db:5432');
    click('File or folder');
    type('File or folder', '/Volumes/nas/reports');
    expect(parseDagDoc(yaml()!).steps[0]!.value.wait_for).toEqual([
      'internet',
      'tcp://db:5432',
      '/Volumes/nas/reports',
    ]);
  });

  it('keeps a text that names no condition out of the YAML', () => {
    show(STEP);
    click('Service');
    type('Service', 'api.github.com');
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Enter an address that starts with https://, http://, or tcp://.'
    );
    expect(yaml()).toBe(STEP);
    // A reference decides the kind of the condition when the step runs.
    type('Service', '${params.API}');
    expect(yaml()).toBe(`${STEP}    wait_for: \${params.API}\n`);
  });

  it.each([
    ['a single text', 'tcp://db', 'wait_for'],
    ['an entry of a list', '[tcp://db]', 'wait_for[0]'],
  ])(
    'shows the error of the server about %s at its field',
    (_, value, path) => {
      const issue = {
        severity: ValidationIssueSeverity.error,
        source: ValidationIssueSource.build,
        message: 'needs a port after tcp://',
      };
      render(
        <Editor
          initial={`${STEP}    wait_for: ${value}\n`}
          issues={{ [path]: [issue] }}
        />
      );
      expect(screen.getByRole('alert')).toHaveTextContent(issue.message);
      expect(screen.getByLabelText('Service')).toBeInvalid();
    }
  );

  // The server refuses a limit and an outcome of a step that waits for nothing.
  it('removes the limit and the outcome with the last condition', () => {
    show(`${STEP}    wait_for:
      - internet
      - ./data.csv
    wait_timeout_sec: 60
    on_wait_timeout: skip
`);
    click('Stop waiting for Internet');
    expect(yaml()).toContain('wait_timeout_sec: 60');
    click('Stop waiting for ./data.csv');
    expect(yaml()).toBe(STEP);
  });

  // The server refuses an outcome of a wait without limit.
  it('offers the outcome only with a limit, and removes it with the limit', async () => {
    const user = userEvent.setup();
    show(`${STEP}    wait_for: internet\n`);
    expect(screen.queryByRole('combobox', { name: 'Then' })).toBeNull();

    type('Give up after (seconds)', '60');
    await user.click(screen.getByRole('combobox', { name: 'Then' }));
    await user.click(
      await screen.findByRole('option', { name: 'Skip this step' })
    );
    expect(yaml()).toContain('on_wait_timeout: skip');
    expect(
      screen.getByText('Steps that depend on this one are skipped too.')
    ).toBeVisible();

    type('Give up after (seconds)', '');
    expect(yaml()).toBe(`${STEP}    wait_for: internet\n`);
  });

  // The server refuses the outcome of defaults on a wait without limit, unless
  // a 0 says that no limit is meant.
  it('writes 0 for a removed limit when the defaults set an outcome', () => {
    const text = `defaults:
  on_wait_timeout: skip
${STEP}    wait_for: internet
`;
    show(`${text}    wait_timeout_sec: 60\n`);
    type('Give up after (seconds)', '');
    expect(yaml()).toBe(`${text}    wait_timeout_sec: 0\n`);
  });

  it('shows the wait of the defaults, and turns it off and on again', () => {
    const text = `defaults:
  wait_for: internet
  wait_timeout_sec: 120
${STEP}`;
    show(text);
    expect(screen.getByText('From the DAG defaults: Internet')).toBeVisible();
    expect(screen.getByLabelText('Give up after (seconds)')).toHaveAttribute(
      'placeholder',
      '120'
    );
    click('Don’t wait');
    expect(yaml()).toBe(`${text}    wait_for: none\n`);
    expect(screen.getByText('This step does not wait.')).toBeVisible();
    click('Use the DAG defaults');
    expect(yaml()).toBe(text);
    click('Change');
    expect(yaml()).toBe(`${text}    wait_for: internet\n`);
  });

  describe('on a DAG with a schedule', () => {
    const waiting = `schedule: "*/10 * * * *"
${STEP}    wait_for: internet
`;
    const hint = /the schedule starts no other run while this step waits/;

    it('offers a limit of half the time between two runs', () => {
      show(waiting);
      expect(screen.getByText(hint)).toHaveTextContent('every 10m');
      click('Limit to 5m');
      expect(yaml()).toBe(`${waiting}    wait_timeout_sec: 300\n`);
      expect(screen.queryByText(hint)).toBeNull();
    });

    it.each([
      [
        'a wait without limit that is intended',
        `${waiting}    wait_timeout_sec: 0\n`,
      ],
      ['a DAG with a timeout', `timeout_sec: 900\n${waiting}`],
      [
        'a handler, which waits for an hour at most',
        `${waiting}handler_on:\n  failure:\n    run: ./notify.sh\n    wait_for: internet\n`,
      ],
    ])('says nothing about %s', (_, text) => {
      show(text);
      expect(screen.getByLabelText('Give up after (seconds)')).toBeVisible();
      expect(screen.queryByText(hint)).toBeNull();
    });
  });

  // An edit of a shared field would also change the other step.
  it('leaves fields that an alias gives to the YAML', () => {
    show(`steps:
  - id: a
    run: x
    wait_for: &net internet
  - id: b
    run: y
    wait_for: *net
`);
    expect(screen.getByText('Internet')).toBeVisible();
    expect(screen.getByText('Edit this in YAML')).toBeVisible();
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.getByLabelText('Give up after (seconds)')).toBeDisabled();
  });

  it.each([
    ['a human task', 'action: human.task'],
    ['a call on several nodes', 'call: child\n    <<: *targets'],
  ])('offers no wait on %s, which takes none', (_, fields) => {
    show(`x-targets: &targets
  nodes: [a, b]
defaults:
  wait_for: internet
steps:
  - id: one
    ${fields}
`);
    expect(screen.queryByText('Wait before each attempt')).toBeNull();
  });

  // The server refuses an empty list, which does not turn the defaults off.
  it('lets an empty list take a condition, without calling it no wait', () => {
    show(`${STEP}    wait_for: []\n`);
    expect(screen.queryByText('This step does not wait.')).toBeNull();
    click('Internet');
    expect(parseDagDoc(yaml()!).steps[0]!.value.wait_for).toEqual(['internet']);
  });
});
