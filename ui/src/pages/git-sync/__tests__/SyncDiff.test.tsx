// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncStatus } from '@/api/v1/schema';
import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

vi.mock('@/contexts/UserPreference', () => ({
  useUserPreferences: () => ({ preferences: { theme: 'light' } }),
  useResolvedTheme: () => 'light',
}));

import { SyncDiff } from '../SyncDiff';

const base = { itemId: 'scripts/run.sh', filePath: 'scripts/run.sh' };

describe('SyncDiff', () => {
  it('compares sizes instead of content for binary items', () => {
    render(
      <SyncDiff
        view="split"
        diff={{
          ...base,
          status: SyncStatus.modified,
          binary: true,
          localSize: 2048,
          remoteSize: 1024,
        }}
      />
    );

    expect(screen.getByText(/binary file/i)).toBeInTheDocument();
    expect(screen.getByText('2,048 bytes')).toBeInTheDocument();
    expect(screen.getByText('1,024 bytes')).toBeInTheDocument();
  });

  it('shows both versions of a text item side by side', () => {
    render(
      <SyncDiff
        view="split"
        diff={{
          ...base,
          status: SyncStatus.modified,
          localContent: 'local',
          remoteContent: 'remote',
          remoteCommit: 'abcdef0123',
        }}
      />
    );

    expect(screen.getByText('Repository at abcdef0')).toBeInTheDocument();
    expect(screen.getByText('This server')).toBeInTheDocument();
    expect(screen.getByText('local')).toBeInTheDocument();
  });

  it('says that the repository deleted the file', () => {
    render(
      <SyncDiff
        view="split"
        diff={{
          ...base,
          status: SyncStatus.conflict,
          localContent: 'echo local',
          remoteDeleted: true,
        }}
      />
    );

    expect(screen.getByText('Deleted in the repository.')).toBeInTheDocument();
  });

  it('shows a change of the executable mode', () => {
    render(
      <SyncDiff
        view="split"
        diff={{
          ...base,
          status: SyncStatus.modified,
          localContent: 'echo ok',
          remoteContent: 'echo ok',
          localExecutable: true,
          remoteExecutable: false,
        }}
      />
    );

    expect(
      screen.getByText('Mode: remote regular, local executable')
    ).toBeInTheDocument();
  });
});
