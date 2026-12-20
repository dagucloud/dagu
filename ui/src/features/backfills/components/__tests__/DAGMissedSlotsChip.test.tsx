// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { MissedSlotsReason } from '@/api/v1/schema';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { formatAbsoluteTime } from '@/lib/dagRunTiming';
import { DAGMissedSlotsChip } from '../DAGMissedSlotsChip';

const first = '2026-11-01T09:00:00Z';
const last = '2026-11-01T20:00:00Z';
const onRowClick = vi.fn();

function renderChip(slots: number, remoteNode = 'local') {
  return render(
    <MemoryRouter>
      <RemoteNodeProvider remoteNode={remoteNode}>
        <div onClick={onRowClick}>
          <DAGMissedSlotsChip
            fileName="daily etl"
            missed={{
              slots,
              first,
              last,
              reasons: [MissedSlotsReason.down],
              until: last,
            }}
          />
        </div>
      </RemoteNodeProvider>
    </MemoryRouter>
  );
}

describe('DAGMissedSlotsChip', () => {
  it("opens the workflow's page on its node, not the row", () => {
    renderChip(12, 'edge');

    const link = screen.getByRole('link', { name: '12 missed slots' });
    expect(link).toHaveAttribute('href', '/dags/daily%20etl?remoteNode=edge');
    fireEvent.click(link);
    expect(onRowClick).not.toHaveBeenCalled();
  });

  it("tells when and why as the notice of the workflow's page does", () => {
    renderChip(12);

    const bound = (value: string) =>
      formatAbsoluteTime(value, { seconds: false });
    expect(screen.getByRole('link')).toHaveAttribute(
      'title',
      `12 slots passed from ${bound(first)} to ${bound(last)} while the scheduler was down`
    );
  });

  it.each([
    [1, '1 missed slot'],
    [10000, '10000+ missed slots'],
  ])('counts %i', (slots, name) => {
    renderChip(slots);

    expect(screen.getByRole('link', { name })).toBeInTheDocument();
  });
});
