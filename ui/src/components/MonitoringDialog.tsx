// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useId, useState, type ReactNode } from 'react';
import { Loader2 } from 'lucide-react';
import { LicenseMonitoringLevel } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useI18n } from '@/i18n/I18nProvider';
import { monitoringLevelLabels } from '@/lib/license';

/** A level at which this server reports to Dagu Console. */
export type ReportingLevel =
  | LicenseMonitoringLevel.health
  | LicenseMonitoringLevel.runs
  | LicenseMonitoringLevel.errors;

/**
 * The levels from least to most sent, each with what it adds to the level
 * before it, summarized from RFC 002.
 */
const choices: { level: ReportingLevel; heading: string; fields: string[] }[] =
  [
    {
      level: LicenseMonitoringLevel.health,
      heading: 'Health',
      fields: [
        'Dagu version, OS, uptime, and service status',
        'CPU, memory, and disk use, on a paid plan or trial',
      ],
    },
    {
      level: LicenseMonitoringLevel.runs,
      heading: 'Run status',
      fields: [
        'DAG and step names, run IDs, status, triggers, and times',
        'Queues, next scheduled runs, and workers',
        "Every DAG's name and file name, and a SHA-256 fingerprint of its file",
      ],
    },
    {
      level: LicenseMonitoringLevel.errors,
      heading: 'Error messages',
      fields: [
        'Error messages of failed steps, up to 2 KB each, with secrets masked',
      ],
    },
  ];

/** What no report sends, at any level. */
const neverSent =
  'Logs, outputs, parameters, environment, commands, DAG YAML, and secret values';

function Fields({
  heading,
  children,
}: {
  heading: string;
  children: ReactNode;
}) {
  return (
    <div className="col-span-2 grid grid-cols-subgrid">
      <dt className="font-medium text-foreground">{heading}</dt>
      <dd>{children}</dd>
    </div>
  );
}

/**
 * Lets an administrator pick a level. What the selected level sends, and what
 * no level sends, open on request.
 */
export function ReportingChoices({
  selected,
  onSelect,
  disabled = false,
}: {
  selected: ReportingLevel;
  onSelect: (level: ReportingLevel) => void;
  disabled?: boolean;
}) {
  const { ts } = useI18n();
  const name = useId();
  const sent = choices.slice(
    0,
    choices.findIndex((choice) => choice.level === selected) + 1
  );
  return (
    <div className="space-y-1">
      <fieldset className="-mx-2" disabled={disabled}>
        <legend className="sr-only">{ts('What to report')}</legend>
        {choices.map((choice) => (
          <label
            key={choice.level}
            className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1 text-sm hover:bg-muted/60"
          >
            <input
              type="radio"
              name={name}
              value={choice.level}
              checked={selected === choice.level}
              onChange={() => onSelect(choice.level)}
            />
            {ts(monitoringLevelLabels[choice.level])}
          </label>
        ))}
      </fieldset>
      <p className="text-xs text-muted-foreground">
        {ts('Dagu sends no telemetry.')}
      </p>
      <details className="text-xs text-muted-foreground">
        <summary className="w-fit cursor-pointer font-medium hover:text-foreground">
          {ts('What is sent?')}
        </summary>
        <dl className="mt-1.5 grid max-w-xl grid-cols-[max-content_1fr] gap-x-4 gap-y-2 rounded-md border bg-muted/40 p-3">
          {sent.map((choice) => (
            <Fields key={choice.level} heading={ts(choice.heading)}>
              {choice.fields.map((field) => (
                <span key={field} className="block">
                  {ts(field)}
                </span>
              ))}
            </Fields>
          ))}
          <Fields heading={ts('Never sent')}>{ts(neverSent)}</Fields>
        </dl>
      </details>
    </div>
  );
}

/**
 * Asks an administrator what this server reports to Dagu Console. It lists
 * what each choice sends, and what is never sent, before anything is.
 */
export function MonitoringDialog({
  open,
  level,
  prompt = false,
  onSave,
  onCancel,
}: {
  open: boolean;
  /** The level in effect; its choice starts selected when it reports. */
  level?: LicenseMonitoringLevel;
  /** Offers failure emails instead of presenting a setting. */
  prompt?: boolean;
  onSave: (level: ReportingLevel) => Promise<void>;
  onCancel: () => void;
}) {
  const { ts } = useI18n();
  const [selected, setSelected] = useState<ReportingLevel>(
    LicenseMonitoringLevel.errors
  );
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const reporting = level !== undefined && level !== LicenseMonitoringLevel.off;

  useEffect(() => {
    if (!open) return;
    setSelected(
      level === undefined || level === LicenseMonitoringLevel.off
        ? LicenseMonitoringLevel.errors
        : level
    );
    setError(null);
  }, [open, level]);

  async function save() {
    setSaving(true);
    setError(null);
    try {
      await onSave(selected);
    } catch (err) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : ts('Could not change what this server reports.')
      );
    } finally {
      setSaving(false);
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && !saving) onCancel();
      }}
    >
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-[560px]">
        <DialogHeader>
          <DialogTitle>
            {ts(
              prompt
                ? 'Monitor this server from Dagu Console'
                : 'Choose what this server reports'
            )}
          </DialogTitle>
          <DialogDescription>
            {ts(
              "Dagu Cloud emails alerts to the workspace's owners and admins."
            )}
          </DialogDescription>
        </DialogHeader>
        <ReportingChoices
          selected={selected}
          onSelect={setSelected}
          disabled={saving}
        />
        {error && (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        )}
        <DialogFooter className="gap-2">
          <Button variant="ghost" disabled={saving} onClick={onCancel}>
            {ts(prompt ? 'Not now' : 'Cancel')}
          </Button>
          <Button
            variant="primary"
            disabled={saving}
            onClick={() => void save()}
          >
            {saving && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
            {ts(reporting ? 'Save' : 'Turn on')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
