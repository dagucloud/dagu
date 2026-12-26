// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { SandboxHostSettingSourceKind } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { isAnswerLost, isNotTaken } from './hosts';
import { sandboxesQuery } from './paths';
import {
  type HostSettings,
  type HostSettingSource,
  type HostSettingValues,
  NUMBER_UNITS,
  type NumberKey,
  setByConfig,
} from './settings';

type Key = keyof HostSettingValues;
type Translate = ReturnType<typeof useI18n>['ts'];

const NUMBER_KEYS = Object.keys(NUMBER_UNITS) as NumberKey[];
const KEYS: Key[] = [...NUMBER_KEYS, 'defaultImage'];

/** The keys whose values the dialog shows in GiB. */
const IN_GIB = new Set<Key>([
  'maxMemory',
  'maxDisk',
  'defaultMemory',
  'defaultDisk',
]);

/** What a field says of a text that its setting does not take. */
const INVALID: Record<NumberKey, string> = {
  maxMemory: 'Enter a size in GiB, such as 16 or 0.5.',
  maxCpus: 'Enter a whole number, such as 8, or 0 for no limit.',
  maxDisk: 'Enter a size in GiB, such as 16 or 0.5.',
  keepUnused: 'Enter a whole number of days, such as 14, or 0 for never.',
  defaultCpus: 'Enter a whole number, such as 2.',
  defaultMemory: 'Enter a size in GiB, such as 16 or 0.5.',
  defaultDisk: 'Enter a size in GiB, such as 16 or 0.5.',
};

/** The source of the value of the setting key. */
function sourceOf(settings: HostSettings, key: Key): HostSettingSource {
  return settings[key].source;
}

/**
 * The value of the field of key: the value when the UI or the configuration
 * sets it, where an absent one is 0 for no limit or never, and undefined
 * for the built-in default.
 */
function fieldValue(
  settings: HostSettings,
  key: NumberKey
): number | undefined {
  if (sourceOf(settings, key).kind === SandboxHostSettingSourceKind.default) {
    return undefined;
  }
  return settings[key].value ?? 0;
}

/** The text of the field of key, empty for the built-in default. */
function fieldText(settings: HostSettings, key: Key): string {
  if (key === 'defaultImage') {
    return sourceOf(settings, key).kind === SandboxHostSettingSourceKind.default
      ? ''
      : settings.defaultImage.value;
  }
  const value = fieldValue(settings, key);
  return value === undefined ? '' : NUMBER_UNITS[key].show(value);
}

/**
 * Sets the settings of the sandboxes of a host that its configuration does
 * not set, in three groups: the limits of all its sandboxes together, what
 * a new sandbox gets for a setting that its DAG leaves out, and the days
 * after which Dagu deletes an unused sandbox. Each field says its default
 * on the host, or where the configuration sets it, which makes it
 * read-only. An empty field returns its setting to the default. A save
 * sends every field at once, which applies at once. A field that a person
 * did not change keeps the value of the host, also one that it shows
 * rounded. When the answer of the worker was lost, the dialog says that
 * the outcome is unknown and calls onUnknown, which reads the settings
 * again.
 */
