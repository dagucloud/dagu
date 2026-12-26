// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Loader2 } from 'lucide-react';
import React, { useEffect, useId, useState } from 'react';
import { Link } from 'react-router-dom';
import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  IdentitySetupErrorCode,
} from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { CommandBlock } from '@/components/SetupSteps';
import { AutocompleteInput } from '@/components/ui/autocomplete-input';
import { Label } from '@/components/ui/label';
import { TabStrip, tabStripTabId } from '@/components/ui/tab-strip';
import {
  useCanExecuteForWorkspace,
  useCanWriteForWorkspace,
  useIsAdmin,
} from '@/contexts/AuthContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { useI18n } from '@/i18n/I18nProvider';
import { workspaceTargetQueryForWorkspace } from '@/lib/workspace';
import {
  CopyableValue,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
} from '@/pages/connections/shared';
import { IdentityTester } from './IdentityTester';
import { SETUP_ERROR_TEXTS, TRUST_BOUNDARY_TEXT } from './settings';
import {
  type IdentityQuery,
  type IdentityRequest,
  type IdentitySetupResponse,
  useIdentitySetup,
} from './useIdentitySetup';

/** What a person types settles for this long before the DAGs are listed. */
const TYPING_MS = 400;

const DAG_SUGGESTIONS = 20;

type Form = 'cli' | 'terraform' | 'keys';

const FORM_LABELS: Record<Form, string> = {
  cli: 'CLI',
  terraform: 'Terraform',
  keys: 'Keys only',
};

/** A DAG by the name of its file, in the library or not. */
type DAGFile = { name: string; library: boolean };

/**
 * What the provider of an identity must trust, the claims of its tokens, the
 * documents that make it do so, each to copy, and a test of the result. For an
 * identity that a provider trusts per DAG it asks which one, unless dag names
 * it.
 */
export function IdentitySetup({
  identity,
  provider,
  scope,
  dag,
  workspace,
  remoteNode,
  notConnectedShown = false,
}: {
  /** The name of the identity: a connection's, or that among the DAG's. */
  identity: string;
  /** The identity's provider, or undefined while the page does not know it. */
  provider?: ConnectionProviderName;
  scope?: ConnectionIdentityScope;
  /** The file name of the DAG whose tokens the setup is for. */
  dag?: string;
  /** The workspace whose connections the identity is of. */
  workspace: string;
  remoteNode: string;
  /** Whether the page around it says that the server is not connected. */
  notConnectedShown?: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled } = useNamespaces();
  const [picked, setPicked] = useState<DAGFile | null>(null);
  // Kept here, so the next answer shows in the form that was picked.
  const [form, setForm] = useState<Form>('cli');
  const picksDAG = !dag && scope === ConnectionIdentityScope.dag;
  const file = dag ?? picked?.name;
  const ready = !picksDAG || !!file;

  const request: IdentityRequest = { identity, ...(file ? { dag: file } : {}) };
  const query: IdentityQuery = {
    remoteNode,
    // While namespaces are on, the page's namespace owns its connections.
    ...(namespacesEnabled ? {} : { workspace }),
    ...(picked?.library ? { library: 'true' } : {}),
  };
  const { setup, error, retry } = useIdentitySetup(
    ready ? request : null,
    query
  );
  const owner = workspace === GLOBAL_WORKSPACE ? '' : workspace;
  const canWrite = useCanWriteForWorkspace(owner);
  const canRun = useCanExecuteForWorkspace(owner);
  const isAdmin = useIsAdmin();
  // The server tests only identities of its own, and a library DAG's as one
  // that changes it, which only an admin does.
  const canTest =
    canWrite &&
    canRun &&
    remoteNode === LOCAL_NODE &&
    (!picked?.library || isAdmin);

  return (
    <div className="space-y-3 text-sm">
      {picksDAG && (
        <DAGPicker
          onPick={setPicked}
          workspace={workspace}
          remoteNode={remoteNode}
        />
      )}
      {!provider && setup && (
        <p>
          <span className="text-muted-foreground">{ts('Provider')}</span>{' '}
          <span>{PROVIDER_LABELS[setup.provider]}</span>
        </p>
      )}
      <Notice>{ts(TRUST_BOUNDARY_TEXT)}</Notice>
      {error ? (
        <InlineLoadError error={error} onRetry={retry} />
      ) : setup ? (
        <SetupResult
          setup={setup}
          form={form}
          onForm={setForm}
          errorShown={notConnectedShown && notConnected(setup)}
        >
          {canTest && !notConnected(setup) && (
            <IdentityTester
              key={JSON.stringify([request, query])}
              request={request}
              query={query}
            />
          )}
        </SetupResult>
      ) : (
        ready && (
          <p
            role="status"
            className="flex items-center gap-2 text-muted-foreground"
          >
            <Loader2 className="h-4 w-4 animate-spin" />
            {ts('Loading...')}
          </p>
        )
      )}
    </div>
  );
}

