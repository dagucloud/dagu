// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps, type UiSchema } from '@rjsf/utils';
import type { ReactElement } from 'react';
import { I18nText } from '@/i18n/I18nText';
import { PLAIN_OPTION, type FieldWarning } from './modelStep';

/**
 * A field of the Model section as its config renders it without the
 * section, for a step that takes no model connection. The section's own
 * frame already shows the field's errors.
 */
export function PlainField(props: FieldProps): ReactElement {
  const SchemaField = props.registry.fields.SchemaField!;
  const plain = getUiOptions(props.uiSchema)[PLAIN_OPTION] as
    | UiSchema
    | undefined;
  const nested = { ...props.errorSchema };
  delete nested.__errors;
  return <SchemaField {...props} uiSchema={plain ?? {}} errorSchema={nested} />;
}

/**
 * The warnings of a field, which block neither a save nor a run. id names
 * them for the `aria-describedby` of the field's control.
 */
export function FieldWarnings({
  id,
  warnings,
}: {
  id: string;
  warnings: FieldWarning[];
}): ReactElement | null {
  if (warnings.length === 0) {
    return null;
  }
  return (
    <div id={id} className="space-y-0.5">
      {warnings.map((warning) => (
        <p
          key={warning.text}
          className="whitespace-normal break-words text-xs text-warning"
        >
          <I18nText text={warning.text} values={warning.values} />
        </p>
      ))}
    </div>
  );
}
