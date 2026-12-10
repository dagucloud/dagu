// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The name rules of a project, as the server checks them, and the name the
 * create dialog suggests from a display name.
 *
 * @module pages/projects/projectName
 */

const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
const MAX_NAME_LENGTH = 64;
const DEVICE_NAME_PATTERN = /^(con|prn|aux|nul|com[0-9]|lpt[0-9])$/i;
const DEFAULT_NAME = 'default';
/** The most characters a display name holds. */
export const MAX_DISPLAY_NAME_LENGTH = 200;

/** Why a name may not name a new project, as a message and its values. */
export type NameProblem =
  | { message: 'empty' }
  | { message: 'pattern' }
  | { message: 'device'; name: string }
  | { message: 'reserved' }
  | { message: 'taken'; name: string };

/**
 * Returns why name may not name a new project, or null when it may. taken
 * holds the names of the projects that exist, compared without regard to
 * case as the server compares them.
 */
export function nameProblem(
  name: string,
  taken: readonly string[]
): NameProblem | null {
  if (name === '') return { message: 'empty' };
  if (!NAME_PATTERN.test(name)) return { message: 'pattern' };
  if (DEVICE_NAME_PATTERN.test(name)) return { message: 'device', name };
  if (name.toLowerCase() === DEFAULT_NAME) return { message: 'reserved' };
  const lower = name.toLowerCase();
  const existing = taken.find((other) => other.toLowerCase() === lower);
  if (existing !== undefined) return { message: 'taken', name: existing };
  return null;
}

/**
 * Reports whether a display name holds more characters than the server
 * takes. It counts code points, as the server does.
 */
export function displayNameTooLong(displayName: string): boolean {
  return [...displayName].length > MAX_DISPLAY_NAME_LENGTH;
}

/**
 * Suggests a name for a project from its display name: its ASCII letters
 * and digits in lower case, with a "-" for each run of other characters.
 * Accents are dropped, so "Café" gives "cafe". A name the rules refuse or
 * that is taken gets a suffix. It returns '' when the display name has no
 * ASCII letter or digit, since no name can be made from it.
 */
export function suggestProjectName(
  displayName: string,
  taken: readonly string[]
): string {
  const base = displayName
    .normalize('NFKD')
    .replace(/\p{M}/gu, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+/, '')
    .slice(0, MAX_NAME_LENGTH)
    .replace(/-+$/, '');
  if (base === '') return '';
  const stem = nameProblem(base, []) === null ? base : `${base}-project`;
  for (let n = 1; ; n++) {
    const suffix = n === 1 ? '' : `-${n}`;
    const candidate =
      stem.slice(0, MAX_NAME_LENGTH - suffix.length).replace(/-+$/, '') +
      suffix;
    if (nameProblem(candidate, taken) === null) return candidate;
  }
}
