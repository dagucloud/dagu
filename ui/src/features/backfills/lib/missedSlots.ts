// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { MissedSlotsReason, type components } from '@/api/v1/schema';
import type { useI18n } from '@/i18n/I18nProvider';
import { formatAbsoluteTime } from '@/lib/dagRunTiming';

type MissedSlots = components['schemas']['MissedSlots'];
type Translate = ReturnType<typeof useI18n>['ts'];

/**
 * Why the slots did not run. Slots missed for several reasons name none, and
 * so do slots missed for a reason that this client does not know, as one of
 * a newer server.
 */
const WHY: Record<MissedSlotsReason | 'several', string> = {
  [MissedSlotsReason.suspended]: 'this DAG was suspended',
  [MissedSlotsReason.paused]: 'the scheduler was paused',
  [MissedSlotsReason.down]: 'the scheduler was down',
  [MissedSlotsReason.waiting]: 'a run of this DAG was waiting',
  several: 'this DAG could not run',
};

/** The most slots the server looks at. */
const MAX_MISSED_SLOTS = 10000;

const formatBound = (value: string) =>
  formatAbsoluteTime(value, { seconds: false }) ?? value;

/** How many slots were missed. At the cap, more may have been. */
export function missedSlotsCount({ slots }: MissedSlots): string {
  return slots >= MAX_MISSED_SLOTS ? `${MAX_MISSED_SLOTS}+` : String(slots);
}

/** The sentence that tells how many slots a DAG missed, when, and why. */
export function missedSlotsMessage(missed: MissedSlots, ts: Translate): string {
  const [reason] = missed.reasons;
  const why = ts(
    (missed.reasons.length === 1 && reason && WHY[reason]) || WHY.several
  );
  return missed.slots === 1
    ? ts('1 slot passed at {at} while {why}', {
        at: formatBound(missed.first),
        why,
      })
    : ts('{count} slots passed from {from} to {to} while {why}', {
        count: missedSlotsCount(missed),
        from: formatBound(missed.first),
        to: formatBound(missed.last),
        why,
      });
}