/**
 * Asks which DAG a provider must trust, by the name of its file. It picks a
 * name that the lists hold, or that Enter confirms, and null while neither is
 * so, so half a name is never picked.
 */
function DAGPicker({
  onPick,
  workspace,
  remoteNode,
}: {
  onPick: (dag: DAGFile | null) => void;
  workspace: string;
  remoteNode: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled } = useNamespaces();
  const id = useId();
  const [text, setText] = useState('');
  const typed = text.trim();
  const name = useDebouncedValue(typed, TYPING_MS);
  const query = {
    remoteNode,
    perPage: DAG_SUGGESTIONS,
    ...(name ? { name } : {}),
  };
  const { data: own } = useQuery('/dags', {
    params: {
      query: {
        ...query,
        ...(namespacesEnabled
          ? {}
          : workspaceTargetQueryForWorkspace(
              workspace === GLOBAL_WORKSPACE ? '' : workspace
            )),
      },
    },
  });
  // The DAGs of a namespace also run those of the library, which a server
  // without one answers with an error.
  const { data: shared } = useQuery(
    '/dags',
    whenEnabled(namespacesEnabled, {
      params: { query: { ...query, library: 'true' } },
    }),
    { shouldRetryOnError: false, onError: () => undefined }
  );
  const names = (own?.dags ?? []).map((item) => item.fileName);
  const libraryNames = (shared?.dags ?? []).map((item) => item.fileName);
  const library = !names.includes(typed) && libraryNames.includes(typed);
  const listed = library || names.includes(typed);

  useEffect(() => {
    if (listed) onPick({ name: typed, library });
  }, [listed, typed, library, onPick]);

  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{ts('DAG to trust')}</Label>
      <AutocompleteInput
        id={id}
        value={text}
        onValueChange={(value) => {
          setText(value);
          if (value.trim() !== typed) onPick(null);
        }}
        onEnterPress={() => onPick(typed ? { name: typed, library } : null)}
        suggestions={[...names, ...libraryNames]}
        className="h-8"
      />
      <p className="text-xs text-muted-foreground">
        {ts('Pick a DAG, or type its file name and press Enter.')}
      </p>
    </div>
  );
}

/** What an admin must know before trusting an identity. */
function Notice({ children }: { children: string }): React.ReactElement {
  return <p className="rounded-md bg-warning/10 p-2 text-xs">{children}</p>;
}

/** Whether no token can be signed until an admin connects the server. */
function notConnected(setup: IdentitySetupResponse): boolean {
  return setup.errorCode === IdentitySetupErrorCode.not_connected;
}

