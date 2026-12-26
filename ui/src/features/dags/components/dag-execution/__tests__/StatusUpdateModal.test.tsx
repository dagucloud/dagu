// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { components, NodeStatus } from '@/api/v1/schema';
import userEvent from '@/test/userEvent';
import StatusUpdateModal from '../StatusUpdateModal';

const step = { name: 'build' } as components['schemas']['Step'];

function renderModal(onSubmit = vi.fn()) {
  const dismissModal = vi.fn();
  render(
    <StatusUpdateModal
      visible
      step={step}
      failureId="attempt.1"
      dismissModal={dismissModal}
      onSubmit={onSubmit}
    />
  );
  return {
    onSubmit,
    dismissModal,
    success: screen.getByRole('button', { name: 'Success' }),
    failed: screen.getByRole('button', { name: 'Failed' }),
  };
}

describe('StatusUpdateModal', () => {
  it('submits the status of the focused button on Enter', async () => {
    const { onSubmit, failed } = renderModal();

    failed.focus();
    await userEvent.keyboard('{Enter}');

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(
      step,
      NodeStatus.Failed,
      undefined
    );
  });

  // The step can fail again while the dialog is open.
  it('offers only success in a running run, for the failure that it opened with', async () => {
    const onSubmit = vi.fn();
    const modal = (failureId: string) => (
      <StatusUpdateModal
        visible
        running
        step={step}
        failureId={failureId}
        dismissModal={vi.fn()}
        onSubmit={onSubmit}
      />
    );
    const { rerender } = render(modal('attempt.1'));
    rerender(modal('attempt.2'));

    expect(screen.queryByRole('button', { name: 'Failed' })).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Success' }));

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(
      step,
      NodeStatus.Success,
      'attempt.1'
    );
  });

  it('opens with Success focused and moves the focus with the arrows', async () => {
    const { onSubmit, success, failed } = renderModal();

    expect(success).toHaveFocus();
    await userEvent.keyboard('{ArrowRight}');
    expect(failed).toHaveFocus();
    await userEvent.keyboard('{ArrowLeft}');
    expect(success).toHaveFocus();
    await userEvent.keyboard('{Enter}');

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(
      step,
      NodeStatus.Success,
      undefined
    );
  });

  it('sets no status when Enter closes the dialog', async () => {
    const { onSubmit, dismissModal } = renderModal();

    screen.getByRole('button', { name: 'Close' }).focus();
    await userEvent.keyboard('{Enter}');

    expect(dismissModal).toHaveBeenCalledOnce();
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it('sends one update at a time', async () => {
    let settle = () => {};
    const { onSubmit, success, failed } = renderModal(
      vi.fn(
        () =>
          new Promise<void>((resolve) => {
            settle = () => resolve();
          })
      )
    );

    await userEvent.click(failed);
    await userEvent.click(success);
    await userEvent.keyboard('{Enter}');
    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(
      step,
      NodeStatus.Failed,
      undefined
    );

    // A refused update leaves the dialog open for another try.
    await act(async () => settle());
    await userEvent.click(success);
    expect(onSubmit).toHaveBeenLastCalledWith(
      step,
      NodeStatus.Success,
      undefined
    );
  });
});
