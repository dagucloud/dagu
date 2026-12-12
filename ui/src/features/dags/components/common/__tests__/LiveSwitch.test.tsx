// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import LiveSwitch from '../LiveSwitch';

// Whether the user may run DAGs in the project.
const execute = vi.hoisted(() => ({ allowed: true }));

vi.mock('@/contexts/AuthContext', () => ({
  useCanExecute: () => execute.allowed,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: vi.fn() }),
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: vi.fn() }),
}));

beforeEach(() => {
  execute.allowed = true;
});

describe('LiveSwitch', () => {
  // Suspending a schedule takes the operator role in the project.
  it('is read-only to a user who cannot run the DAG', () => {
    execute.allowed = false;
    render(
      <LiveSwitch
        dag={
          {
            fileName: 'nightly',
            suspended: false,
            dag: { name: 'nightly' },
          } as never
        }
      />
    );

    expect(
      screen.getByRole('switch', { name: 'Schedule for nightly' })
    ).toBeDisabled();
  });

  it('names the switch after the workflow schedule', () => {
    render(
      <LiveSwitch
        dag={
          {
            fileName: 'nightly',
            suspended: false,
            dag: { name: 'nightly' },
          } as never
        }
      />
    );

    expect(
      screen.getByRole('switch', { name: 'Schedule for nightly' })
    ).toBeChecked();
  });

  it('names the switch after the restarts of a service DAG', () => {
    render(
      <LiveSwitch
        dag={
          {
            fileName: 'worker',
            suspended: true,
            dag: { name: 'worker', restartPolicy: 'always' },
          } as never
        }
      />
    );

    expect(
      screen.getByRole('switch', { name: 'Restarts for worker' })
    ).not.toBeChecked();
  });
});
