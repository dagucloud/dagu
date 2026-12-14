// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useId, useMemo, useState, type ReactElement } from 'react';
import { isAlias, isMap, isNode, stringify, visit } from 'yaml';
import { Switch } from '@/components/ui/switch';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import {
  parseDocumentAsServer,
  stepFieldShared,
  stepFieldYaml,
} from '../../../doc';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { MonacoField } from '../../MonacoField';
import { isPlainObject } from '../../paramsForm';
import type { SectionProps } from '../../types';
import { OUTPUT_SCHEMA_KEY } from './sections';

/** Lines that the schema editor shows. */
const SCHEMA_LINES = 10;

/**
 * What the switch writes: a closed schema with one required text property,
 * which chat.completion and both agent providers take.
 */
const STARTER_SCHEMA = {
  type: 'object',
  properties: { answer: { type: 'string' } },
  required: ['answer'],
  additionalProperties: false,
} as const;

/** A syntax error of the schema text, at its line and column when known. */
interface SchemaError {
  message: string;
  line?: number;
  column?: number;
}

/**
 * The error of the editor's text, or null when it is one YAML mapping
 * without anchors or aliases, which would reach outside the field.
 */
function schemaTextError(text: string): SchemaError | null {
  const doc = parseDocumentAsServer(text);
  const [first] = doc.errors;
  if (first) {
    const position = first.linePos?.[0];
    return {
      message: first.message.split('\n')[0]!,
      line: position?.line,
      column: position?.col,
    };
  }
  if (!isMap(doc.contents)) {
    return { message: 'The output format must be a YAML mapping.' };
  }
  let shares = false;
  visit(doc.contents, (_, node) => {
    if (isAlias(node) || (isNode(node) && node.anchor !== undefined)) {
      shares = true;
      return visit.BREAK;
    }
  });
  return shares
    ? { message: 'Edit the anchors and aliases of the output format in YAML.' }
    : null;
}

export interface OutputSectionProps extends SectionProps {
  /** The text of the DAG, whose YAML nodes tell what the form can edit. */
  docText?: string;
}

/**
 * The step key `output_schema` of an AI step: a switch adds a schema or
 * removes it, and the schema is YAML in a code field that writes its text,
 * comments included, on blur. A text with an error shows the error and
 * writes nothing. A schema that is not a mapping, and a step that shares
 * YAML nodes, are edited in YAML.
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
  const text = useMemo(() => {
    if (!editable) return '';
    const source =
      docText === undefined
        ? undefined
        : stepFieldYaml(docText, step.key, [OUTPUT_SCHEMA_KEY]);
    return source ?? stringify(schema).trimEnd();
  }, [editable, docText, step.key, schema]);
  // The error of a commit of the field, while the field shows the text
  // that it replaced: an undo or another edit of the schema clears it.
  const [failure, setFailure] = useState<{
    text: string;
    error: SchemaError;
  } | null>(null);
  const error = failure?.text === text ? failure.error : null;
  const write = (value: unknown) =>
    onEdit({
      kind: 'setStepField',
      step: step.key,
      path: [OUTPUT_SCHEMA_KEY],
      value,
    });

  // The field path names the code field when it shows, so that an issue
  // inside the schema focuses it.
  return (
    <div className="space-y-2">
      <div
        className="flex items-center justify-between gap-2"
        data-field-path={on && editable ? undefined : OUTPUT_SCHEMA_KEY}
      >
        <label
          htmlFor={switchId}
          className="text-xs font-medium text-muted-foreground"
        >
          <I18nText text="Require a specific output format" />
        </label>
        <Switch
          id={switchId}
          checked={on}
          disabled={readOnly || shared || (on && !editable)}
          onCheckedChange={(checked) => {
            setFailure(null);
            write(checked ? STARTER_SCHEMA : undefined);
          }}
        />
      </div>
      <p className="text-[11px] text-muted-foreground">
        <I18nText text="The answer takes the shape of a JSON schema, written as YAML." />
      </p>
      {on && editable && (
        <div className="space-y-1" data-field-path={OUTPUT_SCHEMA_KEY}>
          <MonacoField
            value={text}
            language="yaml"
            lines={SCHEMA_LINES}
            readOnly={readOnly}
            ariaLabel={ts('Output format')}
            onChange={() => setFailure(null)}
            onCommit={(next) => {
              const nextError = schemaTextError(next);
              setFailure(nextError && { text, error: nextError });
              if (!nextError) {
                onEdit({
                  kind: 'setStepFieldYaml',
                  step: step.key,
                  path: [OUTPUT_SCHEMA_KEY],
                  yaml: next,
                });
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
      {(shared || (on && !editable)) && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Edit this in YAML" />
        </p>
      )}
      <FieldIssues issues={issuesUnder(fieldIssues, OUTPUT_SCHEMA_KEY)} />
    </div>
  );
}
