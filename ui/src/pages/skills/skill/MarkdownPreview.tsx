// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useState } from 'react';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { SWRConfig } from 'swr';
import '@/components/ui/wiki-page-markdown-preview.css';
import { useImmutable } from '@/hooks/api';
import { attachmentMimeType } from '@/hooks/useWikiPageAttachmentUrl';
import type { SkillTarget } from '../api';

function SkillImage({
  target,
  path,
  alt,
}: {
  target: SkillTarget;
  path: string;
  alt?: string;
}) {
  const { data } = useImmutable(
    '/skills/{name}/files',
    {
      params: {
        path: { name: target.name },
        query: { remoteNode: target.remoteNode, path },
      },
      parseAs: 'blob',
    },
    { shouldRetryOnError: false }
  );
  const [url, setUrl] = useState<string>();
  useEffect(() => {
    if (!data) return;
    const url = URL.createObjectURL(
      new Blob([data], { type: attachmentMimeType(path) })
    );
    setUrl(url);
    return () => URL.revokeObjectURL(url);
  }, [data, path]);
  return url ? <img src={url} alt={alt ?? ''} /> : <span>{alt}</span>;
}

// Only files listed by the current skill may be opened or fetched inline.
function resolveFile(
  current: string,
  href: string | undefined,
  paths: Set<string>
) {
  if (!href || href.startsWith('/') || href.includes(':')) return;
  const parts = current.split('/').slice(0, -1);
  try {
    for (const part of decodeURIComponent(href.split(/[?#]/)[0]!).split('/')) {
      if (part === '..') {
        if (!parts.pop()) return;
      } else if (part && part !== '.') {
        parts.push(part);
      }
    }
  } catch {
    return;
  }
  const path = parts.join('/');
  return paths.has(path) ? path : undefined;
}

// Imported skills are untrusted. Keep fences as code and remote images as text.
export default function MarkdownPreview({
  content,
  target,
  current,
  files,
  onOpen,
}: {
  content: string;
  target: SkillTarget;
  current: string;
  files: { path: string }[];
  onOpen: (path: string) => void;
}) {
  const paths = new Set(files.map((file) => file.path));
  return (
    <SWRConfig value={{ provider: () => new Map() }}>
      <div className="wiki-page-preview max-w-none">
        <ReactMarkdown
          remarkPlugins={[remarkGfm]}
          components={{
            img: ({ alt, src }) => {
              const path = resolveFile(current, src, paths);
              return path && /\.(png|jpe?g|gif|webp|avif|bmp)$/i.test(path) ? (
                <SkillImage target={target} path={path} alt={alt} />
              ) : (
                <span>{alt}</span>
              );
            },
            a: ({ href, children }) => {
              const path = resolveFile(current, href, paths);
              if (path)
                return (
                  <button
                    type="button"
                    className="text-primary underline"
                    onClick={() => onOpen(path)}
                  >
                    {children}
                  </button>
                );
              return href && /^https?:\/\//i.test(href) ? (
                <a href={href} target="_blank" rel="noreferrer noopener">
                  {children}
                </a>
              ) : (
                <span>{children}</span>
              );
            },
          }}
        >
          {content.replace(
            /^\uFEFF?---\r?\n[\s\S]*?\r?\n---[ \t]*(?:\r?\n|$)/,
            ''
          )}
        </ReactMarkdown>
      </div>
    </SWRConfig>
  );
}
