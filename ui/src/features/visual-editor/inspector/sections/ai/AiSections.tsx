// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo, type ReactElement } from 'react';
import { I18nText } from '@/i18n/I18nText';
import type { ValidationIssue } from '../../../contracts';
import { FieldIssues } from '../../FieldIssues';
import { isPlainObject } from '../../paramsForm';
import { Section } from '../../Section';
import { getActionWithSchema } from '../../withSchema';
import {
  OtherKeys,
  ParametersSection,
  type ParametersSectionProps,
} from '../Parameters';
import { SkillsSection } from '../skills/SkillsSection';
import { OutputSection } from './OutputSection';
import {
  aiSectionIssues,
  aiSections,
  issueCount,
  type AiAction,
  type AiSectionId,
} from './sections';

export interface AiSectionsProps extends Omit<ParametersSectionProps, 'keys'> {
  action: AiAction;
  /** A new value for a section opens it, so that a field in it can take focus. */
  revealKey(section: AiSectionId): number | undefined;
}

/**
 * The form of an AI step in the sections of its action (`aiSections`).
 * Each section edits its keys of `with` with a form of its own, Skills
 * picks the skills of the namespace, and Output edits the step key
 * `output_schema`. The keys of `with` that the schema
 * lacks follow the sections, read-only. Without a schema of the action,
 * the form is one Parameters section.
 */
export function AiSections({
  action,
  revealKey,
  ...props
}: AiSectionsProps): ReactElement {
  const { step, fieldIssues, schema, customActions } = props;
  const known = useMemo(
    () =>
      Object.keys(
        getActionWithSchema(schema, action, customActions)?.properties ?? {}
      ),
    [schema, action, customActions]
  );
  const issues = useMemo(
    () => aiSectionIssues(action, fieldIssues),
    [action, fieldIssues]
  );

  if (known.length === 0) {
    return (
      <Section
        title={<I18nText text="Parameters" />}
        count={issueCount(fieldIssues)}
      >
        <ParametersSection {...props} />
      </Section>
    );
  }

  const other = isPlainObject(step.value.with)
    ? Object.entries(step.value.with).filter(([key]) => !known.includes(key))
    : [];
  const otherIssues = Object.values(issues.other).flat();
  return (
    <>
      {aiSections(action).map((section) => {
        const own: Record<string, ValidationIssue[]> =
          issues.sections[section.id] ?? {};
        return (
          <Section
            key={section.id}
            title={<I18nText text={section.title} />}
            count={issueCount(own)}
            revealKey={revealKey(section.id)}
          >
            {section.id === 'output' ? (
              <OutputSection {...props} fieldIssues={own} />
            ) : section.id === 'skills' ? (
              <SkillsSection {...props} fieldIssues={own} />
            ) : (
              // The issues of `with` itself are the Prompt's, so its box
              // takes their focus.
              <div
                data-field-path={section.id === 'prompt' ? 'with' : undefined}
              >
                <ParametersSection
                  {...props}
                  fieldIssues={own}
                  keys={section.keys}
                />
              </div>
            )}
          </Section>
        );
      })}
      {(other.length > 0 || otherIssues.length > 0) && (
        <div className="space-y-1 border-b border-border px-3 py-2">
          <OtherKeys entries={other} />
          <FieldIssues issues={otherIssues} />
        </div>
      )}
    </>
  );
}
