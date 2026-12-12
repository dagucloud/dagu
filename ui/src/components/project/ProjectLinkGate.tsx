// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import { useLocation, type Location } from 'react-router-dom';
import { NotFoundState } from '@/components/PageStates';
import { useProjectLabel, useProjects } from '@/contexts/ProjectContext';
import { useI18n } from '@/i18n/I18nProvider';
import {
  findProject,
  PROJECT_PARAM,
  projectLink,
  projectResourceList,
} from '@/lib/project';

/**
 * Stands in for the page of one resource of a project whose link names a
 * project the user cannot see, the same for one that does not exist. The
 * selection stays, and the page never shows the resource of the same name
 * in the selected project, which the user could run by mistake. A list page
 * shows the selected project's list.
 */
export function ProjectLinkGate({
  location,
  children,
}: {
  /** The location of the page; the router's when unset. */
  location?: Location;
  children: ReactNode;
}): ReactNode {
  const routerLocation = useLocation();
  const { pathname, search } = location ?? routerLocation;
  const { enabled, loaded, error, projects, project } = useProjects();
  const shown = useProjectLabel();
  const { t, ts } = useI18n();
  const linked = new URLSearchParams(search).get(PROJECT_PARAM)?.trim() ?? '';
  const list = projectResourceList(pathname);
  if (!enabled || !linked || !list) return children;
  // A failed reload keeps the list read before. Without any list, the page
  // waits for it; when it failed, the requests name the linked project, and
  // the server answers for one the user cannot see as for a missing one.
  if (projects.length === 0 && !loaded) return error ? children : null;
  if (findProject(projects, linked)) return children;
  return (
    <NotFoundState
      title={ts('Project not found')}
      description={t('common.projectNotFound', { project: linked })}
      // A user with no role in any project has no list to open.
      action={
        projects.length > 0
          ? {
              to: projectLink(list, project),
              label: ts('Open {project}', { project: shown }),
            }
          : undefined
      }
    />
  );
}
