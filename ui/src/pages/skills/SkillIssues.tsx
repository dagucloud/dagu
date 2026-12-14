// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CircleAlert, TriangleAlert } from 'lucide-react';
import React from 'react';
import { SkillIssueSeverity } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import type { SkillIssue } from './api';

/** Lists the errors and the warnings of a skill, errors first. */
export function SkillIssues({
  issues,
  className,
}: {
  issues: readonly SkillIssue[];
  className?: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (issues.length === 0) return null;
  const ordered = [
    ...issues.filter((issue) => issue.severity === SkillIssueSeverity.error),
    ...issues.filter((issue) => issue.severity !== SkillIssueSeverity.error),
  ];
  return (
    <ul className={cn('space-y-1 text-xs', className)}>
      {ordered.map((issue, index) => {
        const error = issue.severity === SkillIssueSeverity.error;
        const Icon = error ? CircleAlert : TriangleAlert;
        return (
          <li
            key={`${issue.rule}:${issue.file ?? ''}:${index}`}
            className={cn(
              'flex items-start gap-1.5 break-words',
              error ? 'text-destructive' : 'text-warning'
            )}
          >
            <Icon
              role="img"
              aria-label={error ? ts('Error') : ts('Warning')}
              className="mt-0.5 size-3.5 shrink-0"
            />
            <span className="min-w-0">
              {issue.file && (
                <span className="font-mono font-medium">{issue.file}: </span>
              )}
              {issue.message}{' '}
              <span className="font-mono opacity-70">({issue.rule})</span>
            </span>
          </li>
        );
      })}
    </ul>
  );
}

/** Marks a skill that Dagu refuses because it has an error. */
export function RefusedBadge(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <Badge variant="error" size="sm">
      {ts('Refused')}
    </Badge>
  );
}
