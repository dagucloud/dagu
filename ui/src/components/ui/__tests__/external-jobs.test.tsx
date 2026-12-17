// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { expect, it } from 'vitest';
import { ExternalJobs } from '../external-jobs';

it('shows separate executions and opens only safe job links', () => {
  render(
    <ExternalJobs
      jobs={[
        {
          provider: 'batch',
          id: '42',
          status: 'failed',
          executionId: 'execution-one',
          retryCount: 0,
          url: 'javascript:alert(1)',
        },
        {
          provider: 'batch',
          id: '42',
          status: 'running',
          executionId: 'execution-two',
          retryCount: 1,
          url: 'https://jobs.example.test/42',
        },
      ]}
    />
  );
  expect(screen.getAllByRole('listitem')).toHaveLength(2);
  expect(screen.getByText('failed')).toBeInTheDocument();
  expect(screen.getByText('running')).toBeInTheDocument();
  expect(screen.getAllByRole('link')).toHaveLength(1);
  expect(
    screen.getByRole('link', { name: 'batch / 42' })
  ).toHaveAttribute('href', 'https://jobs.example.test/42');
  expect(screen.getByText(/Retry 1/)).toBeInTheDocument();
});

it('shows an omission notice only when retained history was truncated', () => {
  const job = {
    provider: 'batch',
    id: '42',
    status: 'done',
    executionId: 'execution-one',
    retryCount: 0,
  };
  const jobs = Array.from({ length: 32 }, (_, i) => ({
    ...job,
    id: String(i),
  }));
  const notice = 'Some earlier external jobs were omitted.';
  const { rerender } = render(<ExternalJobs jobs={jobs} />);
  expect(screen.queryByText(notice)).not.toBeInTheDocument();
  rerender(<ExternalJobs jobs={jobs} truncated />);
  expect(screen.getByText(notice)).toBeInTheDocument();
  expect(screen.getAllByRole('listitem')).toHaveLength(32);
});
