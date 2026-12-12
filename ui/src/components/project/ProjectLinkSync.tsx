// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import { useProjects } from '@/contexts/ProjectContext';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useI18n } from '@/i18n/I18nProvider';
import {
  findProject,
  PROJECT_PARAM,
  showsProjectResource,
} from '@/lib/project';

/**
 * Selects the project that the URL names with ?project=, so that a link to a
 * page of a project opens it there. A project the user cannot see leaves the
 * selection and says so. The URL of a page of one resource of a project
 * names the project shown, so that a copied address opens that resource and
 * not one of the same name in the reader's project.
 */
export function ProjectLinkSync(): null {
  const [searchParams] = useSearchParams();
  const linked = searchParams.get(PROJECT_PARAM)?.trim() ?? '';
  const { enabled, loaded, projects, project, selectProject } = useProjects();
  const location = useLocation();
  const navigate = useNavigate();
  const { showToast } = useSimpleToast();
  const { t } = useI18n();
  // The link handled last, so that each link selects or reports once.
  const handled = React.useRef('');

  React.useEffect(() => {
    if (!linked) {
      handled.current = '';
      return;
    }
    if (!enabled || !loaded || handled.current === linked) return;
    handled.current = linked;
    const match = findProject(projects, linked);
    if (match) {
      // Selecting keeps the project for the next visit too. The address of
      // the project shown names it already.
      if (match.name !== project) selectProject(match.name);
      return;
    }
    showToast(t('common.projectNotFound', { project: linked }), {
      variant: 'error',
    });
  }, [enabled, linked, loaded, project, projects, selectProject, showToast, t]);

  // A link's project, when the user can see it, decides; the effect above
  // selects it.
  const unnamed =
    enabled &&
    loaded &&
    !!project &&
    showsProjectResource(location.pathname) &&
    linked.toLowerCase() !== project.toLowerCase() &&
    !findProject(projects, linked);
  React.useEffect(() => {
    if (!unnamed) return;
    const query = new URLSearchParams(location.search);
    query.set(PROJECT_PARAM, project);
    // The state keeps a page opened over another, as a run over a list.
    navigate(
      { pathname: location.pathname, search: `?${query}`, hash: location.hash },
      { replace: true, state: location.state }
    );
  }, [location, navigate, project, unnamed]);

  return null;
}
