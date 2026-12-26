// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { components, NodeStatus, Status } from '@/api/v1/schema';
import userEvent from '@/test/userEvent';
import StatusUpdateModal from '../StatusUpdateModal';

const get = vi.hoisted(() => vi.fn());
const client = vi.hoisted(() => ({ GET: get }));
vi.mock('@/hooks/api', () => ({ useClient: () => client }));

const step = { name: 'build' } as components['schemas']['Step'];
const dagRun = {
  name: 'release',
  dagRunId: 'run-1',
  status: Status.Failed,
} as components['schemas']['DAGRunDetails'];

function renderModal(onSubmit = vi.fn()) {
  const dismissModal = vi.fn();
  render(
    <StatusUpdateModal
      visible
      dagRun={dagRun}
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

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(step, {
      status: NodeStatus.Failed,
    });
  });

  // The step can fail again while the dialog is open.
  it('offers only success in a running run, for the failure that it opened with', async () => {
    const onSubmit = vi.fn();
    const modal = (failureId: string) => (
      <StatusUpdateModal
        visible
        dagRun={{ ...dagRun, status: Status.Running }}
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

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(step, {
      status: NodeStatus.Success,
      failureId: 'attempt.1',
    });
  });

  it('opens with Success focused and moves the focus with the arrows', async () => {
    const { onSubmit, success, failed } = renderModal();

    expect(success).toHaveFocus();
    await userEvent.keyboard('{ArrowRight}');
    expect(failed).toHaveFocus();
    await userEvent.click(screen.getByText('build'));
    await userEvent.keyboard('{ArrowLeft}');
    expect(success).toHaveFocus();
    await userEvent.keyboard('{Enter}');

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(step, {
      status: NodeStatus.Success,
    });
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
    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(step, {
      status: NodeStatus.Failed,
    });

    // A refused update leaves the dialog open for another try.
    await act(async () => settle());
    await userEvent.click(success);
    expect(onSubmit).toHaveBeenLastCalledWith(step, {
      status: NodeStatus.Success,
    });
  });
});

