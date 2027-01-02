// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import CreateDAGButton from '../CreateDAGButton';

const { postMock } = vi.hoisted(() => ({
  postMock: vi.fn(),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => true,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    POST: postMock,
  }),
}));

function ShownPath() {
  return <output data-testid="path">{useLocation().pathname}</output>;
}

function renderButton() {
  render(
    <AppBarContext.Provider
      value={{
        title: '',
        setTitle: vi.fn(),
        remoteNodes: ['local'],
        setRemoteNodes: vi.fn(),
        selectedRemoteNode: 'local',
        selectRemoteNode: vi.fn(),
      }}
    >
      <CreateDAGButton />
      <ShownPath />
    </AppBarContext.Provider>,
    { wrapper: MemoryRouter }
  );
}

describe('CreateDAGButton', () => {
  beforeEach(() => {
    postMock.mockReset();
  });

  it('creates a DAG with the name it is given and opens it', async () => {
    postMock.mockResolvedValueOnce({});

    renderButton();

    fireEvent.click(screen.getByRole('button', { name: 'Create new DAG' }));
    fireEvent.change(screen.getByLabelText('Workflow name'), {
      target: { value: 'header-new-dag' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(postMock).toHaveBeenCalled());

    expect(postMock).toHaveBeenCalledWith('/dags', {
      params: {
        query: {
          remoteNode: 'local',
        },
      },
      body: { name: 'header-new-dag' },
    });
    await waitFor(() =>
      expect(screen.getByTestId('path')).toHaveTextContent(
        '/dags/header-new-dag/spec'
      )
    );
  });

  it('names the length limit for a long name', () => {
    renderButton();

    fireEvent.click(screen.getByRole('button', { name: 'Create new DAG' }));
    fireEvent.change(screen.getByLabelText('Workflow name'), {
      target: { value: 'a'.repeat(41) },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    expect(
      screen.getByText('DAG name must be 40 characters or less')
    ).toBeVisible();
    expect(postMock).not.toHaveBeenCalled();
  });
});