export function SettingsDialog({
  remoteNode,
  host,
  hostName,
  settings,
  onClose,
  onSaved,
  onUnknown,
}: {
  remoteNode: string;
  /** The ID of the host of a worker; empty for the server's. */
  host: string;
  /** The name of the host where the page shows more than one. */
  hostName?: string;
  settings: HostSettings;
  onClose: () => void;
  onSaved: (settings: HostSettings) => void;
  onUnknown: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [shown] = React.useState(
    () =>
      Object.fromEntries(
        KEYS.map((key) => [key, fieldText(settings, key)])
      ) as Record<Key, string>
  );
  const [texts, setTexts] = React.useState(shown);
  const [submitted, setSubmitted] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  const editable = (key: Key) => !setByConfig(sourceOf(settings, key));
  const numbers = Object.fromEntries(
    NUMBER_KEYS.map((key) => [
      key,
      texts[key] === shown[key]
        ? fieldValue(settings, key)
        : NUMBER_UNITS[key].read(texts[key]),
    ])
  ) as Record<NumberKey, number | undefined>;
  const invalid = (key: NumberKey) =>
    editable(key) && Number.isNaN(numbers[key]);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setSubmitted(true);
    if (saving || NUMBER_KEYS.some(invalid)) return;
    const body: HostSettingValues = {};
    for (const key of NUMBER_KEYS) {
      if (editable(key) && numbers[key] !== undefined) {
        body[key] = numbers[key];
      }
    }
    const image = texts.defaultImage.trim();
    if (editable('defaultImage') && image) body.defaultImage = image;
    setSaving(true);
    setError(null);
    try {
      const {
        data,
        error: apiError,
        response,
      } = await client.PUT('/sandboxes/settings', {
        params: { query: sandboxesQuery(remoteNode, host) },
        body,
      });
      if (data) {
        onSaved(data);
        return;
      }
      if (isAnswerLost(apiError)) {
        setError(
          ts(
            'The answer of the worker was lost, so whether the settings changed is unknown. The page now shows what the host has.'
          )
        );
        onUnknown();
        return;
      }
      const reason = getQueryErrorMessage(apiError, ts('The request failed.'));
      setError(
        host && isNotTaken(apiError, response.status)
          ? ts('Nothing changed on the host: {reason}', { reason })
          : reason
      );
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
    } finally {
      setSaving(false);
    }
  };

  const field = (key: Key, label: string, wide = false) => (
    <SettingField
      label={label}
      unit={IN_GIB.has(key) ? 'GiB' : key === 'keepUnused' ? ts('days') : ''}
      hint={hintOf(ts, settings, key)}
      readOnly={!editable(key)}
      text={texts[key]}
      placeholder={placeholderOf(settings, key)}
      invalidText={
        key !== 'defaultImage' && submitted && invalid(key)
          ? ts(INVALID[key])
          : ''
      }
      wide={wide}
      onChange={(text) => setTexts((current) => ({ ...current, [key]: text }))}
    />
  );

  return (
    <Dialog open onOpenChange={(next) => !next && !saving && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <form
          onSubmit={(event) => void submit(event)}
          className="min-w-0 space-y-5 text-sm"
          noValidate
        >
          <DialogHeader>
            <DialogTitle>{ts('Sandbox settings')}</DialogTitle>
            <DialogDescription>
              {hostName
                ? ts(
                    'For the sandboxes of the host {host}. Saving applies them at once. An empty field takes its default.',
                    { host: hostName }
                  )
                : ts(
                    'For the sandboxes of this host. Saving applies them at once. An empty field takes its default.'
                  )}
            </DialogDescription>
          </DialogHeader>
          <fieldset className="space-y-2" disabled={saving}>
            <legend className="mb-1 font-medium">
              {ts('All sandboxes together')}
            </legend>
            <p className="text-xs text-muted-foreground">
              {ts(
                'Memory and CPUs count the sandboxes that run at once; disk counts every image and sandbox. A lower limit stops nothing that runs.'
              )}
            </p>
            <div className="grid grid-cols-3 gap-3">
              {field('maxMemory', ts('Memory'))}
              {field('maxCpus', ts('CPUs'))}
              {field('maxDisk', ts('Disk'))}
            </div>
          </fieldset>
          <fieldset className="space-y-2" disabled={saving}>
            <legend className="mb-1 font-medium">{ts('New sandboxes')}</legend>
            <p className="text-xs text-muted-foreground">
              {ts(
                'What a new sandbox gets when its DAG leaves a setting out. A sandbox that exists keeps its own.'
              )}
            </p>
            {field('defaultImage', ts('Image'), true)}
            <div className="grid grid-cols-3 gap-3">
              {field('defaultCpus', ts('CPUs'))}
              {field('defaultMemory', ts('Memory'))}
              {field('defaultDisk', ts('Disk'))}
            </div>
          </fieldset>
          <fieldset className="space-y-2" disabled={saving}>
            <legend className="mb-1 font-medium">{ts('Deletion')}</legend>
            <div className="grid grid-cols-3 gap-3">
              <div className="col-span-3 sm:col-span-2">
                {field('keepUnused', ts('Delete an unused sandbox after'))}
              </div>
            </div>
          </fieldset>
          {error && (
            <p role="alert" className="text-xs text-destructive">
              {error}
            </p>
          )}
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              disabled={saving}
              onClick={onClose}
            >
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={saving}>
              {ts('Save')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** The default of key on the host as a field writes it, or ''. */
function placeholderOf(settings: HostSettings, key: Key): string {
  if (key === 'defaultImage') return settings.defaultImage.default;
  const value = settings[key].default;
  return value === undefined ? '' : NUMBER_UNITS[key].show(value);
}

/**
 * What the field of key says under it: where the configuration sets its
 * value, or else its default on the host.
 */
function hintOf(ts: Translate, settings: HostSettings, key: Key): string {
  const source = sourceOf(settings, key);
  if (source.kind === SandboxHostSettingSourceKind.env) {
    return ts('Set by {variable}', { variable: source.name ?? '' });
  }
  if (source.kind === SandboxHostSettingSourceKind.file) {
    return ts('Set in {file}', { file: source.name ?? '' });
  }
  if (key === 'defaultImage') {
    return ts('Default: {value}', { value: settings.defaultImage.default });
  }
  const value = settings[key].default;
  if (value === undefined) {
    return key === 'keepUnused'
      ? ts('Default: never')
      : ts('Default: no limit');
  }
  const shown = NUMBER_UNITS[key].show(value);
  return ts('Default: {value}', {
    value: IN_GIB.has(key) ? `${shown} GiB` : shown,
  });
}

/**
 * The field of one setting, with its unit, and under it what hint says, or
 * invalidText for a text that the setting does not take. A field of a value
 * that the configuration sets is read-only.
 */
function SettingField({
  label,
  unit,
  hint,
  readOnly,
  text,
  placeholder,
  invalidText,
  wide,
  onChange,
}: {
  label: string;
  unit: string;
  hint: string;
  readOnly: boolean;
  text: string;
  placeholder: string;
  invalidText: string;
  /** Whether the field takes a text as long as an image. */
  wide: boolean;
  onChange: (text: string) => void;
}): React.ReactElement {
  const id = React.useId();
  const hintId = React.useId();
  return (
    <div className="min-w-0 space-y-1">
      <Label htmlFor={id}>{label}</Label>
      <div className="flex items-center gap-1.5">
        <Input
          id={id}
          value={text}
          onChange={(event) => onChange(event.target.value)}
          placeholder={placeholder}
          readOnly={readOnly}
          inputMode={wide ? undefined : 'decimal'}
          autoComplete="off"
          spellCheck={false}
          aria-describedby={hintId}
          aria-invalid={invalidText ? true : undefined}
          className={
            wide
              ? 'h-8 font-mono read-only:bg-muted read-only:text-muted-foreground'
              : 'h-8 tabular-nums read-only:bg-muted read-only:text-muted-foreground'
          }
        />
        {unit && (
          <span className="shrink-0 text-xs text-muted-foreground">{unit}</span>
        )}
      </div>
      <p
        id={hintId}
        className={
          invalidText
            ? 'text-xs text-destructive'
            : 'break-words text-xs text-muted-foreground'
        }
      >
        {invalidText || breakable(hint)}
      </p>
    </div>
  );
}

/**
 * text with a place to break the line after each _ and /, so that the name
 * of a variable or the path of a file wraps there in a narrow field.
 */
function breakable(text: string): React.ReactNode[] {
  return text
    .split(/([_/])/)
    .flatMap((part, i) => (i % 2 === 1 ? [part, <wbr key={i} />] : [part]));
}
