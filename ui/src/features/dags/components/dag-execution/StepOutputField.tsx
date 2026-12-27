// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Textarea } from '@/components/ui/textarea';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import type { SettableOutput } from './useSettableOutputs';

type Props = {
  output: SettableOutput;
  value: string;
  /** Whether something reads the output and would find no value. */
  missing: boolean;
  /** Whether the value must be valid JSON and is not. */
  invalid: boolean;
  onChange: (value: string) => void;
  /** Enter, which confirms as in the rest of the dialog. Shift+Enter breaks the line. */
  onEnter: () => void;
  ref?: React.Ref<HTMLTextAreaElement>;
};

/** The field for the value of one output of a step. */
export function StepOutputField({
  output,
  value,
  missing,
  invalid,
  onChange,
  onEnter,
  ref,
}: Props) {
  const { ts } = useI18n();
  const id = React.useId();
  const readers = [
    ...output.readBy,
    ...(output.workflowOutput ? [ts('workflow outputs')] : []),
  ].join(', ');

  const handleKeyDown = (e: React.KeyboardEvent) => {
    // Enter also confirms the text of an input method.
    if (
      e.key !== 'Enter' ||
      e.shiftKey ||
      e.nativeEvent.isComposing ||
      e.keyCode === 229
    )
      return;
    e.preventDefault();
    onEnter();
  };

  return (
    <div>
      <label htmlFor={id} className="mb-1 block font-mono text-sm">
        {output.name}
      </label>
      <Textarea
        ref={ref}
        id={id}
        rows={1}
        className="field-sizing-content max-h-40 min-h-0 overflow-y-auto py-1.5 font-mono"
        value={value}
        placeholder={
          output.stored && output.value === undefined
            ? ts('The stored value is kept')
            : undefined
        }
        spellCheck={false}
        aria-invalid={invalid}
        aria-describedby={`${id}-hint`}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={handleKeyDown}
      />
      <p
        id={`${id}-hint`}
        className={cn(
          'mt-1 break-words text-xs text-muted-foreground',
          missing && 'text-warning',
          invalid && 'text-error'
        )}
      >
        {invalid ? (
          <I18nText text={'Not valid JSON'} />
        ) : missing ? (
          <I18nText
            text={'Read by {readers}. No value yet.'}
            values={{ readers }}
          />
        ) : (
          readers && (
            <I18nText text={'Read by {readers}'} values={{ readers }} />
          )
        )}
      </p>
    </div>
  );
}
