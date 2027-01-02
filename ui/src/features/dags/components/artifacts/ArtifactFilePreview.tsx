// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { HeldContent } from '@/components/HeldContent';
import { Button } from '@/components/ui/button';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { WikiPageMarkdownPreview } from '@/components/ui/wiki-page-markdown-preview';
import { useConfig } from '@/contexts/ConfigContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useClient } from '@/hooks/api';
import { useCopyFeedback } from '@/hooks/useCopyFeedback';
import { downloadFile } from '@/lib/download';
import { NAMESPACE_PARAM } from '@/lib/namespace';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { parseUnifiedDiff } from '@/lib/unifiedDiff';
import { cn } from '@/lib/utils';
import {
  AlertCircle,
  Check,
  ClipboardCopy,
  Download,
} from 'lucide-react';
import React, {
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { components } from '../../../../api/v1/schema';
import {
  artifactDownloadPath,
  fetchArtifactDownload as fetchArtifact,
} from './artifactDownload';
import { DiffArtifactPreview } from './DiffArtifactPreview';
import { HtmlArtifactPreview } from './HtmlArtifactPreview';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';

type ArtifactPreviewResponse = components['schemas']['ArtifactPreviewResponse'];

const DIFF_FILE_NAME = /\.(?:diff|patch)$/i;

type Props = {
  dagRunName: string;
  dagRunId: string;
  subDAGRunId?: string | null;
  path: string | null;
  remoteNode: string;
  version?: number;
  className?: string;
  fillHeight?: boolean;
  contentRef?: React.Ref<HTMLDivElement>;
  onReturnToFiles?: () => void;
};

export function ArtifactFilePreview({
  dagRunName,
  dagRunId,
  subDAGRunId = null,
  path,
  remoteNode,
  version = 0,
  className,
  fillHeight = false,
  contentRef,
  onReturnToFiles,
}: Props) {
  const { ts } = useI18n();
  const { showToast } = useSimpleToast();
  const { copied, copy, reset: resetCopied } = useCopyFeedback();
  // Advanced when another artifact is shown.
  const artifactRef = useRef(0);
  const client = useClient();
  const config = useConfig();
  const namespace = useRequestNamespace();
  const isSubDAGRun = !!subDAGRunId;

  const [preview, setPreview] = useState<ArtifactPreviewResponse | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [imageUrl, setImageUrl] = useState<string | null>(null);
  const [markdownViewMode, setMarkdownViewMode] = useState<'preview' | 'raw'>(
    'preview'
  );
  const [htmlViewMode, setHTMLViewMode] = useState<'preview' | 'raw'>(
    'preview'
  );
  const [diffViewMode, setDiffViewMode] = useState<'preview' | 'raw'>(
    'preview'
  );

  // A text artifact named *.diff or *.patch that holds a diff shows as one.
  const diff = useMemo(
    () =>
      preview?.kind === 'text' &&
      preview.content &&
      DIFF_FILE_NAME.test(preview.name)
        ? parseUnifiedDiff(preview.content)
        : null,
    [preview]
  );

  const selectedName = path?.split('/').pop() || '';
  const isMarkdownPreview = preview?.kind === 'markdown';
  const isHTMLPreview = preview?.kind === 'html';
  const hasRawView = isMarkdownPreview || isHTMLPreview || diff !== null;
  const viewMode = diff
    ? diffViewMode
    : isHTMLPreview
      ? htmlViewMode
      : markdownViewMode;
  const setViewMode = diff
    ? setDiffViewMode
    : isHTMLPreview
      ? setHTMLViewMode
      : setMarkdownViewMode;
  const isCopyablePreview =
    preview?.kind === 'markdown' ||
    preview?.kind === 'html' ||
    preview?.kind === 'text';
  const previewTruncatedNotice =
    preview?.truncated &&
    (preview.kind === 'markdown' ||
      preview.kind === 'html' ||
      preview.kind === 'text');

  // An image and a rendered HTML page take the height of the region.
  const fitsRegion =
    fillHeight &&
    (preview?.kind === 'image' || (isHTMLPreview && viewMode === 'preview'));

  const requestArtifactPreview = async (selectedPath: string) => {
    if (isSubDAGRun) {
      return client.GET(
        '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/artifacts/preview',
        {
          params: {
            path: {
              name: dagRunName,
              dagRunId,
              subDAGRunId: subDAGRunId!,
            },
            query: { remoteNode, path: selectedPath },
          },
        }
      );
    }

    return client.GET('/dag-runs/{name}/{dagRunId}/artifacts/preview', {
      params: {
        path: {
          name: dagRunName,
          dagRunId,
        },
        query: { remoteNode, path: selectedPath },
      },
    });
  };

  const fetchArtifactDownload = (selectedPath: string, signal?: AbortSignal) =>
    fetchArtifact(
      client,
      { dagRunName, dagRunId, subDAGRunId, remoteNode },
      selectedPath,
      signal
    );

  // A copy belongs to one artifact: another one shows no feedback for it, and
  // a copy that is still being read is dropped.
  useEffect(
    () => () => {
      artifactRef.current += 1;
      resetCopied();
    },
    [dagRunId, dagRunName, path, remoteNode, resetCopied, subDAGRunId]
  );

  useEffect(() => {
    if (!path) {
      setPreview(null);
      setPreviewError(null);
      setImageUrl(null);
      return;
    }

    let cancelled = false;
    let objectUrl: string | null = null;
    const controller = new AbortController();
    setPreviewLoading(true);

    // The file before stays until this one is read, an image included.
    const loadPreview = async () => {
      let next: ArtifactPreviewResponse | null = null;
      let failure: string | null = null;
      try {
        const request = await requestArtifactPreview(path);
        if (request.error) {
          failure = request.error.message || 'Failed to load artifact preview';
        } else {
          next = request.data ?? null;
        }
      } catch (error: unknown) {
        failure =
          error instanceof Error
            ? error.message
            : 'Failed to load artifact preview';
      }
      if (!cancelled && next?.kind === 'image' && !next.tooLarge) {
        try {
          const image = await fetchArtifactDownload(path, controller.signal);
          if (!cancelled) objectUrl = URL.createObjectURL(image.data);
        } catch (error: unknown) {
          failure =
            error instanceof Error
              ? error.message
              : 'Failed to load image preview';
        }
      }
      if (cancelled) return;
      setPreview(next);
      setPreviewError(failure);
      setImageUrl(objectUrl);
      setPreviewLoading(false);
    };

    void loadPreview();

    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [client, dagRunId, dagRunName, path, remoteNode, subDAGRunId, version]);

  // An image on the page keeps its URL until another file takes its place.
  useEffect(
    () => () => {
      if (imageUrl) URL.revokeObjectURL(imageUrl);
    },
    [imageUrl]
  );

  const regionRef = useRef<HTMLDivElement>(null);
  useImperativeHandle(contentRef, () => regionRef.current!, []);
  // The region stays from file to file: each one starts at its top.
  const shownPath = preview?.path;
  useLayoutEffect(() => {
    const region = regionRef.current;
    if (!region) return;
    region.scrollTop = 0;
    region.scrollLeft = 0;
  }, [dagRunId, shownPath]);

  const handleDownload = async () => {
    if (!path) {
      return;
    }

    const url = new URL(
      artifactDownloadPath(config.apiURL, {
        dagRunName,
        dagRunId,
        subDAGRunId,
        remoteNode,
      }),
      window.location.origin
    );
    url.searchParams.set('remoteNode', remoteNode);
    if (namespace) url.searchParams.set(NAMESPACE_PARAM, namespace);
    url.searchParams.set('path', path);

    try {
      await downloadFile(url.toString(), selectedName || 'artifact');
    } catch (error) {
      showToast(getQueryErrorMessage(error, ts('Could not request download')), {
        variant: 'error',
      });
    }
  };

  const handleCopyContent = async () => {
    if (!preview || !path || !isCopyablePreview) {
      return;
    }

    const artifact = artifactRef.current;
    let text = preview.content ?? '';
    if (preview.truncated || preview.tooLarge || preview.content == null) {
      try {
        const request = await fetchArtifactDownload(path);
        text = await request.data.text();
      } catch {
        if (artifact === artifactRef.current) {
          showToast(ts('Copy failed'), { variant: 'error' });
        }
        return;
      }
      if (artifact !== artifactRef.current) {
        return;
      }
    }
    await copy(text);
  };

  return (
    <div
      onKeyDown={(event) => {
        if (
          event.key === 'Escape' &&
          !event.defaultPrevented &&
          !event.nativeEvent.isComposing &&
          onReturnToFiles
        ) {
          event.preventDefault();
          event.stopPropagation();
          onReturnToFiles();
        }
      }}
      className={cn(
        'rounded-lg border border-border bg-background',
        fillHeight && 'flex min-h-0 flex-col overflow-hidden',
        className
      )}
    >
      <div className="flex items-center justify-between gap-3 border-b border-border px-4 py-3">
        <div className="min-w-0">
          <p className="truncate text-sm font-medium">
            {selectedName || <I18nText text={'Select an artifact'} />}
          </p>
          <p className="truncate text-xs text-muted-foreground">
            {path || <I18nText text={'Choose a file from the left panel'} />}
          </p>
        </div>
        <div className="flex items-center gap-2">
          {onReturnToFiles && (
            <Button variant="ghost" size="sm" onClick={onReturnToFiles}>
              <I18nText text="Back to files" />
            </Button>
          )}
          {isCopyablePreview ? (
            <I18nProps>
              <button
                type="button"
                onClick={() => void handleCopyContent()}
                disabled={previewLoading || preview?.size === 0}
                className="flex items-center gap-1 rounded-md px-2 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-50"
                title="Copy content"
              >
                {copied ? (
                  <Check className="h-3 w-3 text-green-500" />
                ) : (
                  <ClipboardCopy className="h-3 w-3" />
                )}
                <span>
                  <I18nText text={'Copy'} />
                </span>
              </button>
            </I18nProps>
          ) : null}
          {hasRawView ? (
            <div className="flex overflow-hidden rounded-md border border-border">
              <button
                type="button"
                className={cn(
                  'px-2 py-0.5 text-xs transition-colors',
                  viewMode === 'preview'
                    ? 'bg-accent text-accent-foreground'
                    : 'text-muted-foreground hover:text-foreground'
                )}
                onClick={() => setViewMode('preview')}
              >
                <I18nText text={'Preview'} />
              </button>
              <button
                type="button"
                className={cn(
                  'px-2 py-0.5 text-xs transition-colors',
                  viewMode === 'raw'
                    ? 'bg-accent text-accent-foreground'
                    : 'text-muted-foreground hover:text-foreground'
                )}
                onClick={() => setViewMode('raw')}
              >
                <I18nText text={'Raw'} />
              </button>
            </div>
          ) : null}
          <Button
            variant="outline"
            size="sm"
            disabled={!path}
            onClick={() => void handleDownload()}
          >
            <Download className="h-4 w-4" />
            <I18nText text={'Download'} />
          </Button>
        </div>
      </div>

      <div
        ref={regionRef}
        role="region"
        aria-label={selectedName || ts('Artifact preview')}
        tabIndex={-1}
        className={cn(
          'overflow-auto p-4 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring',
          fillHeight ? 'min-h-0 flex-1' : 'max-h-[34rem]'
        )}
      >
        <HeldContent
          held={!!path && previewLoading && (!!preview || !!previewError)}
          className={fitsRegion ? 'h-full' : undefined}
        >
          {!path ? (
            <div className="text-sm text-muted-foreground">
              <I18nText text={'Select a file to preview it.'} />
            </div>
          ) : previewLoading && !preview && !previewError ? (
            <div className="text-sm text-muted-foreground">
              <I18nText text={'Loading preview...'} />
            </div>
          ) : previewError ? (
            <div className="flex items-start gap-2 rounded-md bg-destructive/5 px-3 py-3 text-sm text-destructive">
              <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
              <span>{previewError}</span>
            </div>
          ) : !preview ? (
            <div className="text-sm text-muted-foreground">
              <I18nText text={'Preview unavailable.'} />
            </div>
          ) : preview.tooLarge ? (
            <div className="rounded-md border border-dashed border-border bg-muted/20 p-6">
              <p className="text-sm font-medium">
                <I18nText text={'Preview unavailable'} />
              </p>
              <p className="mt-1 text-sm text-muted-foreground">
                <I18nText
                  text={
                    'This artifact is too large to render inline. Download it to inspect the contents.'
                  }
                />
              </p>
              <dl className="mt-4 space-y-1 text-xs text-muted-foreground">
                <div>
                  <dt className="inline font-medium text-foreground">
                    <I18nText text={'MIME:'} />
                  </dt>{' '}
                  <dd className="inline">{preview.mimeType}</dd>
                </div>
                <div>
                  <dt className="inline font-medium text-foreground">
                    <I18nText text={'Size:'} />
                  </dt>{' '}
                  <dd className="inline">
                    {Intl.NumberFormat().format(preview.size)}{' '}
                    <I18nText text={'bytes'} />
                  </dd>
                </div>
              </dl>
            </div>
          ) : preview.kind === 'markdown' ? (
            <div className="space-y-3">
              {previewTruncatedNotice ? (
                <div className="rounded-md border border-dashed border-border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                  <I18nText
                    text={
                      'Inline preview is truncated. Use Copy or Download for the full file.'
                    }
                  />
                </div>
              ) : null}
              {markdownViewMode === 'raw' ? (
                <pre className="overflow-auto rounded-md border border-border bg-muted/20 p-4 text-sm leading-6 whitespace-pre-wrap">
                  {preview.content || ''}
                </pre>
              ) : (
                <WikiPageMarkdownPreview content={preview.content} />
              )}
            </div>
          ) : preview.kind === 'html' ? (
            <div
              className={cn(
                'space-y-3',
                fillHeight && 'flex min-h-0 flex-col',
                fillHeight && htmlViewMode === 'preview' && 'h-full'
              )}
            >
              {previewTruncatedNotice ? (
                <div className="rounded-md border border-dashed border-border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                  <I18nText
                    text={
                      'Inline preview is truncated. Use Copy or Download for the full file.'
                    }
                  />
                </div>
              ) : null}
              {htmlViewMode === 'raw' ? (
                <pre className="overflow-auto rounded-md border border-border bg-muted/20 p-4 text-sm leading-6 whitespace-pre-wrap">
                  {preview.content || ''}
                </pre>
              ) : (
                <HtmlArtifactPreview
                  content={preview.content}
                  fillHeight={fillHeight}
                  className={fillHeight ? 'min-h-0 flex-1' : undefined}
                />
              )}
            </div>
          ) : preview.kind === 'text' ? (
            <div className="space-y-3">
              {previewTruncatedNotice ? (
                <div className="rounded-md border border-dashed border-border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                  <I18nText
                    text={
                      'Inline preview is truncated. Use Copy or Download for the full file.'
                    }
                  />
                </div>
              ) : null}
              {diff && diffViewMode === 'preview' ? (
                <DiffArtifactPreview key={preview.path} diff={diff} />
              ) : (
                <pre className="overflow-auto rounded-md border border-border bg-muted/20 p-4 text-sm leading-6 whitespace-pre-wrap">
                  {preview.content || ''}
                </pre>
              )}
            </div>
          ) : preview.kind === 'image' ? (
            <img
              src={imageUrl ?? undefined}
              alt={preview.name}
              className={cn(
                'max-w-full rounded-md border border-border object-contain',
                fillHeight ? 'max-h-full' : 'max-h-[40rem]'
              )}
            />
          ) : (
            <div className="rounded-md border border-dashed border-border bg-muted/20 p-6">
              <p className="text-sm font-medium">
                <I18nText text={'Binary artifact'} />
              </p>
              <p className="mt-1 text-sm text-muted-foreground">
                <I18nText
                  text={
                    'This file can’t be rendered inline. Download it to inspect the contents.'
                  }
                />
              </p>
              <dl className="mt-4 space-y-1 text-xs text-muted-foreground">
                <div>
                  <dt className="inline font-medium text-foreground">
                    <I18nText text={'MIME:'} />
                  </dt>{' '}
                  <dd className="inline">{preview.mimeType}</dd>
                </div>
                <div>
                  <dt className="inline font-medium text-foreground">
                    <I18nText text={'Size:'} />
                  </dt>{' '}
                  <dd className="inline">
                    {Intl.NumberFormat().format(preview.size)}{' '}
                    <I18nText text={'bytes'} />
                  </dd>
                </div>
              </dl>
            </div>
          )}
        </HeldContent>
      </div>
    </div>
  );
}
