// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { YAMLMap, isMap, isScalar, isSeq } from 'yaml';
import type { Document, Scalar } from 'yaml';
import type { DagEditOp, EditResult, SandboxPlace } from '../../contracts';
import { editDocument } from '../patch';
import type { MutateOutcome } from '../patch';
import { findStep } from '../stepIndex';
import { newNode, pathShared } from './fields';

const SANDBOX_KEY = 'sandbox';
const NETWORK_KEY = 'network';
/** The entry that stands for every public address on every port. */
const EVERY_PUBLIC = '*';
/** The port of an entry that names none. */
const DEFAULT_PORT = '443';

/**
 * Whether two entries of the key network name the same destination
 * (Spec 117, "Network"): a host name compares in lower case and in its
 * IDNA ASCII form, an address in its shortest form, and an entry without a
 * port has port 443.
 */
export function sameNetworkEntry(a: string, b: string): boolean {
  return canonicalEntry(a) === canonicalEntry(b);
}

function canonicalEntry(entry: string): string {
  if (entry === EVERY_PUBLIC) return entry;
  const wildcard = entry.startsWith('*.') ? '*.' : '';
  const rest = entry.slice(wildcard.length);
  // An IPv6 address with a port is in brackets; without one it stands
  // alone, with its colons.
  const bracketed = /^\[([^\]]*)\](?::(.*))?$/.exec(rest);
  let host = rest;
  let port = DEFAULT_PORT;
  if (bracketed) {
    host = bracketed[1] ?? '';
    port = bracketed[2] ?? DEFAULT_PORT;
  } else if (rest.split(':').length === 2) {
    [host = '', port = DEFAULT_PORT] = rest.split(':');
  }
  return `${wildcard}${canonicalHost(host)}:${port}`;
}

/** The host as the URL parser writes it, which follows IDNA and IPv6. */
function canonicalHost(host: string): string {
  try {
    const name = new URL(`http://${host.includes(':') ? `[${host}]` : host}/`)
      .hostname;
    return unmapped(name);
  } catch {
    return host.toLowerCase();
  }
}

/** An IPv4-mapped IPv6 address names its IPv4 address. */
function unmapped(hostname: string): string {
  const mapped = /^\[::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})\]$/.exec(hostname);
  if (!mapped) return hostname;
  const [high, low] = [mapped[1], mapped[2]].map((part) =>
    parseInt(part ?? '0', 16)
  ) as [number, number];
  return [high >> 8, high & 0xff, low >> 8, low & 0xff].join('.');
}

/**
 * Adds an entry to the end of the list network of the sandbox at each
 * place, in one edit. `true` and a sandbox without network reach every
 * public address, so their list becomes `["*", entry]`. A list keeps its
 * style and comments, and a new entry is quoted as the one before it. A
 * list with an equal entry stays as it is.
 */
export function opAddSandboxNetworkEntry(
  text: string,
  op: Extract<DagEditOp, { kind: 'addSandboxNetworkEntry' }>
): EditResult {
  return editDocument(text, (doc) => {
    let added = false;
    for (const place of op.places) {
      const outcome = addEntry(doc, place, op.entry);
      if (outcome !== 'added' && outcome !== 'present') return outcome;
      added ||= outcome === 'added';
    }
    if (!added) {
      return { ok: false, code: 'noop', message: 'The entry is in network.' };
    }
  });
}

function addEntry(
  doc: Document,
  place: SandboxPlace,
  entry: string
): 'added' | 'present' | Exclude<MutateOutcome, void | { ok: true }> {
  const start: unknown =
    place.kind === 'dag' ? doc.contents : findStep(doc, place.key)?.node;
  const path = place.kind === 'dag' ? [] : place.path;
  if (pathShared(doc, start, [...path, SANDBOX_KEY, NETWORK_KEY])) {
    return {
      ok: false,
      code: 'invalidYaml',
      message:
        'This sandbox shares YAML through an anchor, alias or merge key.',
    };
  }
  const holder =
    isMap(start) && path.length > 0 ? start.getIn(path, true) : start;
  const pair = isMap(holder)
    ? holder.items.find(
        (item) => isScalar(item.key) && item.key.value === SANDBOX_KEY
      )
    : undefined;
  const sandbox: unknown = pair?.value;
  if (pair && isScalar(sandbox) && sandbox.value === true) {
    const map = new YAMLMap();
    map.set(NETWORK_KEY, newNode(doc, [EVERY_PUBLIC, entry]));
    map.commentBefore = sandbox.commentBefore;
    map.spaceBefore = sandbox.spaceBefore;
    // The comment after `true` stays on the line of the key.
    if (isScalar(pair.key) && sandbox.comment) {
      pair.key.comment = sandbox.comment;
    }
    pair.value = map;
    return 'added';
  }
  if (!isMap(sandbox)) {
    return {
      ok: false,
      code: 'invalidYaml',
      message: 'No sandbox is described there.',
    };
  }
  const network = sandbox.get(NETWORK_KEY, true);
  if (network === undefined) {
    sandbox.set(NETWORK_KEY, newNode(doc, [EVERY_PUBLIC, entry]));
    return 'added';
  }
  const items = isSeq(network) ? network.items : [];
  if (!isSeq(network) || !items.every(isText)) {
    return {
      ok: false,
      code: 'invalidYaml',
      message: 'The network of the sandbox is not a list of texts.',
    };
  }
  if (items.some((item) => sameNetworkEntry(item.value, entry))) {
    return 'present';
  }
  const node = newNode(doc, entry) as Scalar;
  const last = items[items.length - 1];
  if (last && node.type === undefined) node.type = last.type;
  network.items.push(node);
  return 'added';
}

function isText(item: unknown): item is Scalar<string> {
  return isScalar(item) && typeof item.value === 'string';
}
