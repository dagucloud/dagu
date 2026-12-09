// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { ProjectContextValue } from '@/contexts/ProjectContext';
import {
  DEFAULT_PROJECT_NAME,
  PROJECT_PARAM,
  findProject,
  getStoredProject,
  persistProject,
  selectableProjects,
  type Project,
} from '@/lib/project';
import { useClient } from './api';

type Listing = {
  remoteNode: string;
  /** Whether the node lists its projects for the user. */
  listed: boolean;
  projects: Project[];
  error: Error | null;
};

const NO_PROJECTS: Project[] = [];

type Options = {
  remoteNode: string;
  /** Whether the user is signed in, so the list can be read. */
  canFetch: boolean;
};

/**
 * The project a link opened the page in, or the one selected last. A link
 * is kept for the next visit only once the list shows the user sees it.
 */
function initialProject(): string {
  const linked = new URLSearchParams(window.location.search)
    .get(PROJECT_PARAM)
    ?.trim();
  return linked || getStoredProject() || DEFAULT_PROJECT_NAME;
}

/**
 * Reads the projects the user can see on the selected node and keeps the
 * selected one. On a node that lists no projects for the user, requests
 * name none.
 */
export function useProjectState({
  remoteNode,
  canFetch,
}: Options): ProjectContextValue {
  const client = useClient();
  const [project, setProject] = React.useState(initialProject);
  // The project selected last, for a link to a project the user cannot see.
  const [stored] = React.useState(getStoredProject);
  const [listing, setListing] = React.useState<Listing | null>(null);
  const [generation, setGeneration] = React.useState(0);

  React.useEffect(() => {
    if (!canFetch) return;
    let cancelled = false;
    const load = async () => {
      try {
        const response = await client.GET('/projects', {
          params: { query: { remoteNode } },
        });
        if (cancelled) return;
        // Only a local admin may list a remote node's projects, and a node
        // of an earlier version may list none. Requests there name no
        // project, which addresses the node's default project, and the
        // server-wide role decides, as the server checks it for a remote
        // node.
        const status = response.response.status;
        if (status === 404 || (status === 403 && remoteNode !== 'local')) {
          setListing({ remoteNode, listed: false, projects: [], error: null });
          return;
        }
        if (response.error || !response.data) {
          throw new Error(response.error?.message || 'Failed to load projects');
        }
        setListing({
          remoteNode,
          listed: true,
          projects: selectableProjects(response.data.projects),
          error: null,
        });
      } catch (error) {
        if (cancelled) return;
        // A failed reload keeps the projects read before for the node.
        setListing((previous) => ({
          remoteNode,
          listed: true,
          projects:
            previous?.remoteNode === remoteNode ? previous.projects : [],
          error:
            error instanceof Error
              ? error
              : new Error('Failed to load projects'),
        }));
      }
    };
    void load();
    return () => {
      cancelled = true;
    };
  }, [canFetch, client, generation, remoteNode]);

  // A sign-out drops the list, so the next user never sees it or its roles.
  if (!canFetch && listing !== null) setListing(null);
  const current = listing?.remoteNode === remoteNode ? listing : null;
  const projects = current?.projects ?? NO_PROJECTS;
  // Until the list answers, the requests address the linked or last
  // selected project. Once it does, a project the user cannot see gives way
  // to the one selected last, then to the first one.
  const selected =
    findProject(projects, project)?.name ??
    findProject(projects, stored)?.name ??
    projects[0]?.name ??
    project;

  const selectProject = React.useCallback((name: string) => {
    setProject(name);
    persistProject(name);
  }, []);
  const refresh = React.useCallback(() => {
    setGeneration((value) => value + 1);
  }, []);

  const listed = current?.listed ?? true;
  return React.useMemo(
    () => ({
      projects,
      loaded: !!current && !current.error,
      error: current?.error ?? null,
      project: listed ? selected : '',
      selectProject,
      refresh,
    }),
    [current, listed, projects, refresh, selectProject, selected]
  );
}
