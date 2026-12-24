// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CircleCheck, ExternalLink, X } from 'lucide-react';
import React, { useId, useState } from 'react';
import { Link } from 'react-router-dom';
import { Button } from '@/components/ui/button';
import CreateDAGButton from '@/features/dags/components/common/CreateDAGButton';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { connectionsPath } from '@/pages/connections/shared';
import type { GettingStartedStep } from '../hooks/useGettingStarted';

const SCHEDULING_DOCS_URL = 'https://docs.dagu.sh/writing-workflows/scheduling';
const CRON_EXAMPLE = 'schedule: "0 9 * * *"  # every day at 09:00';

const STEP_TITLES: Record<GettingStartedStep['id'], string> = {
  run: 'Run a workflow',
  create: 'Create your own workflow',
  schedule: 'Put a workflow on a schedule',
  git: 'Sync workflows with Git',
  alert: 'Get alerted when something fails',
  account: 'Connect an account',
  ai: 'Connect an AI agent',
};

/**
 * One way to finish a step: what it is, what it costs, and what it does,
 * which is to open a page or the dialog that connects an agent.
 */
type Option = {
  title: string;
  price: string;
  detail: string;
  action: string;
} & ({ to: string } | { connectsAgent: true });

/**
 * The ways to finish a step that offers a choice, as the user may take them.
 * Dagu Cloud's option comes first in every step.
 */
function stepOptions(step: GettingStartedStep): Option[] {
  const options: (Option | false)[] =
    step.id === 'alert'
      ? [
          step.canConnect && {
            title: 'Dagu Cloud',
            price: 'Free for up to 3 servers',
            detail:
              'Watches this server from outside: alerts when it goes down or a workflow fails.',
            action: 'Connect to Dagu Cloud',
            to: '/settings#monitoring',
          },
          step.canAddChannel && {
            title: 'Notification channel',
            price: 'Free',
            detail:
              'This server posts failures to Slack, Teams, Telegram, email, or a webhook.',
            action: 'Add channel',
            to: '/notification-channels',
          },
        ]
      : step.id === 'ai'
        ? [
            step.canUseCloud && {
              title: 'Remote MCP',
              price: 'Paid plan or trial',
              detail:
                'Clients anywhere, such as ChatGPT, connect through Dagu Cloud with OAuth. No open port or public IP.',
              action: 'Set up remote MCP',
              to: '/settings#remote-access',
            },
            step.canCreateKey && {
              title: 'Local MCP',
              price: 'Free',
              detail:
                'Claude Code, Codex, Cursor, and other agents that can reach this server connect with a key of their own.',
              action: 'Connect an agent',
              connectsAgent: true,
            },
          ]
        : [];
  return options.filter((option): option is Option => Boolean(option));
}

function OptionCard({
  option,
  onConnectAgent,
}: {
  option: Option;
  onConnectAgent: () => void;
}) {
  const { ts } = useI18n();
  const titleId = useId();
  return (
    <div
      role="group"
      aria-labelledby={titleId}
      className="flex flex-col gap-1 rounded-md border border-border p-3"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-2">
        <h4 id={titleId} className="text-sm font-medium text-foreground">
          {ts(option.title)}
        </h4>
        <span className="text-xs text-muted-foreground">
          {ts(option.price)}
        </span>
      </div>
      <p className="flex-1 text-xs text-muted-foreground">
        {ts(option.detail)}
      </p>
      {'to' in option ? (
        <Button
          asChild
          size="sm"
          variant="outline"
          className="mt-1.5 self-start"
        >
          <Link to={option.to}>{ts(option.action)}</Link>
        </Button>
      ) : (
        <Button
          size="sm"
          variant="outline"
          className="mt-1.5 self-start"
          onClick={onConnectAgent}
        >
          {ts(option.action)}
        </Button>
      )}
    </div>
  );
}

/** What a step is for and its action, or the options it offers. */
function StepDetail({
  step,
  onConnectAgent,
}: {
  step: GettingStartedStep;
  onConnectAgent: (canUseCloud: boolean) => void;
}) {
  const { ts } = useI18n();
  const options = stepOptions(step);
  if (options.length)
    return (
      <div className="grid gap-2 sm:grid-cols-2">
        {options.map((option) => (
          <OptionCard
            key={option.title}
            option={option}
            onConnectAgent={() =>
              onConnectAgent(step.id === 'ai' && step.canUseCloud)
            }
          />
        ))}
      </div>
    );
  switch (step.id) {
    case 'run':
      return (
        <>
          <p className="text-sm text-muted-foreground">
            {ts(
              step.exampleFile
                ? 'The bundled sample simulates a flaky API call: it fails once, then succeeds on its automatic retry.'
                : 'Start a workflow from the Workflows page.'
            )}
          </p>
          <Button asChild size="sm" variant="primary" className="self-start">
            <Link to={step.exampleFile ? `/dags/${step.exampleFile}` : '/dags'}>
              {ts(step.exampleFile ? 'Open the sample' : 'Open Workflows')}
            </Link>
          </Button>
        </>
      );
    case 'create':
      return (
        <>
          <p className="text-sm text-muted-foreground">
            {ts('Define steps in YAML. Each step runs a command.')}
          </p>
          <div className="self-start">
            <CreateDAGButton label="Create a workflow" />
          </div>
        </>
      );
    case 'schedule':
      return (
        <>
          <p className="text-sm text-muted-foreground">
            {ts(
              "Add a cron schedule to the workflow's YAML. The scheduler starts it on time."
            )}
          </p>
          <pre className="max-w-full self-start overflow-x-auto rounded-md bg-muted px-2.5 py-1.5 font-mono text-xs text-foreground">
            {CRON_EXAMPLE}
          </pre>
          <Button asChild size="sm" variant="outline" className="self-start">
            <a href={SCHEDULING_DOCS_URL} target="_blank" rel="noreferrer">
              {ts('Scheduling guide')}
              <ExternalLink aria-hidden="true" />
            </a>
          </Button>
        </>
      );
    case 'git':
      return (
        <>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Keep DAGs and Wiki pages in a Git repository, such as one on GitHub: pull changes from it, and publish edits made here as commits.'
            )}
          </p>
          <Button asChild size="sm" variant="primary" className="self-start">
            <Link to="/git-sync">{ts('Set up Git sync')}</Link>
          </Button>
        </>
      );
    case 'account':
      return (
        <>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Sign in to an OAuth account once, and let workflows call its APIs and MCP tools by name.'
            )}
          </p>
          <Button asChild size="sm" variant="primary" className="self-start">
            <Link to={connectionsPath(step.workspace)}>
              {ts('Open Connections')}
            </Link>
          </Button>
        </>
      );
    default:
      return null;
  }
}

