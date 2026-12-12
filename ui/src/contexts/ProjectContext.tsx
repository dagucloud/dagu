// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { createContext, useContext } from 'react';
import type { UserRole } from '@/api/v1/schema';
import {
  LeaveGuardHostProvider,
  type LeaveGuard,
  type LeaveGuardHost,
} from '@/contexts/LeaveGuardHostContext';
import { DEFAULT_PROJECT_NAME, findProject, type Project } from '@/lib/project';

export type ProjectContextValue = {
  /** The projects the user can see and select, the default project first. */
  projects: Project[];
  /** Whether the list answers for the selected node. */
  loaded: boolean;
  /** Why the list failed to load. */
  error: Error | null;
  /**
   * The name of the selected project, or '' on a node that lists no
   * projects for the user, where requests address its default project.
   */
  project: string;
  selectProject(name: string): void;
  /** Reads the list again. */
  refresh(): void;
};

export const ProjectContext = createContext<ProjectContextValue>({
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

/**
 * The display name of the selected project, or the default project's name
 * on a node that lists no projects for the user.
 */
export function useProjectLabel(): string {
  const { projects, project } = useProjects();
  return (
    findProject(projects, project)?.displayName ||
    project ||
    DEFAULT_PROJECT_NAME
  );
}

const PageLeaveGuardContext = createContext<LeaveGuard>((leave) => leave());

/**
 * Provides the project state. A page with a draft, such as the workflow
 * editor, registers its leave guard here, so that a project switch, which
 * takes every page away, asks before the draft is lost.
 */
export function ProjectProvider({
  value,
  children,
}: {
  value: ProjectContextValue;
  children: React.ReactNode;
}): React.ReactElement {
  const guards = React.useRef(new Set<LeaveGuard>());
  const host = React.useMemo<LeaveGuardHost>(
    () => ({
      register: (guard) => {
        guards.current.add(guard);
        return () => {
          guards.current.delete(guard);
        };
      },
    }),
    []
  );
  // Each page asks in turn; one that the user keeps stops the switch.
  const guardLeave = React.useCallback<LeaveGuard>((leave) => {
    const pending = [...guards.current];
    const next = () => {
      const guard = pending.shift();
      if (guard) guard(next);
      else leave();
    };
    next();
  }, []);
  return (
    <ProjectContext.Provider value={value}>
      <PageLeaveGuardContext.Provider value={guardLeave}>
        <LeaveGuardHostProvider value={host}>{children}</LeaveGuardHostProvider>
      </PageLeaveGuardContext.Provider>
    </ProjectContext.Provider>
  );
}

/** Runs leave once every page shown accepts that its draft is lost. */
export function usePageLeaveGuard(): LeaveGuard {
  return useContext(PageLeaveGuardContext);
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

/** The project that requests here address, or '' when they name none. */
export function useRequestProject(): string {
  const scoped = useContext(ProjectScopeContext);
  const { project } = useContext(ProjectContext);
  return scoped || project;
}

/**
 * The user's role in the project that requests here address: null without
 * one or until the list loads, and undefined while requests name no
 * project, where the server-wide role decides.
 */
export function useProjectRole(): UserRole | null | undefined {
  const project = useRequestProject();
  const { projects } = useContext(ProjectContext);
  if (!project) return undefined;
  return findProject(projects, project)?.role ?? null;
}

/**
 * The query that names the project of a request built by hand, for a path
 * that takes project; empty when requests name no project.
 */
export function useProjectQuery(): { project?: string } {
  const project = useRequestProject();
  return React.useMemo(() => (project ? { project } : {}), [project]);
}
