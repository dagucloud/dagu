// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { RejectDAGRunDialog } from '../RejectDAGRunDialog';

const mocks = vi.hoisted(() => ({
  post: vi.fn(),
  showError: vi.fn(),
  showToast: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: mocks.post }),
}));

vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'worker-a',
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: mocks.showError }),
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: mocks.showToast }),
}));

function renderDialog() {
  const onOpenChange = vi.fn();
  const onSettled = vi.fn();
  const { unmount } = render(
    <RejectDAGRunDialog
      open
      onOpenChange={onOpenChange}
      dagName="deploy"
      dagRunId="run-1"
      stepName="review"
      iteration={1}
      onSettled={onSettled}
    />
  );
  return { onOpenChange, onSettled, unmount };
}

describe('RejectDAGRunDialog', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('rejects the DAG run through one waiting approval', async () => {
    mocks.post.mockResolvedValueOnce({ error: undefined });
    const { onOpenChange, onSettled } = renderDialog();

    fireEvent.change(screen.getByLabelText('Rejection reason (optional)'), {
      target: { value: 'Needs revision' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));

    await waitFor(() => expect(onSettled).toHaveBeenCalledTimes(1));
    expect(onOpenChange).toHaveBeenCalledWith(false);
    expect(mocks.post).toHaveBeenCalledOnce();
    expect(mocks.post).toHaveBeenCalledWith(
      '/dag-runs/{name}/{dagRunId}/steps/{stepName}/reject',
      {
        params: {
          path: { name: 'deploy', dagRunId: 'run-1', stepName: 'review' },
          query: { remoteNode: 'worker-a', expectedIteration: 1 },
        },
        body: { reason: 'Needs revision' },
      }
    );
    expect(mocks.showToast).toHaveBeenCalledWith('DAG run rejected');
  });

  // A push back runs the step again, or another person decides it and the run
  // reaches the next approval, while the dialog is open.
  it('rejects the step that it was opened for', async () => {
    mocks.post.mockResolvedValueOnce({ error: undefined });
    const dialog = (stepName: string, iteration: number) => (
      <RejectDAGRunDialog
        open
        onOpenChange={vi.fn()}
        dagName="deploy"
        dagRunId="run-1"
        stepName={stepName}
        iteration={iteration}
        onSettled={vi.fn()}
      />
    );
    const { rerender } = render(dialog('review', 1));
    rerender(dialog('publish', 0));
    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));

    await waitFor(() => expect(mocks.post).toHaveBeenCalledOnce());
    expect(mocks.post.mock.calls[0]?.[1].params).toEqual({
      path: { name: 'deploy', dagRunId: 'run-1', stepName: 'review' },
      query: { remoteNode: 'worker-a', expectedIteration: 1 },
    });
  });

  it.each([
    [
      'a refused request',
      () => Promise.resolve({ error: { message: 'Run is locked' } }),
      'Run is locked',
    ],
    [
      'a transport failure',
      () => Promise.reject(new Error('Network unavailable')),
      'Network unavailable',
    ],
  ])('stays open with the reason after %s', async (_name, answer, message) => {
    mocks.post.mockImplementationOnce(answer);
    const { onOpenChange, onSettled } = renderDialog();
    const reason = screen.getByLabelText('Rejection reason (optional)');
    fireEvent.change(reason, { target: { value: 'Needs revision' } });

    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(message);
    expect(reason).toHaveValue('Needs revision');
    expect(onOpenChange).not.toHaveBeenCalled();
    expect(mocks.showToast).not.toHaveBeenCalled();
    expect(mocks.showError).not.toHaveBeenCalled();

    // The run may have moved on: the page reads it again once the dialog
    // closes. A refresh before that could take the dialog and its error away.
    expect(onSettled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false);
    expect(onSettled).toHaveBeenCalledOnce();
  });

  it('stays open and sends one request while it waits for the answer', async () => {
    let answer = () => {};
    mocks.post.mockReturnValueOnce(
      new Promise((resolve) => {
        answer = () => resolve({ error: undefined });
      })
    );
    const { onOpenChange } = renderDialog();

    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));
    fireEvent.click(screen.getByRole('button', { name: 'Rejecting...' }));
    fireEvent.keyDown(document.body, { key: 'Escape' });
    expect(mocks.post).toHaveBeenCalledOnce();
    expect(onOpenChange).not.toHaveBeenCalled();

    answer();
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  });

  // Another person decides the approval while the request runs: the host
  // takes the dialog away, and the person still learns that it failed.
  it('reports a failure in the error modal once the dialog is gone', async () => {
    let refuse = () => {};
    mocks.post.mockReturnValueOnce(
      new Promise((resolve) => {
        refuse = () => resolve({ error: { message: 'Step is not waiting' } });
      })
    );
    const { unmount } = renderDialog();
    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));

    unmount();
    refuse();

    await waitFor(() =>
      expect(mocks.showError).toHaveBeenCalledExactlyOnceWith(
        'Failed to reject the run',
        'Step is not waiting'
      )
    );
  });
});
