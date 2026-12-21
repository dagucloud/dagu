// Copyright The Dagu Authors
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
  enabled: boolean;
  projects: Project[];
  error: Error | null;
};

const NO_PROJECTS: Project[] = [];

type Options = {
  /** Whether the server that serves the page has projects on. */
  enabled: boolean;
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

/** The list of a remote node of a release with projects, which names it so. */
function legacyListing(data: object): Project[] {
  return (data as { projects?: Project[] }).projects ?? [];
}

/**
 * Reads the projects the user can see on the selected node and keeps the
 * selected one. A node that answers that projects are off turns them off
 * for the page, which then works with workspaces.
 */
export function useProjectState({
  enabled,
  remoteNode,
  canFetch,
}: Options): ProjectContextValue {
  const client = useClient();
  const [project, setProject] = React.useState(() =>
    enabled ? initialProject() : ''
  );
  // The project selected last, for a link to a project the user cannot see.
  const [stored] = React.useState(() => (enabled ? getStoredProject() : ''));
  const [listing, setListing] = React.useState<Listing | null>(null);
  const [generation, setGeneration] = React.useState(0);

  React.useEffect(() => {
    if (!enabled || !canFetch) return;
    let cancelled = false;
    const load = async () => {
      try {
        const response = await client.GET('/namespaces', {
          params: { query: { remoteNode } },
        });
        if (cancelled) return;
        // Only a local admin may list a remote node's projects. For anyone
        // else the page works there as without projects: requests name none,
        // which addresses the node's default project, and the server-wide
        // role decides, as the server checks it for a remote node.
        const status = response.response.status;
        if (status === 404 || (status === 403 && remoteNode !== 'local')) {
          setListing({ remoteNode, enabled: false, projects: [], error: null });
          return;
        }
        if (response.error || !response.data) {
          throw new Error(response.error?.message || 'Failed to load projects');
        }
        setListing({
          remoteNode,
          enabled: true,
          projects: selectableProjects(
            response.data.namespaces ?? legacyListing(response.data)
          ),
          error: null,
        });
      } catch (error) {
        if (cancelled) return;
        // A failed reload keeps the projects read before for the node.
        setListing((previous) => ({
          remoteNode,
          enabled: true,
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
  }, [canFetch, client, enabled, generation, remoteNode]);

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

  const on = enabled && (current?.enabled ?? true);
  return React.useMemo(
    () => ({
      enabled: on,
      projects,
      loaded: !!current && !current.error,
      error: current?.error ?? null,
      project: on ? selected : '',
      selectProject,
      refresh,
    }),
    [current, on, projects, refresh, selectProject, selected]
  );
}
