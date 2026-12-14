// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

export const SKILLS_PATH = '/skills';

/** The page of the skill of a name. */
export function skillPath(name: string): string {
  return `${SKILLS_PATH}/${encodeURIComponent(name)}`;
}
