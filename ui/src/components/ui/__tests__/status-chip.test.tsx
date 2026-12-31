// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { Status, StatusLabel, WaitKind } from '@/api/v1/schema';
import { StatusChip } from '../status-chip';

describe('StatusChip', () => {
  it('shows API status labels as readable text', () => {
    render(
      <StatusChip status={Status.NotStarted}>
        {StatusLabel.not_started}
      </StatusChip>
    );

    expect(screen.getByText('Not started')).toBeVisible();
    expect(screen.queryByText('not_started')).toBeNull();
  });

  it('renders custom content unchanged', () => {
    render(
      <StatusChip status={Status.Failed}>
        <span>exit 3</span>
      </StatusChip>
    );

    expect(screen.getByText('exit 3')).toBeVisible();
  });

  it('reads Healthy in the success token for a healthy run', () => {
    render(
      <StatusChip status={Status.Running} healthy>
        {StatusLabel.running}
      </StatusChip>
    );

    const chip = screen.getByText('Healthy').closest('[data-status]');
    expect(chip).toHaveAttribute('data-status', String(Status.Running));
    expect(chip).toHaveClass('status-success');
    expect(screen.queryByText('Running')).toBeNull();
  });

  // A long path is cut on the screen, and whole in the tooltip and for a
  // screen reader. A run that waits does no work, so its text does not glow.
  it('names what a running run waits for', () => {
    const text = 'Running · Waiting for /data/in/ready';
    render(
      <StatusChip
        status={Status.Running}
        waitingFor={{
          kind: WaitKind.file,
          target: '/data/in/ready',
          reason: 'no such file',
          since: '2026-12-31T00:00:00Z',
        }}
      >
        {StatusLabel.running}
      </StatusChip>
    );

    expect(screen.getByText(text)).toHaveAttribute('title', text);
    expect(screen.getByText(text)).toHaveClass('truncate');
    expect(screen.queryByRole('status')).toBeNull();
  });
});
