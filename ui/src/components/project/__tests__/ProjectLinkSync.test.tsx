// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import type { Project } from '@/lib/project';
import { ProjectLinkSync } from '../ProjectLinkSync';

const showToast = vi.hoisted(() => vi.fn());

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast }),
}));

const INFRA: Project = {
  name: 'infra',
  displayName: 'Infrastructure',
  createdAt: '2026-01-01T00:00:00Z',
  state: ProjectState.active,
  role: UserRole.viewer,
};

function renderLink(path: string, project = 'default') {
  const selectProject = vi.fn();
  const value: ProjectContextValue = {
    projects: project ? [INFRA] : [],
    loaded: true,
    error: null,
    project,
    selectProject,
    refresh: vi.fn(),
  };
  render(
    <MemoryRouter initialEntries={[path]}>
      <ProjectContext.Provider value={value}>
        <ProjectLinkSync />
      </ProjectContext.Provider>
    </MemoryRouter>
  );
  return { selectProject };
}

describe('ProjectLinkSync', () => {
  beforeEach(() => {
    showToast.mockReset();
  });

  it('selects the project a link names', () => {
    const { selectProject } = renderLink('/dags/etl?project=Infra');
    expect(selectProject).toHaveBeenCalledWith('infra');
    expect(showToast).not.toHaveBeenCalled();
  });

  it('says so when the user cannot see the project a link names', () => {
    const { selectProject } = renderLink('/dags/etl?project=secret');
    expect(selectProject).not.toHaveBeenCalled();
    expect(showToast).toHaveBeenCalledTimes(1);
    expect(showToast.mock.calls[0]?.[0]).toContain('secret');
  });

  it('ignores a link on a node that lists no projects', () => {
    const { selectProject } = renderLink('/dags/etl?project=infra', '');
    expect(selectProject).not.toHaveBeenCalled();
    expect(showToast).not.toHaveBeenCalled();
  });
});
