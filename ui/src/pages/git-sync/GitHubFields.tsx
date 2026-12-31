// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ExternalLink, Lock } from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import { SyncGitHubAccountStatus, type components } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';

export type GitHubAccounts = components['schemas']['SyncGitHubAccounts'];
export type GitHubAccount = components['schemas']['SyncGitHubAccount'];
export type GitHubRepository = components['schemas']['SyncGitHubRepository'];

/**
 * Reports whether two GitHub repository URLs name the same repository,
 * with or without ".git" and in any case.
 */
export function sameRepository(a: string, b: string): boolean {
  const key = (url: string) =>
    url
      .trim()
      .replace(/\/+$/, '')
      .replace(/\.git$/i, '')
      .toLowerCase();
  return key(a) === key(b);
}

/** Reports whether url names a repository on github.com over HTTPS. */
export function isGitHubRepository(url: string): boolean {
  return /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+?(\.git)?\/?$/i.test(
    url.trim()
  );
}

function ConsoleLink({ url }: { url?: string }): React.ReactElement {
  return (
    <a
      href={url}
      target="_blank"
      rel="noreferrer"
      className="underline underline-offset-2"
    >
      Dagu Console
    </a>
  );
}

/**
 * Links to where the repositories that the GitHub App reaches in account are
 * chosen: GitHub's settings of the app, or else Dagu Console.
 */
