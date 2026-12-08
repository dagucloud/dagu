// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// In Dagu Desktop, fetch gets a response only once it ends, EventSource and
// WebSocket have no network, and the WebView saves no download that the
// page starts (Spec 110, Web UI in a Desktop Session). The UI reaches the
// app's transport through its entry points: openEventSource and
// openWebSocket, postStream, and downloadFile and downloadBlob. This test
// parses every other module and fails on a use of the browser APIs that
// bypass them, so a change that works in a browser cannot break the window
// unnoticed.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';

const srcDir = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  '../..'
);

/** The modules that may use the browser APIs, relative to ui/src. */
const ENTRY_POINTS = new Set(['lib/desktopSession.ts', 'lib/download.ts']);
/** The constructors of streams that only the entry points open. */
const STREAM_CONSTRUCTORS = new Set(['EventSource', 'WebSocket']);
/** The methods that read a ReadableStream. */
const STREAM_READS = new Set(['getReader', 'pipeTo', 'pipeThrough', 'tee']);
/** The names of documents, whose body is an element, not a stream. */
const DOCUMENTS = new Set(['document', 'ownerDocument', 'contentDocument']);
/** The entry point whose response bodies the page reads as streams. */
const STREAMING_FETCH = 'postStream';

/** Returns the non-test TypeScript sources under ui/src/dir. */
function uiSources(dir = ''): string[] {
  return fs
    .readdirSync(path.join(srcDir, dir), { withFileTypes: true })
    .flatMap((entry) => {
      const file = dir ? `${dir}/${entry.name}` : entry.name;
      if (entry.isDirectory()) {
        return entry.name === '__tests__' ? [] : uiSources(file);
      }
      return /\.tsx?$/.test(entry.name) &&
        !/\.(test|spec|d)\.tsx?$/.test(entry.name)
        ? [file]
        : [];
    });
}

