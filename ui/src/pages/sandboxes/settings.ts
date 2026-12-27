// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SandboxHostSettingSourceKind, type components } from '@/api/v1/schema';

/** The settings of the sandboxes of a host (Spec 117, "Configuration"). */
export type HostSettings = components['schemas']['SandboxHostSettings'];
export type HostSettingValues =
  components['schemas']['SandboxHostSettingValues'];
export type HostLimit = components['schemas']['SandboxHostLimit'];
export type HostSettingSource =
  components['schemas']['SandboxHostSettingSource'];

/** The keys of the settings that take a number. */
export type NumberKey = Exclude<keyof HostSettingValues, 'defaultImage'>;

const MIB = 1024 ** 2;
const GIB = 1024 ** 3;
const DAY_SECONDS = 24 * 60 * 60;

/** value with at most decimals decimals, without trailing zeros. */
function rounded(value: number, decimals: number): string {
  return String(Number(value.toFixed(decimals)));
}

/** bytes in GiB, such as 16 or 0.5, without the unit. */
export function inGiB(bytes: number, decimals = 1): string {
  return rounded(bytes / GIB, decimals);
}

/** seconds in days, such as 14 or 1.5, without the unit. */
export function inDays(seconds: number): string {
  return rounded(seconds / DAY_SECONDS, 2);
}

/**
 * The sizes of a sandbox that the host makes for a DAG or a person who
 * gives none: its defaults, with no more CPUs and memory than its limits
 * allow.
 */
export function newSandboxSizes(settings: HostSettings): {
  cpus: number;
  memory: number;
  disk: number;
} {
  const { maxCpus, maxMemory, defaultCpus, defaultMemory } = settings;
  return {
    cpus: Math.min(defaultCpus.value, maxCpus.value ?? Infinity),
    memory: Math.min(defaultMemory.value, maxMemory.value ?? Infinity),
    disk: settings.defaultDisk.value,
  };
}

/** Whether the environment or the config file of the host sets a value. */
export function setByConfig(source: HostSettingSource): boolean {
  return (
    source.kind === SandboxHostSettingSourceKind.env ||
    source.kind === SandboxHostSettingSourceKind.file
  );
}

/**
 * How a field of the dialog of the settings shows a number of its setting,
 * and reads the text that a person typed: undefined for an empty field,
 * which returns the setting to its built-in default, and NaN for a text
 * that the setting does not take.
 */
export type NumberUnit = {
  show: (value: number) => string;
  read: (text: string) => number | undefined;
};

/** A number 0 or more that a person typed, with a point or a comma. */
function parsed(text: string): number | undefined {
  const trimmed = text.trim();
  if (trimmed === '') return undefined;
  return /^\d+([.,]\d+)?$/.test(trimmed)
    ? Number(trimmed.replace(',', '.'))
    : NaN;
}

/**
 * A size in GiB, more than 0, as bytes: the nearest whole number of MiB,
 * as the host takes a size.
 */
const gib: NumberUnit = {
  show: (bytes) => inGiB(bytes, 2),
  read: (text) => {
    const value = parsed(text);
    if (value === undefined) return undefined;
    const bytes = Math.round((value * GIB) / MIB) * MIB;
    return bytes > 0 ? bytes : NaN;
  },
};

/** A whole number at least least. */
function count(least: number): NumberUnit {
  return {
    show: String,
    read: (text) => {
      const value = parsed(text);
      if (value === undefined) return undefined;
      return Number.isInteger(value) && value >= least ? value : NaN;
    },
  };
}

/** A whole number of days, 0 or more, as seconds. */
const days: NumberUnit = {
  show: inDays,
  read: (text) => {
    const value = parsed(text);
    if (value === undefined) return undefined;
    return Number.isInteger(value) ? value * DAY_SECONDS : NaN;
  },
};

/** The unit of each setting that takes a number. */
export const NUMBER_UNITS: Record<NumberKey, NumberUnit> = {
  maxMemory: gib,
  maxCpus: count(0),
  maxDisk: gib,
  keepUnused: days,
  defaultCpus: count(1),
  defaultMemory: gib,
  defaultDisk: gib,
};
