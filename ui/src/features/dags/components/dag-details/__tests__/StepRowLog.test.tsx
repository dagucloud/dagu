// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { components, NodeStatus, Stream } from '@/api/v1/schema';
import { StepRowLog } from '../StepRowLog';

const logs = vi.hoisted(() => ({ stdout: '', stderr: '' }));

vi.mock('../../../hooks/useStepLogTail', () => ({
  useStepLogTail: (_source: unknown, { stream }: { stream: Stream }) => ({
    data: { content: logs[stream], lineCount: 1, totalLines: 1 },
    isLoading: false,
    error: undefined,
    retry: vi.fn(),
  }),
}));

const openFullView = vi.fn();

function rowLog() {
  return (
    <StepRowLog
      dagName="deploy"
      dagRunId="run-1"
      dagRun={{} as components['schemas']['DAGRunDetails']}
      node={
        {
          step: { name: 'agent' },
          status: NodeStatus.Running,
          stdout: '/logs/agent.out',
          stderr: '/logs/agent.err',
        } as components['schemas']['Node']
      }
      onOpenFullView={openFullView}
    />
  );
}

/** Scrolls the log that shows text to the given distance from its end. */
function scrollFromEnd(text: string, distance: number): void {
  const box = screen.getByText(text).closest('pre')!.parentElement!;
  Object.defineProperties(box, {
    scrollHeight: { value: 1000, configurable: true },
    clientHeight: { value: 400, configurable: true },
  });
  box.scrollTop = 600 - distance;
  fireEvent.scroll(box);
}

beforeEach(() => {
  logs.stdout = '';
  logs.stderr = '[Bash] npm test';
  openFullView.mockReset();
});

describe('StepRowLog of a running agent', () => {
  it('stays on the lines that the reader reads when the reply comes', () => {
    const view = render(rowLog());
    scrollFromEnd('[Bash] npm test', 200);

    logs.stdout = 'All done.';
    view.rerender(rowLog());
    expect(screen.getByText('[Bash] npm test')).toBeVisible();

    scrollFromEnd('[Bash] npm test', 0);
    expect(screen.getByText('All done.')).toBeVisible();
  });

  it('opens the full view on the stream that the reader chose, if any', () => {
    render(rowLog());
    fireEvent.click(screen.getByTitle('Open in full modal'));
    expect(openFullView).toHaveBeenLastCalledWith(undefined);

    fireEvent.click(screen.getByRole('button', { name: 'stderr' }));
    fireEvent.click(screen.getByTitle('Open in full modal'));
    expect(openFullView).toHaveBeenLastCalledWith(Stream.stderr);
  });
});