/** Returns each bypass in text, the source of file, as `file:line what`. */
function findBypasses(file: string, text: string): string[] {
  const source = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const hits: string[] = [];
  const visit = (node: ts.Node): void => {
    const bypass = bypassOf(node);
    if (bypass) {
      const { line } = source.getLineAndCharacterOfPosition(
        node.getStart(source)
      );
      hits.push(`${file}:${line + 1} ${bypass}`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return hits;
}

/** Returns what node does that only an entry point may do, if anything. */
function bypassOf(node: ts.Node): string | undefined {
  if (ts.isNewExpression(node)) {
    const name = nameOf(node.expression);
    return name && STREAM_CONSTRUCTORS.has(name) ? `new ${name}` : undefined;
  }
  if (isFormSubmit(node)) {
    return 'submits a form';
  }
  if (isDownloadAttribute(node)) {
    return 'sets the download attribute';
  }
  if (
    ts.isPropertyAssignment(node) &&
    nameOf(node.name) === 'parseAs' &&
    ts.isStringLiteral(node.initializer) &&
    node.initializer.text === 'stream'
  ) {
    return 'reads a response body as a stream';
  }
  if (
    ts.isPropertyAccessExpression(node) &&
    node.name.text === 'body' &&
    !isDocument(node.expression) &&
    isStreamUse(node) &&
    !isStreamingResponse(node.expression)
  ) {
    return 'reads a response body as a stream';
  }
  return undefined;
}

function nameOf(node: ts.Node): string | undefined {
  if (ts.isIdentifier(node) || ts.isStringLiteral(node)) {
    return node.text;
  }
  return ts.isPropertyAccessExpression(node) ? node.name.text : undefined;
}

/**
 * Reports whether node builds or submits a form in code. HTMLFormElement
 * submit takes no arguments and, unlike requestSubmit, skips the submit
 * handlers of a React form and navigates.
 */
function isFormSubmit(node: ts.Node): boolean {
  if (!ts.isCallExpression(node)) {
    return false;
  }
  const method = nameOf(node.expression);
  if (method === 'createElement') {
    const [tag] = node.arguments;
    return tag !== undefined && nameOf(tag) === 'form';
  }
  return (
    method === 'submit' &&
    ts.isPropertyAccessExpression(node.expression) &&
    node.arguments.length === 0
  );
}

/** Reports whether node gives a link the download attribute. */
function isDownloadAttribute(node: ts.Node): boolean {
  if (ts.isJsxAttribute(node)) {
    return nameOf(node.name) === 'download';
  }
  if (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind === ts.SyntaxKind.EqualsToken
  ) {
    return (
      ts.isPropertyAccessExpression(node.left) &&
      node.left.name.text === 'download'
    );
  }
  if (ts.isCallExpression(node) && nameOf(node.expression) === 'setAttribute') {
    const [attribute] = node.arguments;
    return attribute !== undefined && nameOf(attribute) === 'download';
  }
  return false;
}

function isDocument(node: ts.Expression): boolean {
  const name = nameOf(node);
  return name !== undefined && DOCUMENTS.has(name);
}

/**
 * Reports whether body, a `.body` access, is read as a stream, iterated, or
 * passed on to code that may read it so.
 */
function isStreamUse(body: ts.PropertyAccessExpression): boolean {
  let value: ts.Expression = body;
  while (
    ts.isNonNullExpression(value.parent) ||
    ts.isParenthesizedExpression(value.parent) ||
    ts.isAsExpression(value.parent)
  ) {
    value = value.parent;
  }
  const parent = value.parent;
  if (ts.isPropertyAccessExpression(parent)) {
    return STREAM_READS.has(parent.name.text);
  }
  if (ts.isCallExpression(parent) || ts.isNewExpression(parent)) {
    return parent.arguments?.includes(value) ?? false;
  }
  return ts.isForOfStatement(parent) && parent.expression === value;
}

/**
 * Reports whether response names a variable that holds what postStream
 * returned, in the nearest scope that declares it.
 */
function isStreamingResponse(response: ts.Expression): boolean {
  if (!ts.isIdentifier(response)) {
    return false;
  }
  for (let scope = response.parent; scope; scope = scope.parent) {
    if (!ts.isBlock(scope) && !ts.isSourceFile(scope)) {
      continue;
    }
    for (const statement of scope.statements) {
      if (!ts.isVariableStatement(statement)) {
        continue;
      }
      const declaration = statement.declarationList.declarations.find(
        (candidate) =>
          ts.isIdentifier(candidate.name) &&
          candidate.name.text === response.text
      );
      if (declaration) {
        let value = declaration.initializer;
        while (value && ts.isAwaitExpression(value)) {
          value = value.expression;
        }
        return (
          value !== undefined &&
          ts.isCallExpression(value) &&
          nameOf(value.expression) === STREAMING_FETCH
        );
      }
    }
  }
  return false;
}

describe('desktop transport boundary', () => {
  // The scan parses every source; under a parallel run it can take longer
  // than the default 5 s.
  it('keeps every module but the entry points off the bypassing APIs', () => {
    const files = uiSources();
    expect(files).toContain('pages/nodes/nodeEvents.ts');

    const hits = files
      .filter((file) => !ENTRY_POINTS.has(file))
      .flatMap((file) =>
        findBypasses(file, fs.readFileSync(path.join(srcDir, file), 'utf8'))
      );

    expect(hits).toEqual([]);
  }, 30_000);

  it('finds each bypass, and lets a body of postStream stream', () => {
    const code = [
      'async function load(url: string, link: HTMLAnchorElement) {',
      '  const source = new EventSource(url);',
      '  const socket = new window.WebSocket(url);',
      "  const form = document.createElement('form');",
      '  form.submit();',
      "  link.download = 'run.log';",
      "  link.setAttribute('download', 'run.log');",
      '  const response = await fetch(url);',
      '  const reader = response.body!.getReader();',
      '  const copy = new Response(response.body);',
      '  for await (const chunk of response.body) {}',
      "  await client.GET('/logs', { parseAs: 'stream' });",
      '  const streamed = await postStream(url, {});',
      '  const events = streamed.body.getReader();',
      '  document.body.appendChild(link);',
      '  tree.submit(name);',
      '  const target = { bodyStep: url.body };',
      '  if (!response.body) return null;',
      '  return <a download="run.log" />;',
      '}',
    ].join('\n');

    expect(findBypasses('example.tsx', code)).toEqual([
      'example.tsx:2 new EventSource',
      'example.tsx:3 new WebSocket',
      'example.tsx:4 submits a form',
      'example.tsx:5 submits a form',
      'example.tsx:6 sets the download attribute',
      'example.tsx:7 sets the download attribute',
      'example.tsx:9 reads a response body as a stream',
      'example.tsx:10 reads a response body as a stream',
      'example.tsx:11 reads a response body as a stream',
      'example.tsx:12 reads a response body as a stream',
      'example.tsx:19 sets the download attribute',
    ]);
  });
});
