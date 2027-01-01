// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useI18n } from '@/i18n/I18nProvider';
import type { ApiNode } from '../data/types';

/** Chooses the step whose output shows. A single step is only named. */
export function StepPicker({
  steps,
  step,
  onPick,
}: {
  steps: ApiNode[];
  step: ApiNode;
  onPick(name: string): void;
}) {
  const { ts } = useI18n();
  if (steps.length === 1) {
    return (
      <span className="truncate text-xs font-medium">{step.step.name}</span>
    );
  }
  return (
    <select
      className="h-7 max-w-52 rounded border bg-background px-2 text-xs"
      value={step.step.name}
      aria-label={ts('Step')}
      onChange={(e) => onPick(e.target.value)}
    >
      {steps.map((n) => (
        <option key={n.step.name} value={n.step.name}>
          {n.step.name}
        </option>
      ))}
    </select>
  );
}