/**
 * Walks a new server through its first steps. The list shows every step and
 * whether it is done; beside it, one step shows what it is for and how to do
 * it: the first step left, until the user picks another.
 */
export function GettingStartedChecklist({
  steps,
  onDismiss,
  onConnectAgent,
}: {
  steps: GettingStartedStep[];
  onDismiss: () => void;
  /**
   * Opens the dialog that connects an agent, which the caller keeps open
   * after the checklist goes. canUseCloud tells whether the dialog points
   * web apps to Dagu Cloud.
   */
  onConnectAgent: (canUseCloud: boolean) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const headingId = useId();
  const detailId = useId();
  const [picked, setPicked] = useState<GettingStartedStep['id'] | null>(null);
  const done = steps.filter((step) => step.done).length;
  const current =
    steps.find((step) => step.id === picked) ??
    steps.find((step) => !step.done) ??
    steps[0];

  return (
    <section
      aria-labelledby={headingId}
      className="rounded-lg border border-border bg-card"
    >
      <div className="flex items-center gap-3 border-b border-border px-3 py-2">
        <h2 id={headingId} className="text-sm font-medium text-foreground">
          {ts('Getting started')}
        </h2>
        <div className="flex w-20 gap-0.5" aria-hidden="true">
          {steps.map((step) => (
            <span
              key={step.id}
              className={cn(
                'h-1 flex-1 rounded-full',
                step.done ? 'bg-success' : 'bg-muted'
              )}
            />
          ))}
        </div>
        <span className="text-xs text-muted-foreground tabular-nums">
          {ts('{done} of {total} done', { done, total: steps.length })}
        </span>
        <button
          type="button"
          onClick={onDismiss}
          className="ml-auto rounded p-0.5 text-muted-foreground hover:text-foreground"
          aria-label={ts('Dismiss')}
        >
          <X className="h-4 w-4" />
        </button>
      </div>
      <div className="grid md:grid-cols-[minmax(0,16rem)_minmax(0,1fr)]">
        <ol className="space-y-px p-1.5 md:border-r md:border-border">
          {steps.map((step, index) => {
            const isCurrent = step.id === current?.id;
            return (
              <li key={step.id}>
                <button
                  type="button"
                  onClick={() => setPicked(step.id)}
                  aria-current={isCurrent ? 'step' : undefined}
                  aria-label={
                    step.done
                      ? `${ts(STEP_TITLES[step.id])} (${ts('Done')})`
                      : undefined
                  }
                  aria-controls={detailId}
                  className={cn(
                    'flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    isCurrent
                      ? 'bg-muted font-medium text-foreground'
                      : 'text-muted-foreground hover:bg-muted/60 hover:text-foreground'
                  )}
                >
                  {step.done ? (
                    <CircleCheck
                      className="h-4 w-4 shrink-0 text-success"
                      aria-hidden="true"
                    />
                  ) : (
                    <span
                      className="flex h-4 w-4 shrink-0 items-center justify-center rounded-full border border-border text-[10px] tabular-nums"
                      aria-hidden="true"
                    >
                      {index + 1}
                    </span>
                  )}
                  <span className="min-w-0 truncate">
                    {ts(STEP_TITLES[step.id])}
                  </span>
                </button>
              </li>
            );
          })}
        </ol>
        {current && (
          <div
            id={detailId}
            role="region"
            aria-label={ts(STEP_TITLES[current.id])}
            className="flex min-w-0 flex-col gap-2.5 border-t border-border p-3 md:border-t-0"
          >
            <h3 className="flex items-center gap-1.5 text-sm font-medium text-foreground">
              {ts(STEP_TITLES[current.id])}
              {current.done && (
                <CircleCheck
                  className="h-4 w-4 text-success"
                  aria-label={ts('Done')}
                />
              )}
            </h3>
            <StepDetail step={current} onConnectAgent={onConnectAgent} />
          </div>
        )}
      </div>
    </section>
  );
}
