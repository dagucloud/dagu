// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FastForward, GitBranch, Hourglass, OctagonX } from 'lucide-react';
import type { ReactElement } from 'react';
import { Badge } from '@/components/ui/badge';
import { useI18n } from '@/i18n/I18nProvider';
import type { CanvasNode, ContinueOnView, FailOnView } from '../../contracts';
import { continueLabel, failLabel } from '../conditions';
import { waitTitle } from '../waitFor';

type Translate = ReturnType<typeof useI18n>['ts'];

function continueTitle(ts: Translate, view: ContinueOnView): string {
  return [
    continueLabel(ts, view),
    ts('The run goes on with the steps after this one.'),
    view.markSuccess ? ts('The step then counts as a success.') : '',
  ]
    .filter(Boolean)
    .join('\n');
}

function failTitle(ts: Translate, view: FailOnView): string {
  return [
    failLabel(ts, view),
    ts('The step then fails as if its command had failed.'),
  ].join('\n');
}

function preconditionTitle(ts: Translate, lines: string[]): string {
  return [ts('Runs only if:'), ...lines.map((line) => `• ${line}`)].join('\n');
}

/**
 * The marks of `preconditions`, `wait_for`, `fail_on` and `continue_on` of a
 * step: small badges with an icon and a tooltip.
 * They show that a step does not follow the plain rule "runs after the steps
 * that it needs, fails when its command fails, and stops the run when it
 * fails". Nothing for a step that has none of these keys.
 */
export function ConditionMarks({
  node,
}: {
  node: Pick<CanvasNode, 'continueOn' | 'failOn' | 'preconditions' | 'waitFor'>;
}): ReactElement | null {
  const { ts } = useI18n();
  const { continueOn, failOn, preconditions, waitFor } = node;
  if (!continueOn && !failOn && !preconditions && !waitFor) return null;
  return (
    <>
      {preconditions && (
        <Badge
          size="sm"
          role="img"
          data-testid="ve-node-preconditions"
          title={preconditionTitle(ts, preconditions)}
          aria-label={preconditionTitle(ts, preconditions)}
          className="shrink-0"
        >
          <GitBranch className="size-3" aria-hidden="true" />
        </Badge>
      )}
      {waitFor && (
        <Badge
          size="sm"
          role="img"
          data-testid="ve-node-wait-for"
          title={waitTitle(ts, waitFor)}
          aria-label={waitTitle(ts, waitFor)}
          className="shrink-0"
        >
          <Hourglass className="size-3" aria-hidden="true" />
        </Badge>
      )}
      {failOn && (
        <Badge
          size="sm"
          role="img"
          data-testid="ve-node-fail-on"
          title={failTitle(ts, failOn)}
          aria-label={failTitle(ts, failOn)}
          className="shrink-0"
        >
          <OctagonX className="size-3" aria-hidden="true" />
        </Badge>
      )}
      {continueOn && (
        <Badge
          size="sm"
          role="img"
          data-testid="ve-node-continue-on"
          title={continueTitle(ts, continueOn)}
          aria-label={continueTitle(ts, continueOn)}
          className="shrink-0"
        >
          <FastForward className="size-3" aria-hidden="true" />
        </Badge>
      )}
    </>
  );
}