/** Why there is no setup: what the page says for code, or else error. */
export function SetupError({
  code,
  error,
}: {
  code?: IdentitySetupErrorCode;
  error?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  return (
    <p
      role="alert"
      className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-sm text-destructive"
    >
      {code && SETUP_ERROR_TEXTS[code] ? ts(SETUP_ERROR_TEXTS[code]) : error}
      {code === IdentitySetupErrorCode.not_connected && isAdmin && (
        <Link to="/settings" className="mt-1 block underline">
          {ts('Plan & features')}
        </Link>
      )}
    </p>
  );
}

function SetupResult({
  setup,
  form,
  onForm,
  errorShown,
  children: tester,
}: {
  setup: IdentitySetupResponse;
  form: Form;
  onForm: (form: Form) => void;
  /** Whether the page shows the error of setup elsewhere. */
  errorShown: boolean;
  /** Tests the identity, for who may. */
  children: React.ReactNode;
}): React.ReactElement {
  const { ts } = useI18n();
  const hasDocuments = !!setup.terraform && !!setup.cli;
  const claims = (
    <div className="space-y-2">
      {setup.issuer && (
        <CopyableValue label={ts('Issuer (iss)')} value={setup.issuer} />
      )}
      {setup.subject && (
        <CopyableValue label={ts('Subject (sub)')} value={setup.subject} />
      )}
      {setup.identity.audience && (
        <CopyableValue
          label={ts('Audience (aud)')}
          value={setup.identity.audience}
        />
      )}
    </div>
  );
  return (
    <div className="space-y-3">
      {setup.error && !errorShown && (
        <SetupError code={setup.errorCode} error={setup.error} />
      )}
      {setup.notes.map((note) => (
        <Notice key={note.code}>{note.message}</Notice>
      ))}
      {!setup.error && (
        <h4 className="text-sm font-medium">
          {tester && '1. '}
          {ts('Set up trust')}
        </h4>
      )}
      {/* The documents hold the claims, so only a person who types them into
          another service needs them first. */}
      {!hasDocuments && claims}
      {hasDocuments ? (
        <SetupDocuments setup={setup} form={form} onForm={onForm} />
      ) : (
        !setup.error && (
          <p>{ts('Set your service to accept only these values.')}</p>
        )
      )}
      {tester && !setup.error && (
        <h4 className="text-sm font-medium">
          {'2. '}
          {ts('Test')}
        </h4>
      )}
      {tester}
      {hasDocuments && claims}
    </div>
  );
}

/** The documents of a setup, of which an admin applies one. */
function SetupDocuments({
  setup,
  form,
  onForm,
}: {
  setup: IdentitySetupResponse;
  form: Form;
  onForm: (form: Form) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const id = useId();
  return (
    <div className="space-y-2">
      {form !== 'keys' && (
        <p className="text-xs text-muted-foreground">
          {ts('Apply it with your own credentials.')} {ts(grantText(setup))}
        </p>
      )}
      <TabStrip
        label={ts('Forms of the setup')}
        tabs={(Object.keys(FORM_LABELS) as Form[])
          .filter((name) => setup[name])
          .map((name) => ({
            id: name,
            label: ts(FORM_LABELS[name]),
            controls: `${id}-panel`,
          }))}
        value={form}
        onChange={(name) => onForm(name as Form)}
        idPrefix={id}
      />
      <div
        role="tabpanel"
        id={`${id}-panel`}
        aria-labelledby={tabStripTabId(id, form)}
        className="space-y-2"
      >
        <CommandBlock
          text={setup[form] ?? ''}
          label="Copy the setup"
          keepLines
        />
        {setup.keys && (
          <p className="text-xs text-muted-foreground">
            {ts(
              form === 'keys'
                ? 'Run this after a key rotation. Until then, the old keys stay trusted. If a key leaked, first run “dagu identity rotate replace”.'
                : 'After a key rotation, run “Keys only”. Until then, the old keys stay trusted.'
            )}
          </p>
        )}
      </div>
    </div>
  );
}

/** What the documents of setup grant, as a key of the static messages. */
function grantText({ provider, identity }: IdentitySetupResponse): string {
  if (provider !== ConnectionProviderName.gcp || identity.serviceAccount) {
    return 'It adds trust, not permissions.';
  }
  return identity.project
    ? 'Name the project role to grant in DAGU_ROLE (CLI) or the _role variable (Terraform).'
    : 'Name the project and the role to grant in DAGU_PROJECT and DAGU_ROLE (CLI) or the _project and _role variables (Terraform).';
}
