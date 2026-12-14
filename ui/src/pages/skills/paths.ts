// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { projectLink } from '@/lib/project';

export const SKILLS_PATH = '/skills';

/**
 * The page of the skill of a name. A project names the skill's project, so
 * that the address never opens the skill of the same name in another one.
 */
export function skillPath(name: string, project = ''): string {
  return projectLink(`${SKILLS_PATH}/${encodeURIComponent(name)}`, project);
}

/** The list of the skills of a project, or of the selected one. */
export function skillsPath(project = ''): string {
  return projectLink(SKILLS_PATH, project);
}
