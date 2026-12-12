// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import type { Project } from '@/lib/project';

/** Project state with projects on and payments, shown as Payments, selected. */
export const projectsOn: ProjectContextValue = {
  enabled: true,
  projects: [{ name: 'payments', displayName: 'Payments' } as Project],
  loaded: true,
  error: null,
  project: 'payments',
  selectProject: () => undefined,
  refresh: () => undefined,
};

/** Renders children with the project state of projectsOn. */
export function WithProjectsOn({
  children,
}: {
  children: ReactNode;
}): React.ReactElement {
  return (
    <ProjectContext.Provider value={projectsOn}>
      {children}
    </ProjectContext.Provider>
  );
}
