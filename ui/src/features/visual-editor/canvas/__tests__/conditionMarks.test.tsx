// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ConditionMarks } from '../nodes/ConditionMarks';

describe('ConditionMarks', () => {
  it('marks the preconditions and the continue_on of a step, with their text as the tooltip', () => {
    render(
      <ConditionMarks
        node={{
          preconditions: ['test -f ready'],
          continueOn: { failure: true, markSuccess: true },
        }}
      />
    );
    expect(screen.getByTestId('ve-node-preconditions')).toHaveAttribute(
      'title',
      'Runs only if:\n• test -f ready'
    );
    expect(screen.getByTestId('ve-node-continue-on')).toHaveAttribute(
      'title',
      'continues on failure\nThe run goes on with the steps after this one.\nThe step then counts as a success.'
    );
  });

  it('marks the fail_on of a step, with its causes as the tooltip', () => {
    render(
      <ConditionMarks node={{ failOn: { success: true, output: true } }} />
    );
    expect(screen.getByTestId('ve-node-fail-on')).toHaveAttribute(
      'title',
      'fails when its command succeeds · fails on matching output\nThe step then fails as if its command had failed.'
    );
  });

  it('marks the wait_for of a step, with its conditions and its limit as the tooltip', () => {
    const { rerender } = render(
      <ConditionMarks
        node={{
          waitFor: {
            conditions: ['internet', 'tcp://db:5432'],
            timeoutSec: 60,
            onTimeout: 'skip',
          },
        }}
      />
    );
    expect(screen.getByTestId('ve-node-wait-for')).toHaveAttribute(
      'title',
      'Before each attempt, waits for:\n• Internet\n• tcp://db:5432\nGives up after 1m, then the step is skipped.'
    );
    rerender(
      <ConditionMarks
        node={{
          waitFor: {
            conditions: ['internet'],
            timeoutSec: 0,
            onTimeout: 'fail',
          },
        }}
      />
    );
    expect(screen.getByTestId('ve-node-wait-for')).toHaveAttribute(
      'title',
      'Before each attempt, waits for:\n• Internet\nWaits without a limit.'
    );
  });

  it('shows nothing for a step that has none of the keys', () => {
    const { container } = render(<ConditionMarks node={{}} />);
    expect(container).toBeEmptyDOMElement();
  });
});
