// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useId, useMemo, useState, type ReactElement } from 'react';
import { stringify } from 'yaml';
import { Switch } from '@/components/ui/switch';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { parseDocumentAsServer, stepFieldShared } from '../../../doc';
import { FieldIssues } from '../../FieldIssues';
import { sameValue } from '../../formDiff';
import { issuesUnder } from '../../issues';
import { MonacoField } from '../../MonacoField';
import { isPlainObject } from '../../paramsForm';
import type { SectionProps } from '../../types';
import { OUTPUT_SCHEMA_KEY } from './sections';

/** Lines that the schema editor shows. */
const SCHEMA_LINES = 10;

/**
 * What the switch writes: a closed schema with one text property, which
 * both chat.completion and agent.run take.
 */
const STARTER_SCHEMA = {
  type: 'object',
  properties: { answer: { type: 'string' } },
  additionalProperties: false,
} as const;

/** A syntax error of the schema text, at its line and column when known. */
interface SchemaError {
  message: string;
  line?: number;
  column?: number;
}

/** The schema of the editor's text: one YAML mapping, or its error. */
function parseSchemaText(
  text: string
): { value: Record<string, unknown> } | { error: SchemaError } {
  const doc = parseDocumentAsServer(text);
  const [first] = doc.errors;
  if (first) {
    const position = first.linePos?.[0];
    return {
      error: {
        message: first.message.split('\n')[0]!,
        line: position?.line,
        column: position?.col,
      },
    };
  }
  const value: unknown = doc.toJS();
  return isPlainObject(value)
    ? { value }
    : { error: { message: 'The output format must be a YAML mapping.' } };
}

export interface OutputSectionProps extends SectionProps {
  /** The text of the DAG, whose YAML nodes tell what the form can edit. */
  docText?: string;
}

/**
 * The step key `output_schema` of an AI step: a switch adds a schema or
 * removes it, and the schema is YAML in a code field that writes it whole
 * on blur. A text with a syntax error shows the error and writes nothing.
 * A schema that is not a mapping, or that shares YAML nodes, is edited in
 * YAML.
 */
export function OutputSection({
  step,
  readOnly,
  onEdit,
  fieldIssues,
  docText,
}: OutputSectionProps): ReactElement {
  const { ts } = useI18n();
  const switchId = useId();
  const schema = step.value[OUTPUT_SCHEMA_KEY];
  const on = schema !== undefined && schema !== null;
  const shared = useMemo(
    () =>
      docText !== undefined &&
      stepFieldShared(docText, step.key, [OUTPUT_SCHEMA_KEY]),
    [docText, step.key]
  );
  const editable = isPlainObject(schema) && !shared;
  const text = useMemo(
    () => (editable ? stringify(schema).trimEnd() : ''),
    [editable, schema]
  );
  const [error, setError] = useState<SchemaError | null>(null);
  const write = (value: unknown) =>
    onEdit({
      kind: 'setStepField',
      step: step.key,
      path: [OUTPUT_SCHEMA_KEY],
      value,
    });

  return (
    <div className="space-y-2" data-field-path={OUTPUT_SCHEMA_KEY}>
      <div className="flex items-center justify-between gap-2">
        <label
          htmlFor={switchId}
          className="text-xs font-medium text-muted-foreground"
        >
          <I18nText text="Require a specific output format" />
        </label>
        <Switch
          id={switchId}
          checked={on}
          disabled={readOnly || (on && !editable)}
          onCheckedChange={(checked) => {
            setError(null);
            write(checked ? STARTER_SCHEMA : undefined);
          }}
        />
      </div>
      <p className="text-[11px] text-muted-foreground">
        <I18nText text="The answer takes the shape of a JSON schema, written as YAML." />
      </p>
      {on && editable && (
        <div className="space-y-1">
          <MonacoField
            value={text}
            language="yaml"
            lines={SCHEMA_LINES}
            readOnly={readOnly}
            ariaLabel={ts('Output format')}
            onChange={() => setError(null)}
            onCommit={(next) => {
              const check = parseSchemaText(next);
              if ('error' in check) {
                setError(check.error);
              } else if (!sameValue(check.value, schema)) {
                write(check.value);
              }
            }}
          />
          {error && (
            <p role="alert" className="text-xs text-destructive">
              {error.line !== undefined
                ? ts('Line {line}, column {column}: {message}', {
                    line: error.line,
                    column: error.column ?? 1,
                    message: ts(error.message),
                  })
                : ts(error.message)}
            </p>
          )}
        </div>
      )}
      {on && !editable && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Edit this in YAML" />
        </p>
      )}
      <FieldIssues issues={issuesUnder(fieldIssues, OUTPUT_SCHEMA_KEY)} />
    </div>
  );
}
