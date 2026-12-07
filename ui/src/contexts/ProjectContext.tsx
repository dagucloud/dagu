// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { createContext, useContext } from 'react';
import type { UserRole } from '@/api/v1/schema';
import { findProject, type Project } from '@/lib/project';

export type ProjectContextValue = {
  /** Whether the selected node serves projects. */
  enabled: boolean;
  /** The projects the user can see and select, the default project first. */
  projects: Project[];
  /** Whether the list answers for the selected node. */
  loaded: boolean;
  /** Why the list failed to load. */
  error: Error | null;
  /** The name of the selected project, or '' while projects are off. */
  project: string;
  selectProject(name: string): void;
  /** Reads the list again. */
  refresh(): void;
};

export const ProjectContext = createContext<ProjectContextValue>({
  enabled: false,
  projects: [],
  loaded: false,
  error: null,
  project: '',
  selectProject: () => {
    return;
  },
  refresh: () => {
    return;
  },
});

export function useProjects(): ProjectContextValue {
  return useContext(ProjectContext);
}

const ProjectScopeContext = createContext<string | undefined>(undefined);

/**
 * Makes the requests below address project instead of the selected one, for
 * a part of the page that shows another project, such as the progress of a
 * run started there.
 */
export function ProjectScopeProvider({
  project,
  children,
}: {
  project?: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <ProjectScopeContext.Provider value={project || undefined}>
      {children}
    </ProjectScopeContext.Provider>
  );
}

/** The project that requests here address, or '' while projects are off. */
export function useRequestProject(): string {
  const scoped = useContext(ProjectScopeContext);
  const { enabled, project } = useContext(ProjectContext);
  if (!enabled) return '';
  return scoped || project;
}

/**
 * The user's role in the project that requests here address: null without
 * one or until the list loads, and undefined while projects are off.
 */
export function useProjectRole(): UserRole | null | undefined {
  const scoped = useContext(ProjectScopeContext);
  const { enabled, project, projects } = useContext(ProjectContext);
  if (!enabled) return undefined;
  return findProject(projects, scoped || project)?.role ?? null;
}

/**
 * The query that names the project of a request built by hand, for a path
 * that takes project; empty while projects are off.
 */
export function useProjectQuery(): { project?: string } {
  const project = useRequestProject();
  return React.useMemo(() => (project ? { project } : {}), [project]);
}
