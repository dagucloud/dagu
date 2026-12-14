// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

type SkillSummary = components['schemas']['SkillSummary'];

/** The key of a step's `with` that names its skills (Spec 090). */
export const SKILLS_PROPERTY = 'skills';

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
 * them: an empty list when the key is absent, and null when it is not a
 * list of names, which only the YAML editor edits.
 */
export function readStepSkills(withValue: unknown): string[] | null {
  const value =
    typeof withValue === 'object' && withValue !== null
      ? (withValue as Record<string, unknown>)[SKILLS_PROPERTY]
      : undefined;
  if (value === undefined || value === null) return [];
  if (
    !Array.isArray(value) ||
    !value.every((item): item is string => typeof item === 'string')
  ) {
    return null;
  }
  return value.map((name) => name.trim());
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
