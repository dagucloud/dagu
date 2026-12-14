// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { trimPattern } from './builtin';

type SkillSummary = components['schemas']['SkillSummary'];

/** The key of a step's `with` that names its skills (Spec 090). */
export const SKILLS_PROPERTY = 'skills';

/** The most distinct skills that a step can name (Spec 090 Skill list). */
export const MAX_STEP_SKILLS = 20;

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

/** A skill that the editor offers, from the list of `GET /skills`. */
export interface SkillChoice {
  name: string;
  description: string;
  /**
   * False for a skill with an error, which the server refuses: a step that
   * names it fails validation.
   */
  usable: boolean;
  /** Why the server refuses the skill; empty for a usable skill. */
  reason: string;
}

/**
 * The skill names of `with.skills` of a step, trimmed as the loader trims
 * them (`trimPattern`): an empty list when `with` or the key is absent,
 * and null when it is not a list of names, `null` included, or `with` is
 * not a map, which only the YAML editor edits.
 */
export function readStepSkills(withValue: unknown): string[] | null {
  if (withValue === undefined || withValue === null) return [];
  if (typeof withValue !== 'object' || Array.isArray(withValue)) return null;
  if (!Object.prototype.hasOwnProperty.call(withValue, SKILLS_PROPERTY)) {
    return [];
  }
  const value = (withValue as Record<string, unknown>)[SKILLS_PROPERTY];
  if (
    !Array.isArray(value) ||
    !value.every((item): item is string => typeof item === 'string')
  ) {
    return null;
  }
  return value.map(trimPattern);
}

/** The choices of a list of skills: a skill with an error stays, unusable. */
export function skillChoices(skills: readonly SkillSummary[]): SkillChoice[] {
  return skills.map((skill) => ({
    name: skill.name,
    description: skill.description,
    usable: skill.valid,
    reason: skill.valid ? '' : (skill.errors[0]?.message ?? ''),
  }));
}
