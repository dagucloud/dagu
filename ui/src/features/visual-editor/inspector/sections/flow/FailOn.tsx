// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import { Switch } from '@/components/ui/switch';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { readFailOn } from '../../../canvas/conditions';
import { isRecord } from '../../../record';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import type { SectionProps } from '../../types';

const LABEL = 'Fail when the command succeeds';

/**
 * The switch of `fail_on.exit_code`, which takes only 0. On, it writes
 * `exit_code: 0`; off, it removes the key, and `fail_on` with it when no
 * other key is left. Output patterns are edited in the YAML.
 */
export function FailOn({
  step,
  readOnly,
  onEdit,
  fieldIssues,
}: SectionProps): ReactElement {
  const { ts } = useI18n();
  const value = step.value.fail_on;
  const toggle = (checked: boolean) =>
    onEdit(
      // A value that is not a map has no key to set, so a map replaces it.
      checked && value !== undefined && !isRecord(value)
        ? {
            kind: 'setStepField',
            step: step.key,
            path: ['fail_on'],
            value: { exit_code: 0 },
          }
        : {
            kind: 'setStepField',
            step: step.key,
            path: ['fail_on', 'exit_code'],
            value: checked ? 0 : undefined,
          }
    );
  return (
    <div className="space-y-1" data-field-path="fail_on">
      <label className="flex items-center justify-between gap-2 text-xs">
        <I18nText text={LABEL} />
        <Switch
          aria-label={ts(LABEL)}
          checked={readFailOn(value)?.success === true}
          disabled={readOnly}
          onCheckedChange={toggle}
        />
      </label>
      <FieldIssues issues={issuesUnder(fieldIssues, 'fail_on')} />
    </div>
  );
}
