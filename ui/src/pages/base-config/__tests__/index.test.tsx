// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import type { ReactNode } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import type { LeaveGuard } from '@/contexts/LeaveGuardHostContext';
import {
  NamespaceProvider,
  usePageLeaveGuard,
} from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { hasUnsavedEdits } from '@/lib/unsavedEdits';
import { namespacesOn, WithNamespacesOn } from '@/test/namespaces';
import BaseConfigPage from '..';

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ GET: vi.fn(), PUT: vi.fn() }),
  useQuery: vi.fn(),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWriteForWorkspace: () => true,
}));

vi.mock('../../../contexts/ConfigContext', () => ({
  useConfig: () => ({ permissions: { writeDags: true } }),
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: vi.fn() }),
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: vi.fn() }),
}));

vi.mock('@/features/dags/components/dag-editor/DAGEditorWithDocs', () => ({
  default: ({
    value,
    onChange,
    headerActions,
  }: {
    value: string;
    onChange?: (value?: string) => void;
    headerActions?: ReactNode;
  }) => (
    <>
      <div data-testid="base-config-editor">{value}</div>
      <textarea
        aria-label="Base config"
        value={value}
        onChange={(event) => onChange?.(event.target.value)}
      />
      {headerActions}
    </>
  ),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

function renderPage(
  wrapper?: React.JSXElementConstructor<{ children: ReactNode }>
) {
  render(
    <AppBarContext.Provider
      value={
        {
          setTitle: vi.fn(),
          selectedRemoteNode: 'local',
          workspaceSelection: { kind: 'all' },
        } as never
      }
    >
      <BaseConfigPage />
    </AppBarContext.Provider>,
    { wrapper }
  );
}

describe('BaseConfigPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
  });

  // An editable editor before the config arrives could save blank content
  // over the real config.
  it('keeps the editor closed until the config loads', () => {
    useQueryMock.mockReturnValue({
      data: undefined,
      error: undefined,
      mutate: vi.fn(),
    } as never);

    renderPage();

    expect(screen.getByRole('status')).toBeInTheDocument();
    expect(screen.queryByTestId('base-config-editor')).toBeNull();
  });

  // While namespaces are on, the page edits the selected namespace's base
  // config.
  it('names the selected namespace while namespaces are on', () => {
    useQueryMock.mockReturnValue({
      data: { spec: '' },
      error: undefined,
      mutate: vi.fn(),
    } as never);

    renderPage(WithNamespacesOn);

    expect(
      screen.getByText('Payments namespace defaults inherited by its workflows')
    ).toBeVisible();
  });

  it('opens the editor with the loaded config', () => {
    useQueryMock.mockReturnValue({
      data: { spec: 'env:\n  - TZ: UTC\n' },
      error: undefined,
      mutate: vi.fn(),
    } as never);

    renderPage();

    expect(screen.getByTestId('base-config-editor')).toHaveTextContent(
      'TZ: UTC'
    );
  });

  it('reports a failed load instead of an empty editor', () => {
    useQueryMock.mockReturnValue({
      data: undefined,
      error: { code: 'internal_error', message: 'permission denied' },
      mutate: vi.fn(),
    } as never);

    renderPage();

    expect(screen.getByRole('alert')).toHaveTextContent('permission denied');
    expect(screen.queryByTestId('base-config-editor')).toBeNull();
  });

  // A desktop session does not reload by itself while an edit is unsaved.
  it('holds an unsaved edit until it is reverted', () => {
    useQueryMock.mockReturnValue({
      data: { spec: 'env: []\n' },
      error: undefined,
      mutate: vi.fn(),
    } as never);
    renderPage();
    expect(hasUnsavedEdits()).toBe(false);

    fireEvent.change(screen.getByLabelText('Base config'), {
      target: { value: 'env:\n  - TZ: UTC\n' },
    });
    expect(hasUnsavedEdits()).toBe(true);

    fireEvent.click(screen.getByRole('button', { name: 'Revert' }));
    expect(hasUnsavedEdits()).toBe(false);
  });

  // A namespace switch shows another namespace's base config, so it asks before
  // it drops an unsaved edit.
  it('asks before a namespace switch drops an unsaved edit', () => {
    useQueryMock.mockReturnValue({
      data: { spec: 'env: []\n' },
      error: undefined,
      mutate: vi.fn(),
    } as never);
    let guardLeave: LeaveGuard = () => undefined;
    function Switcher(): null {
      guardLeave = usePageLeaveGuard();
      return null;
    }
    renderPage(({ children }) => (
      <NamespaceProvider value={namespacesOn}>
        {children}
        <Switcher />
      </NamespaceProvider>
    ));
    const leave = vi.fn();

    act(() => guardLeave(leave));
    expect(leave).toHaveBeenCalledTimes(1);

    fireEvent.change(screen.getByLabelText('Base config'), {
      target: { value: 'env:\n  - TZ: UTC\n' },
    });
    act(() => guardLeave(leave));
    expect(leave).toHaveBeenCalledTimes(1);

    const dialog = screen.getByRole('dialog', {
      name: 'Leave without saving?',
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Leave' }));
    expect(leave).toHaveBeenCalledTimes(2);
  });
});
