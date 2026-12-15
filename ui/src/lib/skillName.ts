// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The longest skill name, in characters (Spec 096 The format). */
export const SKILL_NAME_MAX = 64;

/**
 * The name rule of Spec 096 without its length: lower case letters and
 * digits, in groups that single hyphens join.
 */
const SKILL_NAME_PATTERN = /^[\p{Ll}\p{Nd}]+(?:-[\p{Ll}\p{Nd}]+)*$/u;

/** Why name breaks the name rule of Spec 096, or null when it follows it. */
export function skillNameProblem(name: string): 'length' | 'charset' | null {
  if ([...name].length > SKILL_NAME_MAX) return 'length';
  return SKILL_NAME_PATTERN.test(name) ? null : 'charset';
}
