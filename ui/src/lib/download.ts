// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The one way the UI saves a file. A browser saves a download itself; in
 * Dagu Desktop the WebView saves none, so the app saves it to a file that
 * the user picks.
 *
 * @module lib/download
 */
import { getSessionHeaders } from './authHeaders';
import { getAuthToken } from './authSession';
import { desktopBridge, type SaveOutcome } from './desktopSession';

/**
 * How a browser downloads a URL: fetched into memory, or, for an archive
 * too large to hold, submitted as a form so that the browser streams it to
 * disk. Dagu Desktop streams both to the file.
 */
export type DownloadMode = 'fetch' | 'form';

/**
 * What became of a download: handed to the browser, which saves it as its
 * settings say, or saved by Dagu Desktop, or cancelled in its dialog.
 */
export type DownloadOutcome = 'started' | SaveOutcome;

/** Saves blob, data that the page holds, as a file named filename. */
export async function downloadBlob(
  blob: Blob,
  filename: string
): Promise<DownloadOutcome> {
  const bridge = desktopBridge();
  if (bridge) {
    return bridge.saveFile(blob, filename);
  }
  const link = document.createElement('a');
  const objectUrl = URL.createObjectURL(blob);
  link.href = objectUrl;
  link.download = filename;
  link.click();
  // The URL must outlive the click-initiated navigation; revoking in the
  // same task can abort the download in some browsers.
  window.setTimeout(() => URL.revokeObjectURL(objectUrl), 1000);
  return 'started';
}

/**
 * Downloads url, an authenticated download endpoint on the page's origin.
 * The file is named as the Content-Disposition header says, else
 * fallbackFilename. Rejects when the server refuses or the save fails. A
 * form download in a browser reports only that the browser submitted the
 * form, and rejects only when it cannot.
 */
export async function downloadFile(
  url: string,
  fallbackFilename: string,
  mode: DownloadMode = 'fetch'
): Promise<DownloadOutcome> {
  const bridge = desktopBridge();
  if (bridge) {
    return bridge.saveDownload(url, getSessionHeaders(), fallbackFilename);
  }
  if (mode === 'form') {
    submitDownloadForm(url);
    return 'started';
  }
  const response = await fetch(url, { headers: getSessionHeaders() });
  if (!response.ok) {
    // HTTP/2 has no status text.
    throw new Error(
      (await refusalMessage(response)) ||
        `Download failed: ${response.statusText || response.status}`
    );
  }
  const blob = await response.blob();
  const filename =
    response.headers
      .get('Content-Disposition')
      ?.match(/filename="(.+)"/)?.[1] || fallbackFilename;
  return downloadBlob(blob, filename);
}

/** The message of an API error, or undefined when response holds none. */
async function refusalMessage(response: Response): Promise<string | undefined> {
  try {
    const { message } = await response.json();
    return typeof message === 'string' ? message : undefined;
  } catch {
    return undefined;
  }
}

/** Requests a native browser download from a same-origin form endpoint. */
function submitDownloadForm(url: string): void {
  const action = new URL(url, window.location.origin);
  if (action.origin !== window.location.origin) {
    throw new Error('Download must use the same origin');
  }
  const form = document.createElement('form');
  form.method = 'post';
  form.action = action.toString();
  form.target = '_blank';
  form.rel = 'noopener';
  form.hidden = true;
  const token = getAuthToken();
  if (token) {
    const input = document.createElement('input');
    input.type = 'hidden';
    input.name = 'token';
    input.value = token;
    form.appendChild(input);
  }
  document.body.appendChild(form);
  try {
    form.submit();
  } finally {
    // Keep the form attached until its navigation task has been scheduled.
    window.setTimeout(() => form.remove(), 0);
  }
}
