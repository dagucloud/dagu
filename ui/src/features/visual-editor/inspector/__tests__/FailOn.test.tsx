// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { FailOn } from '../sections/flow/FailOn';
import { runStep } from './fixtures';
import { fieldOp, renderPart } from './flowHarness';

const LABEL = 'Fail when the command succeeds';

describe('FailOn', () => {
  it('writes exit code 0 on a step without fail_on', () => {
    const { onEdit } = renderPart(FailOn, runStep);
    const toggle = screen.getByRole('switch', { name: LABEL });
    expect(toggle).toHaveAttribute('aria-checked', 'false');
    fireEvent.click(toggle);
    expect(onEdit).toHaveBeenCalledWith(fieldOp(['fail_on', 'exit_code'], 0));
  });

  it('removes only the exit code, keeping the output patterns', () => {
    const { onEdit } = renderPart(FailOn, {
      ...runStep,
      value: { fail_on: { exit_code: [0], output: 'FATAL' } },
    });
    const toggle = screen.getByRole('switch', { name: LABEL });
    expect(toggle).toHaveAttribute('aria-checked', 'true');
    fireEvent.click(toggle);
    expect(onEdit).toHaveBeenCalledWith(
      fieldOp(['fail_on', 'exit_code'], undefined)
    );
  });

  it('replaces a value that is not a map', () => {
    const { onEdit } = renderPart(FailOn, {
      ...runStep,
      value: { fail_on: 'failed' },
    });
    fireEvent.click(screen.getByRole('switch', { name: LABEL }));
    expect(onEdit).toHaveBeenCalledWith(fieldOp(['fail_on'], { exit_code: 0 }));
  });

  it('is disabled when read-only', () => {
    renderPart(FailOn, runStep, { readOnly: true });
    expect(screen.getByRole('switch', { name: LABEL })).toBeDisabled();
  });
});
