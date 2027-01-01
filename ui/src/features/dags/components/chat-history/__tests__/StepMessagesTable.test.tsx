// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useQuery } from '@/hooks/api';
import { StepMessagesTable } from '../StepMessagesTable';

vi.mock('@/hooks/api', () => ({
  useQuery: vi.fn(),
}));

const appBarValue = {
  title: 'DAGs',
  setTitle: vi.fn(),
  remoteNodes: ['local'],
  setRemoteNodes: vi.fn(),
  selectedRemoteNode: 'local',
  selectRemoteNode: vi.fn(),
};

const useQueryMock = useQuery as unknown as {
  mockImplementation: (fn: (path: string, init?: unknown) => unknown) => void;
};

function renderTable(
  props?: Partial<React.ComponentProps<typeof StepMessagesTable>>
) {
  return render(
    <AppBarContext.Provider value={appBarValue}>
      <StepMessagesTable
        dagName="child-dag"
        dagRunId="child-run"
        stepName="step-a"
        isActive={false}
        {...props}
      />
    </AppBarContext.Provider>
  );
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

describe('StepMessagesTable', () => {
  it('uses the regular messages query by default and disables the sub-dag query by null init', () => {
    const queryCalls: Array<{ path: string; init?: unknown }> = [];
    useQueryMock.mockImplementation((path, init) => {
      queryCalls.push({ path, init });
      return {
        data: { messages: [], toolDefinitions: [] },
        isLoading: false,
      } as never;
    });

    renderTable();

    expect(
      queryCalls.find(
        (call) =>
          call.path === '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages'
      )?.init
    ).toEqual(
      expect.objectContaining({
        params: expect.objectContaining({
          path: {
            name: 'child-dag',
            dagRunId: 'child-run',
            stepName: 'step-a',
          },
        }),
      })
    );
    expect(
      queryCalls.find(
        (call) =>
          call.path ===
          '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/messages'
      )?.init
    ).toBeNull();
    expect(screen.getByText('No messages recorded')).toBeInTheDocument();
  });

  it('uses the sub-dag messages query and disables the regular query by null init', () => {
    const queryCalls: Array<{ path: string; init?: unknown }> = [];
    useQueryMock.mockImplementation((path, init) => {
      queryCalls.push({ path, init });
      return {
        data: { messages: [], toolDefinitions: [] },
        isLoading: false,
      } as never;
    });

    renderTable({
      subDAGRunId: 'sub-run',
      rootDagName: 'root-dag',
      rootDagRunId: 'root-run',
    });

    expect(
      queryCalls.find(
        (call) =>
          call.path ===
          '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/messages'
      )?.init
    ).toEqual(
      expect.objectContaining({
        params: expect.objectContaining({
          path: {
            name: 'root-dag',
            dagRunId: 'root-run',
            subDAGRunId: 'sub-run',
            stepName: 'step-a',
          },
        }),
      })
    );
    expect(
      queryCalls.find(
        (call) =>
          call.path === '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages'
      )?.init
    ).toBeNull();
    expect(screen.getByText('No messages recorded')).toBeInTheDocument();
  });

  it('shows no model or token labels for a message without a model', () => {
    useQueryMock.mockImplementation((_path, init) => ({
      data: init
        ? {
            messages: [
              { role: 'user', content: 'hi', metadata: { step: 'step-a' } },
              {
                role: 'assistant',
                content: 'yo',
                metadata: { step: 'step-a' },
              },
            ],
          }
        : undefined,
      isLoading: false,
      mutate: vi.fn(),
    }));

    const { container } = renderTable();

    expect(screen.getByText('yo')).toBeInTheDocument();
    expect(container.textContent).toBe('USERhiASSTyo');
  });

  // Managed OpenCode can leave the total out of what it reports.
  it('adds up the tokens of a message without a total, and marks unknown ones', () => {
    const reply = (metadata: object) => ({
      role: 'assistant',
      content: 'yo',
      metadata: { provider: 'local', model: 'qwen', ...metadata },
    });
    useQueryMock.mockImplementation(
      () =>
        ({
          data: {
            messages: [
              reply({ promptTokens: 1200, completionTokens: 300 }),
              reply({}),
              // The last message shows expanded.
              reply({ promptTokens: 10, completionTokens: 2 }),
            ],
          },
          isLoading: false,
        }) as never
    );

    renderTable();

    expect(screen.getByText('1.5k tokens')).toBeVisible();
    expect(screen.getByText('— tokens')).toHaveAccessibleName(
      'local reported no token usage'
    );
    expect(screen.getByText('10 in · 2 out')).toBeVisible();
  });

  it('shows a failed read as an error and reads again on request', () => {
    const mutate = vi.fn();
    useQueryMock.mockImplementation((_path, init) => ({
      error: init
        ? { code: 'internal_error', message: 'permission denied' }
        : undefined,
      isLoading: false,
      mutate,
    }));

    renderTable();

    expect(screen.getByRole('alert')).toHaveTextContent('permission denied');
    expect(screen.queryByText('No messages recorded')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(mutate).toHaveBeenCalledTimes(1);
  });

  it('keeps the messages of an earlier read below the error', () => {
    useQueryMock.mockImplementation((_path, init) => ({
      data: init
        ? { messages: [{ role: 'assistant', content: 'the reply' }] }
        : undefined,
      error: init ? { message: 'timeout' } : undefined,
      isLoading: false,
      mutate: vi.fn(),
    }));

    renderTable();

    expect(screen.getByRole('alert')).toHaveTextContent('timeout');
    expect(screen.getByText('the reply')).toBeInTheDocument();
  });

  it('shows messages that do not exist as empty', () => {
    useQueryMock.mockImplementation((_path, init) => ({
      error: init ? { code: 'not_found', message: 'not found' } : undefined,
      isLoading: false,
      mutate: vi.fn(),
    }));

    renderTable();

    expect(screen.getByText('No messages recorded')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  // A page served over plain HTTP has no Clipboard API.
  it('copies a message without the Clipboard API', async () => {
    const execCommand = vi.fn(() => true);
    vi.stubGlobal('navigator', { ...navigator, clipboard: undefined });
    document.execCommand = execCommand;
    useQueryMock.mockImplementation((_path, init) => ({
      data: init
        ? { messages: [{ role: 'assistant', content: 'the reply' }] }
        : undefined,
      isLoading: false,
      mutate: vi.fn(),
    }));

    renderTable();
    fireEvent.click(screen.getByRole('button', { name: 'Copy message' }));

    await waitFor(() => expect(execCommand).toHaveBeenCalledWith('copy'));
    expect(
      await screen.findByRole('button', { name: 'Copied' })
    ).toBeInTheDocument();
  });
});
