// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Download, FileText } from 'lucide-react';
import React from 'react';
import { Link, useNavigate } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { AddSkill } from './AddSkill';
import { downloadSkills, SKILL_DOWNLOAD_MAX } from './api';
import { LinkedNamespaceScope } from './LinkedNamespaceScope';
import { NewSkillDialog } from './NewSkillDialog';
import { skillPath } from './paths';
import { RefusedBadge, SkillIssues } from './SkillIssues';
import { useCanWriteSkills } from './useCanWriteSkills';

type SkillSummary = components['schemas']['SkillSummary'];

/** Lists the skills of the namespace and downloads the ones picked. */
export default function SkillsPage(): React.ReactElement {
  return (
    <LinkedNamespaceScope>
      <Skills />
    </LinkedNamespaceScope>
  );
}

function Skills(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const client = useClient();
  const navigate = useNavigate();
  const { showError } = useErrorModal();
  const canWrite = useCanWriteSkills();
  const namespace = useRequestNamespace();
  const [picked, setPicked] = React.useState<ReadonlySet<string>>(new Set());
  const { showToast } = useSimpleToast();
  const [creating, setCreating] = React.useState(false);
  const [downloading, setDownloading] = React.useState(false);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.skills'));
  }, [setTitle, t]);

  const list = useQuery('/skills', {
    params: { query: { remoteNode } },
  });
  const skills = React.useMemo(() => list.data?.skills ?? [], [list.data]);

  // A pick of a skill that is gone no longer counts.
  const names = React.useMemo(
    () => new Set(skills.map((skill) => skill.name)),
    [skills]
  );
  const pickedNames = [...picked].filter((name) => names.has(name));
  const allPicked = skills.length > 0 && pickedNames.length === skills.length;
  const tooMany = pickedNames.length > SKILL_DOWNLOAD_MAX;

  const toggle = (name: string, on: boolean) =>
    setPicked((previous) => {
      const next = new Set(previous);
      if (on) next.add(name);
      else next.delete(name);
      return next;
    });

  const download = async () => {
    setDownloading(true);
    try {
      await downloadSkills(client, remoteNode, pickedNames);
    } catch (error) {
      showError(
        (error instanceof Error && error.message) || ts('The download failed'),
        undefined,
        ts('The download failed')
      );
    } finally {
      setDownloading(false);
    }
  };

  let content: React.ReactNode;
  if (!list.data && list.error) {
    content = (
      <LoadErrorState
        title={ts("Couldn't load the skills")}
        error={list.error}
        onRetry={() => void list.mutate()}
      />
    );
  } else if (!list.data) {
    content = <PageLoading />;
  } else if (skills.length === 0) {
    content = (
      <EmptyState
        icon={<FileText />}
        title={ts('No skills yet')}
        description={
          canWrite
            ? ts(
                'Drop a folder, SKILL.md or ZIP here, or use Add skill to import from GitHub or start from scratch.'
              )
            : ts('Read-only: your role cannot change skills.')
        }
      />
    );
  } else {
    content = (
      <>
        {list.data.truncated && (
          <p
            role="status"
            className="rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-sm"
          >
            {ts('Only the first {count} skills are listed.', {
              count: skills.length,
            })}
          </p>
        )}
        <div className="card-obsidian overflow-auto">
          <Table className="text-xs">
            <TableHeader>
              <TableRow>
                <TableHead className="w-8">
                  <Checkbox
                    aria-label={ts('Select all skills')}
                    checked={allPicked}
                    onCheckedChange={(on) =>
                      setPicked(on === true ? new Set(names) : new Set())
                    }
                  />
                </TableHead>
                <TableHead className="w-[280px]">{ts('Name')}</TableHead>
                <TableHead>{ts('Description')}</TableHead>
                <TableHead className="w-[80px] text-right">
                  {ts('Files')}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {skills.map((skill) => (
                <SkillRow
                  key={skill.name}
                  skill={skill}
                  namespace={namespace}
                  picked={picked.has(skill.name)}
                  onPick={(on) => toggle(skill.name, on)}
                />
              ))}
            </TableBody>
          </Table>
        </div>
      </>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64">
          <Title>{t('navigation.skills')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Instructions in the Agent Skills format that the chat and agent steps of this namespace can load.'
            )}
          </p>
        </div>
        <PageControls className="flex gap-2">
          {pickedNames.length > 0 && (
            <Button
              size="sm"
              disabled={tooMany || downloading}
              onClick={() => void download()}
            >
              <Download />
              {ts('Download ({count})', { count: pickedNames.length })}
            </Button>
          )}
          {canWrite && (
            <AddSkill
              key={JSON.stringify([remoteNode, namespace])}
              disabled={!list.data || creating}
              namespace={namespace}
              remoteNode={remoteNode}
              existing={skills}
              onCreate={() => setCreating(true)}
              onImported={(names) => {
                if (names.length)
                  showToast(
                    names.length === 1
                      ? ts('Imported {name}.', { name: names[0]! })
                      : ts('Imported {count} skills.', { count: names.length }),
                    { variant: 'success' }
                  );
                void list.mutate();
              }}
            />
          )}
        </PageControls>
      </div>
      {tooMany && (
        <p role="status" className="text-sm text-warning">
          {ts('A download holds at most {max} skills. {count} are selected.', {
            max: SKILL_DOWNLOAD_MAX,
            count: pickedNames.length,
          })}
        </p>
      )}
      {content}
      {creating && (
        <NewSkillDialog
          remoteNode={remoteNode}
          existing={names}
          onClose={() => setCreating(false)}
          onConflict={() => list.mutate()}
          onCreated={(name) => {
            void list.mutate();
            navigate(skillPath(name, namespace));
          }}
        />
      )}
    </div>
  );
}

function SkillRow({
  skill,
  namespace,
  picked,
  onPick,
}: {
  skill: SkillSummary;
  namespace: string;
  picked: boolean;
  onPick: (on: boolean) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <TableRow>
      <TableCell className="align-top">
        <Checkbox
          aria-label={ts('Select {name}', { name: skill.name })}
          checked={picked}
          onCheckedChange={(on) => onPick(on === true)}
        />
      </TableCell>
      <TableCell className="whitespace-normal align-top">
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to={skillPath(skill.name, namespace)}
            className="break-words font-medium text-primary hover:underline"
          >
            {skill.name}
          </Link>
          {!skill.valid && <RefusedBadge />}
        </div>
        <SkillIssues
          className="mt-1"
          issues={[...skill.errors, ...skill.warnings]}
        />
      </TableCell>
      <TableCell className="whitespace-normal break-words align-top text-muted-foreground">
        {skill.description}
      </TableCell>
      <TableCell className="text-right align-top tabular-nums">
        {skill.fileCount}
      </TableCell>
    </TableRow>
  );
}
