// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { translate } from '@/i18n/messages';
import { getBreadcrumbItems } from '../ContentNavigation';

const last = (list: string[]) => list[list.length - 1];

describe('getBreadcrumbItems', () => {
  // The last segment of a workflow page comes from the catalog, so the
  // Executions page of a workflow reads in the language of the user.
  it('translates the Executions segment of a workflow page', () => {
    const labels = (locale: 'en' | 'zh-CN' | 'ja') =>
      getBreadcrumbItems('/dags/etl/executions', (key) =>
        translate(locale, key)
      ).map((item) => item.label);

    expect(labels('en')).toEqual(['Home', 'Workflows', 'etl', 'Executions']);
    expect(last(labels('ja'))).toBe('実行履歴');
    expect(last(labels('zh-CN'))).toBe('执行记录');
  });

  // A backfill has no list page: it sits with the runs it makes.
  it('places a backfill under the executions', () => {
    expect(getBreadcrumbItems('/backfills/bf123456')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Executions', to: '/dag-runs' },
      { label: 'bf123456', to: '/backfills/bf123456' },
    ]);
  });

  // An old link to the History tab keeps its crumb name until it redirects.
  it('keeps the History crumb of the old tab link', () => {
    const items = getBreadcrumbItems('/dags/etl/history');
    expect(last(items.map((item) => item.label))).toBe('History');
  });

  // A calendar is named in schedules by its file name, so the crumb keeps
  // it as written.
  it('shows a calendar by its name', () => {
    expect(getBreadcrumbItems('/calendars/jp-banking')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Calendars', to: '/calendars' },
      { label: 'jp-banking', to: '/calendars/jp-banking' },
    ]);
  });

  it('keeps the remote node of a calendar page in its crumbs', () => {
    expect(
      getBreadcrumbItems('/calendars/jp-banking', undefined, '?remoteNode=edge')
        .slice(1)
        .map((item) => item.to)
    ).toEqual([
      '/calendars?remoteNode=edge',
      '/calendars/jp-banking?remoteNode=edge',
    ]);
  });

  // A connection's name is unique only in its workspace, so both crumbs
  // keep it.
  it('shows a connection by its name and workspace', () => {
    expect(
      getBreadcrumbItems(
        '/connections/work-google',
        undefined,
        '?workspace=ops',
        true
      )
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Connections', to: '/connections?workspace=ops' },
      { label: 'work-google', to: '/connections/work-google?workspace=ops' },
    ]);
  });

  it('shows a connection page as not found while connections are off', () => {
    expect(getBreadcrumbItems('/connections')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Page not found', to: '/connections' },
    ]);
  });

  it('places the namespaces page under administration', () => {
    expect(
      getBreadcrumbItems('/namespaces', undefined, '', false, true)
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Administration', to: '/administration' },
      { label: 'Namespaces', to: '/namespaces' },
    ]);
  });

  it('places the migration report under the namespaces page', () => {
    expect(
      getBreadcrumbItems(
        '/namespaces/migration-report',
        undefined,
        '',
        false,
        true
      )
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Administration', to: '/administration' },
      { label: 'Namespaces', to: '/namespaces' },
      { label: 'Migration report', to: '/namespaces/migration-report' },
    ]);
  });

  // Administration is an admin page, so a namespace manager on API Keys gets
  // no link to it.
  it('leaves administration out for a user who is not an admin', () => {
    expect(
      getBreadcrumbItems('/api-keys', undefined, '', false, true, false)
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'API Keys', to: '/api-keys' },
    ]);
  });

  it('places a service account under the service accounts list', () => {
    expect(getBreadcrumbItems('/service-accounts/sa-1')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Administration', to: '/administration' },
      { label: 'Service Accounts', to: '/service-accounts' },
    ]);
  });

  it('shows the namespaces page as not found while namespaces are off', () => {
    expect(getBreadcrumbItems('/namespaces')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Page not found', to: '/namespaces' },
    ]);
  });

  // Git sync lies under Resources, which has no page of its own.
  it('shows Git sync outside administration', () => {
    expect(getBreadcrumbItems('/git-sync', undefined, '', false, true)).toEqual(
      [
        { label: 'Home', to: '/home' },
        { label: 'Git Sync', to: '/git-sync' },
      ]
    );
  });

  it('places a library DAG under the library', () => {
    expect(
      getBreadcrumbItems('/library/daily%20etl', undefined, '', false, true)
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Library', to: '/library' },
      { label: 'daily etl', to: '/library/daily%20etl' },
    ]);
  });

  it('shows the library as not found while namespaces are off', () => {
    expect(getBreadcrumbItems('/library/etl')).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Page not found', to: '/library/etl' },
    ]);
  });

  // A skill of the same name in another namespace is another skill.
  it('keeps the namespace of a skill in its crumbs', () => {
    expect(
      getBreadcrumbItems('/skills/pdf', undefined, '?namespace=team')
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Skills', to: '/skills?namespace=team' },
      { label: 'pdf', to: '/skills/pdf?namespace=team' },
    ]);
  });

  // A sandbox of the same name on another node or in another namespace is
  // another sandbox.
  it('places a sandbox under the sandboxes of its node, with its namespace', () => {
    expect(
      getBreadcrumbItems(
        '/sandboxes/dev',
        undefined,
        '?remoteNode=edge&namespace=team',
        false,
        true,
        true,
        true
      )
    ).toEqual([
      { label: 'Home', to: '/home' },
      { label: 'Sandboxes', to: '/sandboxes?remoteNode=edge' },
      { label: 'dev', to: '/sandboxes/dev?remoteNode=edge&namespace=team' },
    ]);
  });

  it('keeps an unknown segment as its path name', () => {
    const items = getBreadcrumbItems('/dags/etl/some-page');
    expect(last(items.map((item) => item.label))).toBe('Some Page');
  });
});