describe('StatusUpdateModal outputs', () => {
  const upload = { name: 'upload', id: 'upload' } as typeof step;
  const output = (
    name: string,
    more: Partial<components['schemas']['StepSettableOutput']> = {}
  ) => ({
    name,
    json: false,
    stored: false,
    readBy: [],
    workflowOutput: false,
    ...more,
  });

  function open(onSubmit = vi.fn(), run = dagRun) {
    render(
      <StatusUpdateModal
        visible
        dagRun={run}
        step={upload}
        dismissModal={vi.fn()}
        onSubmit={onSubmit}
      />
    );
    return onSubmit;
  }

  beforeEach(() => {
    get.mockReset();
  });

  it('sends the values with Success and none with Failed', async () => {
    get.mockResolvedValue({
      data: {
        outputs: [output('url', { readBy: ['notify'] }), output('size')],
      },
    });
    const onSubmit = open();

    const url = await screen.findByLabelText('url');
    await waitFor(() => expect(url).toHaveFocus());
    expect(url).toHaveAccessibleDescription('Read by notify. No value yet.');
    await userEvent.type(url, 'https://example.com/a{Shift>}{Enter}{/Shift}b');
    await userEvent.keyboard('{ArrowRight}');
    expect(url).toHaveFocus();
    expect(url).toHaveAccessibleDescription('Read by notify');

    await userEvent.click(screen.getByRole('button', { name: 'Failed' }));
    expect(onSubmit).toHaveBeenLastCalledWith(upload, {
      status: NodeStatus.Failed,
    });
    await userEvent.click(url);
    await userEvent.keyboard('{Enter}');
    expect(onSubmit).toHaveBeenLastCalledWith(upload, {
      status: NodeStatus.Success,
      outputs: { url: 'https://example.com/a\nb' },
    });
  });

  it('goes to the next value that a step needs on Enter', async () => {
    get.mockResolvedValue({
      data: {
        outputs: [
          output('url', { readBy: ['notify'] }),
          output('note'),
          output('id', { stored: true, value: '', workflowOutput: true }),
        ],
      },
    });
    const onSubmit = open();

    await userEvent.type(await screen.findByLabelText('url'), 'u{Enter}');
    expect(screen.getByLabelText('id')).toHaveFocus();
    expect(onSubmit).not.toHaveBeenCalled();
    fireEvent.keyDown(screen.getByLabelText('id'), {
      key: 'Enter',
      isComposing: true,
    });
    expect(onSubmit).not.toHaveBeenCalled();
  });

  // A value is never required.
  it('confirms on Enter in the last field when earlier ones stay empty', async () => {
    get.mockResolvedValue({
      data: {
        outputs: [
          output('url', { readBy: ['notify'] }),
          output('id', { readBy: ['notify'] }),
        ],
      },
    });
    const onSubmit = open();

    await waitFor(() => expect(screen.getByLabelText('url')).toHaveFocus());
    await userEvent.keyboard('{Enter}');
    expect(screen.getByLabelText('id')).toHaveFocus();
    await userEvent.keyboard('{Enter}');

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(upload, {
      status: NodeStatus.Success,
    });
  });

  // The Back button of the browser can show another run behind the dialog.
  it('starts over when it shows another run', async () => {
    get.mockImplementation((_, { params }) =>
      Promise.resolve({
        data: {
          outputs: [
            output('url', { stored: true, value: params.path.dagRunId }),
          ],
        },
      })
    );
    const modal = (dagRunId: string) => (
      <StatusUpdateModal
        visible
        dagRun={{ ...dagRun, dagRunId }}
        step={upload}
        dismissModal={vi.fn()}
        onSubmit={vi.fn()}
      />
    );
    const { rerender } = render(modal('run-1'));
    await userEvent.type(await screen.findByLabelText('url'), '-edited');

    rerender(modal('run-2'));

    expect(await screen.findByLabelText('url')).toHaveValue('run-2');
  });

  it('sends only the stored values that were changed', async () => {
    get.mockResolvedValue({
      data: {
        outputs: [
          output('kept', { stored: true, value: 'a' }),
          output('cleared', { stored: true, value: 'b' }),
          output('masked', { stored: true, readBy: ['notify'] }),
        ],
      },
    });
    const onSubmit = open();

    expect(await screen.findByLabelText('kept')).toHaveValue('a');
    expect(screen.getByLabelText('masked')).toHaveAttribute(
      'placeholder',
      'The stored value is kept'
    );
    await userEvent.clear(screen.getByLabelText('cleared'));
    await userEvent.click(screen.getByRole('button', { name: 'Success' }));

    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(upload, {
      status: NodeStatus.Success,
      outputs: { cleared: '' },
    });
  });

  it('refuses a value that is not the JSON that the output declares', async () => {
    get.mockResolvedValue({
      data: { outputs: [output('meta', { json: true })] },
    });
    const onSubmit = open();

    const meta = await screen.findByLabelText('meta');
    fireEvent.change(meta, { target: { value: '{"n":' } });
    expect(meta).toBeValid();
    await userEvent.click(screen.getByRole('button', { name: 'Success' }));
    expect(onSubmit).not.toHaveBeenCalled();
    expect(meta).toHaveFocus();
    expect(meta).toBeInvalid();
    expect(meta).toHaveAccessibleDescription('Not valid JSON');

    fireEvent.change(meta, { target: { value: '{"n":1}' } });
    expect(meta).toBeValid();
    await userEvent.click(screen.getByRole('button', { name: 'Success' }));
    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(upload, {
      status: NodeStatus.Success,
      outputs: { meta: '{"n":1}' },
    });
  });

  // Success before the outputs are known would leave out what later steps need.
  it('waits for the outputs of a child run, and goes on without them when they fail', async () => {
    let fail = () => {};
    get.mockReturnValueOnce(
      new Promise((_, reject) => {
        fail = () => reject(new TypeError('Failed to fetch'));
      })
    );
    const onSubmit = open(vi.fn(), {
      ...dagRun,
      rootDAGRunName: 'root',
      rootDAGRunId: 'root-1',
    });

    const success = screen.getByRole('button', { name: 'Success' });
    await userEvent.click(success);
    expect(onSubmit).not.toHaveBeenCalled();
    expect(get).toHaveBeenCalledExactlyOnceWith(
      '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/settable-outputs',
      {
        params: {
          path: {
            name: 'root',
            dagRunId: 'root-1',
            subDAGRunId: 'run-1',
            stepName: 'upload',
          },
          query: { remoteNode: 'local' },
        },
      }
    );

    await act(async () => fail());
    expect(screen.getByRole('alert')).toHaveTextContent(
      'The outputs of this step could not be loaded.'
    );
    await userEvent.click(success);
    expect(onSubmit).toHaveBeenCalledExactlyOnceWith(upload, {
      status: NodeStatus.Success,
    });

    get.mockResolvedValue({
      data: { outputs: [output('url', { readBy: ['notify'] })] },
    });
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(screen.getByLabelText('url')).toHaveFocus());
    expect(screen.queryByRole('alert')).toBeNull();
  });
});
