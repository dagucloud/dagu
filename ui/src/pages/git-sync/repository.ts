// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The hosts whose repositories have a web page at https://host/path. */
const WEB_HOSTS = new Set(['github.com', 'gitlab.com', 'bitbucket.org']);

/** How the page names a repository. */
interface RepositoryLabel {
  /** Host and path, without scheme, credentials or ".git". */
  name: string;
  /** The repository's web page, when its URL names one. */
  href?: string;
}

function trimRepoPath(path: string): string {
  return path
    .replace(/\/+$/, '')
    .replace(/\.git$/i, '')
    .replace(/^\/+/, '');
}

function webPage(host: string, path: string): string | undefined {
  return WEB_HOSTS.has(host.toLowerCase())
    ? `https://${host}/${path}`
    : undefined;
}

/**
 * Names a repository URL for reading: github.com/acme/dags for
 * https://github.com/acme/dags.git or git@github.com:acme/dags.git.
 */
export function repositoryLabel(url: string): RepositoryLabel {
  const trimmed = url.trim();
  // The scp form of SSH: [user@]host:path.
  const scp = /^(?:[^@/\s]+@)?([^:/\s]+):(?!\/\/)(.+)$/.exec(trimmed);
  if (scp && !/^[a-z][\w+.-]*:\/\//i.test(trimmed)) {
    const host = scp[1] ?? '';
    const path = trimRepoPath(scp[2] ?? '');
    return { name: `${host}/${path}`, href: webPage(host, path) };
  }
  try {
    const parsed = new URL(trimmed);
    const path = trimRepoPath(decodeURIComponent(parsed.pathname));
    if (parsed.protocol === 'file:') {
      return { name: `/${path}` };
    }
    const name = parsed.host ? `${parsed.host}/${path}` : path;
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return { name, href: `${parsed.protocol}//${parsed.host}/${path}` };
    }
    return { name, href: webPage(parsed.hostname, path) };
  } catch {
    return { name: trimmed };
  }
}
