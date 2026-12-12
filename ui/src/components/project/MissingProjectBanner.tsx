// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle } from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import { ProjectState } from '@/api/v1/schema';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useProjectLabel, useProjects } from '@/contexts/ProjectContext';
import { useI18n } from '@/i18n/I18nProvider';
import { findProject } from '@/lib/project';

const PROJECTS_PATH = '/projects';

/**
 * Says that the DAG directory of the selected project is missing, so its
 * pages list no DAGs or wiki pages. Admins get a link to the projects page,
 * which lists the project as missing.
 */
export function MissingProjectBanner(): React.ReactElement | null {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const { pathname } = useLocation();
  const { enabled, projects, project } = useProjects();
  const label = useProjectLabel();
  const missing =
    enabled && findProject(projects, project)?.state === ProjectState.missing;
  if (!missing || pathname === PROJECTS_PATH) return null;

  return (
    <div
      role="status"
      className="flex items-center gap-2 border-b border-warning/30 bg-warning/10 px-4 py-1.5 text-sm text-warning"
    >
      <AlertTriangle className="h-4 w-4 shrink-0" />
      <span>
        {ts(
          'The DAG directory of {project} is missing, so it shows no DAGs or wiki pages and is not scheduled.',
          { project: label }
        )}{' '}
        {isAdmin ? (
          <Link to={PROJECTS_PATH} className="underline hover:no-underline">
            {ts('Open Projects')}
          </Link>
        ) : (
          ts('Ask an admin to restore its directory.')
        )}
      </span>
    </div>
  );
}