function RepositoryAccessLink({
  account,
  consoleUrl,
}: {
  account: GitHubAccount;
  consoleUrl?: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const url = account.configureUrl ?? consoleUrl;
  if (!url) return null;
  return (
    <OutLink href={url}>
      {account.configureUrl
        ? ts('Choose repositories on GitHub')
        : ts('Choose repositories in Dagu Console')}
    </OutLink>
  );
}

/** Links to a page outside Dagu, in a new tab. */
function OutLink({
  href,
  children,
}: {
  href: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <a
      href={href}
      target="_blank"
      rel="noreferrer"
      className="inline-flex items-center gap-1 text-xs text-muted-foreground underline underline-offset-2 hover:text-foreground"
    >
      {children}
      <ExternalLink className="h-3 w-3" aria-hidden />
    </a>
  );
}

function Note({
  id,
  tone = 'muted',
  children,
}: {
  id?: string;
  tone?: 'muted' | 'warning';
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <p
      id={id}
      role="note"
      className={
        tone === 'warning'
          ? 'rounded-md bg-warning/10 p-2 text-xs text-warning'
          : 'text-xs text-muted-foreground'
      }
    >
      {children}
    </p>
  );
}

/**
 * Picks one of the GitHub accounts that Dagu Cloud holds for the server's
 * workspace, and links one on GitHub through Dagu Console. The accounts are
 * read again when the window regains focus.
 */
export function GitHubAccountField({
  github,
  error,
  onRetry,
  account,
  onChange,
  problem,
}: {
  /** The accounts, or undefined while they load or when they failed. */
  github: GitHubAccounts | undefined;
  /** Why the accounts could not be read. */
  error: unknown;
  onRetry: () => void;
  account: GitHubAccount | undefined;
  onChange: (accountId: string) => void;
  problem?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const noteId = 'sync-github-account-note';

  if (error && !github) {
    return <InlineLoadError error={error} onRetry={onRetry} />;
  }
  if (!github) {
    return (
      <p role="status" className="text-xs text-muted-foreground">
        {ts('Loading GitHub accounts...')}
      </p>
    );
  }
  // Without an account to pick, the note says how to get one. It also
  // tells why a save was refused, so no choice is asked for.
  const tone = problem ? 'warning' : 'muted';
  if (!github.cloudConnected) {
    return (
      <Note id={noteId} tone={tone}>
        <I18nTemplate
          text="Connect this server to Dagu Cloud in {settings} to sync with a GitHub account without keeping a token here."
          values={{
            settings: (
              <Link to="/license" className="underline underline-offset-2">
                {ts('Plan & features')}
              </Link>
            ),
          }}
        />
      </Note>
    );
  }
  const install = github.installUrl ?? github.consoleUrl;
  if (github.accounts.length === 0) {
    return (
      <div className="space-y-2">
        <Note id={noteId} tone={tone}>
          {ts(
            'No GitHub account is linked to this workspace yet. Link one on GitHub, then return to this window.'
          )}
        </Note>
        {install && (
          <Button asChild variant="outline" size="sm">
            <a href={install} target="_blank" rel="noreferrer">
              {ts('Link a GitHub account')}
              <ExternalLink className="h-3.5 w-3.5" aria-hidden />
            </a>
          </Button>
        )}
      </div>
    );
  }

  // The account picked, when Dagu Cloud cannot reach it.
  const unreachable =
    account?.status === SyncGitHubAccountStatus.needs_reconnect
      ? account
      : undefined;
  return (
    <div className="space-y-1.5">
      <Label htmlFor="sync-github-account" className="text-sm">
        {ts('GitHub account')}
      </Label>
      <Select value={account?.accountId ?? ''} onValueChange={onChange}>
        <SelectTrigger
          id="sync-github-account"
          size="sm"
          className="h-7 w-full"
          aria-invalid={problem ? true : undefined}
          aria-describedby={problem || unreachable ? noteId : undefined}
        >
          <SelectValue placeholder={ts('Choose an account')} />
        </SelectTrigger>
        <SelectContent>
          {github.accounts.map((item) => (
            <SelectItem key={item.accountId} value={item.accountId}>
              {item.status === SyncGitHubAccountStatus.needs_reconnect
                ? ts('{login} (needs reconnect)', { login: item.login })
                : item.login}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {problem ? (
        <p id={noteId} className="text-xs text-destructive">
          {problem}
        </p>
      ) : unreachable ? (
        <Note id={noteId} tone="warning">
          <I18nTemplate
            text="Dagu Cloud cannot reach {login}. Reconnect it in {console}."
            values={{
              login: unreachable.login,
              console: <ConsoleLink url={github.consoleUrl} />,
            }}
          />
          {unreachable.statusReason ? ` ${unreachable.statusReason}` : null}
        </Note>
      ) : null}
      {install && (
        <div>
          <OutLink href={install}>{ts('Link another GitHub account')}</OutLink>
        </div>
      )}
    </div>
  );
}

/**
 * Picks one of the repositories that Dagu Cloud's GitHub App reaches in an
 * account, and links to where they are chosen. The box names the repository
 * picked, and text typed in it filters the list. The list is read again
 * when the window regains focus, after repositories were chosen on GitHub.
 */
export function GitHubRepositoryField({
  remoteNode,
  account,
  consoleUrl,
  repository,
  onPick,
  problem,
}: {
  remoteNode: string;
  account: GitHubAccount;
  consoleUrl?: string;
  /** The URL of the repository picked, or "". */
  repository: string;
  onPick: (repository: GitHubRepository) => void;
  problem?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  // The text typed to filter the list, or null while the box names the
  // repository picked.
  const [filter, setFilter] = React.useState<string | null>(null);
  const { data, error, mutate } = useQuery(
    '/sync/github-accounts/{accountId}/repositories',
    {
      params: {
        path: { accountId: account.accountId },
        query: { remoteNode },
      },
    },
    { revalidateOnFocus: true }
  );
  const noteId = 'sync-repository-note';
  const repositories = data?.repositories ?? [];
  const needle = (filter ?? '').trim().toLowerCase();
  const shown = needle
    ? repositories.filter((repo) =>
        repo.fullName.toLowerCase().includes(needle)
      )
    : repositories;
  const picked = repositories.find((repo) =>
    sameRepository(repo.url, repository)
  );

  let list: React.ReactNode;
  if (error && !data) {
    list = <InlineLoadError error={error} onRetry={() => void mutate()} />;
  } else if (!data) {
    list = (
      <p role="status" className="p-2 text-xs text-muted-foreground">
        {ts('Loading repositories...')}
      </p>
    );
  } else if (repositories.length === 0) {
    list = (
      <p className="p-2 text-xs text-muted-foreground">
        {ts('The GitHub App reaches no repository of {login}.', {
          login: account.login,
        })}
      </p>
    );
  } else if (shown.length === 0) {
    list = (
      <p className="p-2 text-xs text-muted-foreground">
        {ts('No repository matches the filter.')}
      </p>
    );
  } else {
    list = shown.map((repo) => (
      // The row holds its hidden radio, which would otherwise lie where the
      // list overflows and lengthen the dialog.
      <label
        key={repo.fullName}
        className="relative flex cursor-pointer items-center gap-2 px-2 py-1 text-sm hover:bg-muted has-[:checked]:bg-accent has-[:focus-visible]:ring-1 has-[:focus-visible]:ring-ring"
      >
        <input
          type="radio"
          name="sync-github-repository"
          className="sr-only"
          checked={repo === picked}
          onChange={() => onPick(repo)}
          // A click on the repository already picked changes nothing, but
          // still ends the filter.
          onClick={() => setFilter(null)}
        />
        <span className="truncate font-mono text-xs">{repo.fullName}</span>
        {repo.private && (
          <Lock
            className="h-3 w-3 shrink-0 text-muted-foreground"
            aria-label={ts('Private')}
          />
        )}
        <span className="ml-auto shrink-0 font-mono text-xs text-muted-foreground">
          {repo.defaultBranch}
        </span>
      </label>
    ));
  }

  // A repository saved earlier that the app no longer reaches.
  const unreached = data && repository && !picked;
  return (
    <div className="space-y-1.5">
      <Label htmlFor="sync-repository" className="text-sm">
        {ts('Repository')}
      </Label>
      <Input
        id="sync-repository"
        value={filter ?? picked?.fullName ?? ''}
        onChange={(event) => setFilter(event.target.value)}
        placeholder={ts('Filter repositories')}
        autoComplete="off"
        spellCheck={false}
        className="h-8 font-mono"
        aria-invalid={problem ? true : undefined}
        aria-describedby={problem || unreached ? noteId : undefined}
      />
      <div
        role="radiogroup"
        aria-label={ts('Repositories of {login}', { login: account.login })}
        className="max-h-48 overflow-y-auto rounded-md border"
      >
        {list}
      </div>
      {problem ? (
        <p id={noteId} className="text-xs text-destructive">
          {problem}
        </p>
      ) : unreached ? (
        <Note id={noteId} tone="warning">
          <I18nTemplate
            text="The GitHub App no longer reaches {repository}. Pick another one, or choose it again."
            values={{
              repository: <code className="text-xs">{repository}</code>,
            }}
          />
        </Note>
      ) : null}
      <RepositoryAccessLink account={account} consoleUrl={consoleUrl} />
    </div>
  );
}
