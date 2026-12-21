// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { namespaceLink } from '@/lib/namespace';

export const SKILLS_PATH = '/skills';

/**
 * The page of the skill of a name. A namespace names the skill's namespace, so
 * that the address never opens the skill of the same name in another one.
 */
export function skillPath(name: string, namespace = ''): string {
  return namespaceLink(`${SKILLS_PATH}/${encodeURIComponent(name)}`, namespace);
}

/** The list of the skills of a namespace, or of the selected one. */
export function skillsPath(namespace = ''): string {
  return namespaceLink(SKILLS_PATH, namespace);
}
